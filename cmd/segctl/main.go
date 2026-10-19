// segctl — dev-утилита: загружает картинку в S3 и вызывает воркер напрямую по gRPC.
// Нужна для проверки воркера без бота (критерий приёмки M1).
//
//	segctl -image photo.jpg -concepts "car:машины,person:люди" [-mode product] [-out ./out]
//
// Берёт S3_* и WORKER_GRPC_ADDR из окружения (см. .env.example).
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/storage/s3"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "segctl:", err)
		os.Exit(1)
	}
}

func run() error {
	image := flag.String("image", "", "путь к JPEG/PNG/WebP")
	concepts := flag.String("concepts", "", `концепты "text_en:label_ru,..."`)
	mode := flag.String("mode", "general", "general | product")
	outDir := flag.String("out", "", "куда скачать результаты (пусто — не скачивать)")
	flag.Parse()
	if *image == "" || *concepts == "" {
		flag.Usage()
		return fmt.Errorf("-image and -concepts are required")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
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
	if err := store.EnsureBucket(ctx, 7); err != nil {
		return err
	}

	data, err := os.ReadFile(*image)
	if err != nil {
		return fmt.Errorf("read image: %w", err)
	}
	ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(*image)), ".")
	key := s3.NewInputKey(time.Now(), ext)
	if err := store.Put(ctx, key, data, "image/"+ext); err != nil {
		return err
	}

	req := &segv1.SegmentRequest{JobId: uuid.NewString(), InputKeys: []string{key}, Mode: segv1.Mode_MODE_GENERAL}
	if *mode == "product" {
		req.Mode = segv1.Mode_MODE_PRODUCT
	}
	for _, part := range strings.Split(*concepts, ",") {
		en, ru, _ := strings.Cut(strings.TrimSpace(part), ":")
		req.Concepts = append(req.Concepts, &segv1.Concept{TextEn: en, LabelRu: ru})
	}

	conn, err := grpc.NewClient(env("WORKER_GRPC_ADDR", "localhost:50051"),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("dial worker: %w", err)
	}
	defer conn.Close()

	resp, err := segv1.NewSegmentationServiceClient(conn).Segment(ctx, req)
	if err != nil {
		return fmt.Errorf("segment: %w", err)
	}
	fmt.Println(protojson.MarshalOptions{Multiline: true}.Format(resp))

	if *outDir == "" {
		return nil
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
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
			dst := filepath.Join(*outDir, filepath.Base(k))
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
