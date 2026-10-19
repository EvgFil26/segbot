// segctl — dev-утилита для проверки пайплайна без Telegram.
//
// Режим direct (по умолчанию): загружает картинку в S3 и вызывает воркер по gRPC.
//
//	segctl -image photo.jpg -concepts "car:машины,person:люди" [-mode product] [-out ./out]
//
// Режим queue: создаёт задачу в БД, кладёт её в segbot:jobs и ждёт событие от dispatcher.
//
//	segctl -queue -image photo.jpg -prompt "машины, люди" [-mode product] [-out ./out]
//
// Переменные окружения — как у сервисов (см. .env.example).
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/dispatcher"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/inference"
	"github.com/EvgFil26/segbot/internal/storage/postgres"
	"github.com/EvgFil26/segbot/internal/storage/redisx"
	"github.com/EvgFil26/segbot/internal/storage/s3"
)

// devUserID — пользователь, от имени которого segctl создаёт задачи.
const devUserID = 1

type flags struct {
	image, concepts, prompt, mode, out string
	queue                              bool
	wait                               time.Duration
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "segctl:", err)
		os.Exit(1)
	}
}

func run() error {
	var f flags
	flag.StringVar(&f.image, "image", "", "путь к JPEG/PNG/WebP")
	flag.StringVar(&f.concepts, "concepts", "", `direct: концепты "text_en:label_ru,..."`)
	flag.StringVar(&f.prompt, "prompt", "", `queue: запрос как от пользователя, например "машины, люди"`)
	flag.StringVar(&f.mode, "mode", "general", "general | product")
	flag.StringVar(&f.out, "out", "", "куда скачать результаты (пусто — не скачивать)")
	flag.BoolVar(&f.queue, "queue", false, "пройти через очередь и dispatcher")
	flag.DurationVar(&f.wait, "wait", 5*time.Minute, "queue: сколько ждать результат")
	flag.Parse()
	if f.image == "" || (f.queue && f.prompt == "") || (!f.queue && f.concepts == "") {
		flag.Usage()
		return fmt.Errorf("need -image and -concepts (direct) or -queue -prompt")
	}

	ctx, cancel := context.WithTimeout(context.Background(), f.wait+time.Minute)
	defer cancel()

	store, err := s3.New(s3.Config{
		Endpoint:  env("S3_ENDPOINT", "localhost:9000"),
		AccessKey: os.Getenv("S3_ACCESS_KEY"),
		SecretKey: os.Getenv("S3_SECRET_KEY"),
		Bucket:    env("S3_BUCKET", "segbot"),
		UseSSL:    os.Getenv("S3_USE_SSL") == "true",
	})
	if err != nil {
		return err
	}
	key, err := upload(ctx, store, f.image)
	if err != nil {
		return err
	}

	var resp *segv1.SegmentResponse
	if f.queue {
		resp, err = viaQueue(ctx, f, key)
	} else {
		resp, err = direct(ctx, f, key)
	}
	if err != nil || resp == nil {
		return err
	}
	fmt.Println(protojson.MarshalOptions{Multiline: true}.Format(resp))
	return download(ctx, store, resp, f.out)
}

func upload(ctx context.Context, store *s3.Store, path string) (string, error) {
	if err := store.EnsureBucket(ctx, 7); err != nil && !errors.Is(err, s3.ErrLifecycleUnsupported) {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read image: %w", err)
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(path)), ".")
	if ext == "jpg" {
		ext = "jpeg"
	}
	key := s3.NewInputKey(time.Now(), ext)
	if err := store.Put(ctx, key, data, "image/"+ext); err != nil {
		return "", err
	}
	return key, nil
}

func direct(ctx context.Context, f flags, key string) (*segv1.SegmentResponse, error) {
	req := &segv1.SegmentRequest{JobId: uuid.NewString(), InputKeys: []string{key}, Mode: segv1.Mode_MODE_GENERAL}
	if f.mode == "product" {
		req.Mode = segv1.Mode_MODE_PRODUCT
	}
	for _, part := range strings.Split(f.concepts, ",") {
		en, ru, _ := strings.Cut(strings.TrimSpace(part), ":")
		req.Concepts = append(req.Concepts, &segv1.Concept{TextEn: en, LabelRu: ru})
	}
	w, err := inference.Dial(env("WORKER_GRPC_ADDR", "localhost:50051"))
	if err != nil {
		return nil, err
	}
	defer w.Close()
	resp, err := w.Segment(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("segment: %w", err)
	}
	return resp, nil
}

func viaQueue(ctx context.Context, f flags, key string) (*segv1.SegmentResponse, error) {
	db, err := postgres.Connect(ctx, os.Getenv("POSTGRES_DSN"))
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rdb, err := redisx.Connect(ctx, env("REDIS_ADDR", "localhost:6379"))
	if err != nil {
		return nil, err
	}
	defer rdb.Close()
	repo := postgres.NewRepo(db)

	if err := repo.UpsertUser(ctx, domain.User{ID: devUserID, Username: "segctl"}); err != nil {
		return nil, err
	}
	job := domain.Job{
		ID: uuid.New(), UserID: devUserID, ChatID: devUserID, Mode: domain.ModeGeneral,
		PromptRaw: f.prompt, InputKeys: []string{key}, ChargedFrom: domain.ChargeFree,
	}
	if f.mode == "product" {
		job.Mode = domain.ModeProduct
	}
	// Запоминаем конец стрима событий до постановки задачи, чтобы не пропустить своё.
	lastID := "0-0"
	if last, err := rdb.XRevRangeN(ctx, redisx.StreamEvents, "+", "-", 1).Result(); err == nil && len(last) > 0 {
		lastID = last[0].ID
	}
	if err := repo.CreateJob(ctx, job); err != nil {
		return nil, err
	}
	if err := dispatcher.Enqueue(ctx, rdb, job.ID); err != nil {
		return nil, err
	}
	fmt.Println("enqueued job", job.ID)

	deadline := time.Now().Add(f.wait)
	for time.Now().Before(deadline) {
		res, err := rdb.XRead(ctx, &redis.XReadArgs{
			Streams: []string{redisx.StreamEvents, lastID}, Block: 2 * time.Second, Count: 50,
		}).Result()
		if err != nil && !errors.Is(err, redis.Nil) {
			return nil, err
		}
		for _, s := range res {
			for _, m := range s.Messages {
				lastID = m.ID
				if m.Values["job_id"] != job.ID.String() {
					continue
				}
				typ := m.Values["type"]
				fmt.Println("event:", typ)
				if typ == string(dispatcher.EventRunning) {
					continue
				}
				return finalResult(ctx, repo, job.ID)
			}
		}
	}
	return nil, fmt.Errorf("no result for job %s after %s (is dispatcher running?)", job.ID, f.wait)
}

func finalResult(ctx context.Context, repo *postgres.Repo, id uuid.UUID) (*segv1.SegmentResponse, error) {
	j, err := repo.GetJob(ctx, id)
	if err != nil {
		return nil, err
	}
	fmt.Printf("status=%s attempts=%d concepts=%v\n", j.Status, j.Attempts, j.Concepts)
	if j.Status != domain.JobDone {
		return nil, fmt.Errorf("job failed: %s: %s", j.ErrorCode, j.ErrorMessage)
	}
	var resp segv1.SegmentResponse
	if err := protojson.Unmarshal(j.Result, &resp); err != nil {
		return nil, fmt.Errorf("decode result: %w", err)
	}
	return &resp, nil
}

func download(ctx context.Context, store *s3.Store, resp *segv1.SegmentResponse, dir string) error {
	if dir == "" {
		return nil
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, img := range resp.GetImages() {
		for _, k := range []string{img.GetOverlayKey(), img.GetCutoutKey(), img.GetProductKey()} {
			if k == "" {
				continue
			}
			b, err := store.Get(ctx, k)
			if err != nil {
				return err
			}
			dst := filepath.Join(dir, filepath.Base(k))
			if err := os.WriteFile(dst, b, 0o644); err != nil {
				return err
			}
			fmt.Println("saved", dst)
		}
	}
	return nil
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
