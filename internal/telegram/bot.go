// Package telegram — обработчики Telegram: команды, приём фото, диалог, кнопки.
package telegram

import (
	"context"
	"errors"
	"hash/fnv"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/prometheus/client_golang/prometheus"
	"google.golang.org/protobuf/encoding/protojson"

	segv1 "github.com/EvgFil26/segbot/gen/go/segmentation/v1"
	"github.com/EvgFil26/segbot/internal/dialog"
	"github.com/EvgFil26/segbot/internal/domain"
	"github.com/EvgFil26/segbot/internal/jobs"
	"github.com/EvgFil26/segbot/internal/storage/s3"
	"github.com/EvgFil26/segbot/internal/telegram/api"
)

// ObjectStore — нужные боту операции с S3.
type ObjectStore interface {
	Put(ctx context.Context, key string, data []byte, contentType string) error
	Get(ctx context.Context, key string) ([]byte, error)
}

// Repo — нужные боту операции с БД.
type Repo interface {
	UpsertUser(ctx context.Context, u domain.User) error
	GetJob(ctx context.Context, id uuid.UUID) (*domain.Job, error)
}

// Config — параметры бота.
type Config struct {
	FreeDailyQuota int
	PromptMaxLen   int
	MaxConcepts    int
	Shards         int           // параллельных обработчиков; апдейты одного пользователя идут по порядку
	PollTimeout    time.Duration // long polling, по умолчанию 30 с
}

// Bot — Telegram-сервис.
type Bot struct {
	tg      *api.Client
	jobs    *jobs.Service
	dialogs *dialog.Store
	repo    Repo
	store   ObjectStore
	cfg     Config
	log     *slog.Logger
	created *prometheus.CounterVec
	now     func() time.Time
}

// NewBot создаёт бота. created — счётчик segbot_jobs_created_total (может быть nil).
func NewBot(tg *api.Client, js *jobs.Service, ds *dialog.Store, repo Repo, store ObjectStore,
	cfg Config, log *slog.Logger, created *prometheus.CounterVec) *Bot {
	if cfg.Shards < 1 {
		cfg.Shards = 8
	}
	if cfg.PollTimeout <= 0 {
		cfg.PollTimeout = 30 * time.Second
	}
	return &Bot{tg: tg, jobs: js, dialogs: ds, repo: repo, store: store, cfg: cfg, log: log, created: created, now: time.Now}
}

// Commands — меню команд этапа 1.
var Commands = []api.BotCommand{
	{Command: "start", Description: "Как пользоваться"},
	{Command: "help", Description: "Примеры запросов и лимиты"},
	{Command: "cancel", Description: "Сбросить текущий запрос"},
}

// Run — long polling до отмены ctx. Апдейты одного пользователя обрабатываются
// строго по порядку (шардирование по user_id), разных — параллельно.
func (b *Bot) Run(ctx context.Context) error {
	if err := b.tg.SetMyCommands(ctx, Commands); err != nil {
		b.log.Warn("set commands failed", "error", err)
	}
	shards := make([]chan api.Update, b.cfg.Shards)
	var wg sync.WaitGroup
	for i := range shards {
		shards[i] = make(chan api.Update, 64)
		wg.Add(1)
		go func(ch chan api.Update) {
			defer wg.Done()
			for u := range ch {
				b.handle(context.WithoutCancel(ctx), u)
			}
		}(shards[i])
	}
	defer func() {
		for _, ch := range shards {
			close(ch)
		}
		wg.Wait()
	}()

	var offset int64
	for ctx.Err() == nil {
		ups, err := b.tg.GetUpdates(ctx, offset, int(b.cfg.PollTimeout.Seconds()))
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			wait := time.Second
			if ra := api.RetryAfter(err); ra > 0 {
				wait = ra
			}
			b.log.Error("getUpdates failed", "error", err)
			sleep(ctx, wait)
			continue
		}
		for _, u := range ups {
			offset = u.UpdateID + 1
			shards[shardOf(userOf(u), len(shards))] <- u
		}
	}
	return nil
}

func userOf(u api.Update) int64 {
	switch {
	case u.Message != nil && u.Message.From != nil:
		return u.Message.From.ID
	case u.CallbackQuery != nil:
		return u.CallbackQuery.From.ID
	}
	return 0
}

func shardOf(userID int64, n int) int {
	h := fnv.New32a()
	var buf [8]byte
	for i := range buf {
		buf[i] = byte(userID >> (8 * i))
	}
	_, _ = h.Write(buf[:])
	return int(h.Sum32() % uint32(n))
}

func (b *Bot) handle(ctx context.Context, u api.Update) {
	defer func() {
		if r := recover(); r != nil {
			b.log.Error("panic in handler", "panic", r, "update_id", u.UpdateID)
		}
	}()
	switch {
	case u.CallbackQuery != nil:
		b.handleCallback(ctx, u.CallbackQuery)
	case u.Message != nil:
		b.handleMessage(ctx, u.Message)
	}
}

// --- сообщения ---------------------------------------------------------------

func (b *Bot) handleMessage(ctx context.Context, m *api.Message) {
	if m.Chat.Type != "private" || m.From == nil || m.From.IsBot {
		return // этап 1: только личные чаты
	}
	uid, chat := m.From.ID, m.Chat.ID
	log := b.log.With("user_id", uid)
	if err := b.repo.UpsertUser(ctx, domain.User{
		ID: uid, Username: m.From.Username, FirstName: m.From.FirstName, LanguageCode: m.From.LanguageCode,
	}); err != nil {
		log.Error("upsert user failed", "error", err)
		b.send(ctx, chat, textTryAgain)
		return
	}

	text := strings.TrimSpace(m.Text)
	switch {
	case strings.HasPrefix(text, "/start"):
		b.send(ctx, chat, textStart(b.jobs.QuotaLeft(ctx, uid)))
	case strings.HasPrefix(text, "/help"):
		b.send(ctx, chat, textHelp(b.cfg.MaxConcepts))
	case strings.HasPrefix(text, "/cancel"):
		_ = b.dialogs.Clear(ctx, uid)
		b.send(ctx, chat, textCancelled)
	case len(m.Photo) > 0 || m.Document != nil:
		b.handleImage(ctx, log, m)
	case text != "" && !strings.HasPrefix(text, "/"):
		b.handleText(ctx, log, uid, chat, text)
	case m.Video != nil || m.Sticker != nil || m.Voice != nil || m.Animation != nil:
		b.send(ctx, chat, textOnlyPhotos)
	}
}

// imageRef — что скачивать: file_id, расширение, размер.
type imageRef struct {
	fileID string
	ext    string
	size   int64
}

func pickImage(m *api.Message) (imageRef, bool) {
	if len(m.Photo) > 0 {
		best := m.Photo[0]
		for _, p := range m.Photo[1:] {
			if p.Width*p.Height > best.Width*best.Height {
				best = p
			}
		}
		return imageRef{fileID: best.FileID, ext: "jpeg", size: best.FileSize}, true
	}
	if d := m.Document; d != nil {
		switch d.MimeType {
		case "image/jpeg":
			return imageRef{d.FileID, "jpeg", d.FileSize}, true
		case "image/png":
			return imageRef{d.FileID, "png", d.FileSize}, true
		case "image/webp":
			return imageRef{d.FileID, "webp", d.FileSize}, true
		}
	}
	return imageRef{}, false
}

func (b *Bot) handleImage(ctx context.Context, log *slog.Logger, m *api.Message) {
	uid, chat := m.From.ID, m.Chat.ID
	img, ok := pickImage(m)
	if !ok {
		b.send(ctx, chat, textOnlyPhotos)
		return
	}
	if img.size > api.MaxDownloadBytes {
		b.send(ctx, chat, textFileTooBig)
		return
	}
	caption := strings.TrimSpace(m.Caption)
	if caption == "" {
		key, err := b.saveImage(ctx, img)
		if err != nil {
			b.replyDownloadError(ctx, log, chat, err)
			return
		}
		if err := b.dialogs.SetAwaiting(ctx, uid, []string{key}); err != nil {
			log.Error("save dialog failed", "error", err)
			b.send(ctx, chat, textTryAgain)
			return
		}
		b.send(ctx, chat, textAskPrompt)
		return
	}
	// Фото с подписью: новый запрос, сохранённое ранее фото больше не нужно.
	_ = b.dialogs.Clear(ctx, uid)
	b.createJob(ctx, log, uid, chat, caption, func() ([]string, error) {
		key, err := b.saveImage(ctx, img)
		return []string{key}, err
	})
}

func (b *Bot) handleText(ctx context.Context, log *slog.Logger, uid, chat int64, text string) {
	sess, err := b.dialogs.Get(ctx, uid)
	if err != nil {
		log.Error("load dialog failed", "error", err)
		b.send(ctx, chat, textTryAgain)
		return
	}
	state := sess.State
	action, _ := dialog.Decide(state, dialog.Text)
	if action != dialog.CreateJobFromSavedPhoto {
		b.send(ctx, chat, textPhotoFirst)
		return
	}
	ok := b.createJob(ctx, log, uid, chat, text, func() ([]string, error) { return sess.InputKeys, nil })
	if ok {
		_ = b.dialogs.Clear(ctx, uid)
	}
}

// createJob: резерв → входные файлы → статусное сообщение → задача в БД и очередь.
func (b *Bot) createJob(ctx context.Context, log *slog.Logger, uid, chat int64, prompt string,
	inputs func() ([]string, error)) bool {
	res, err := b.jobs.Reserve(ctx, uid, prompt)
	if err != nil {
		b.replyReserveError(ctx, log, chat, err)
		return false
	}
	keys, err := inputs()
	if err != nil {
		b.jobs.Release(ctx, res)
		b.replyDownloadError(ctx, log, chat, err)
		return false
	}
	status, err := b.tg.SendMessage(ctx, chat, textQueuedFirst, nil)
	if err != nil {
		b.jobs.Release(ctx, res)
		log.Error("send status message failed", "error", err)
		return false
	}
	id, before, err := b.jobs.Commit(ctx, res, jobs.CommitParams{
		ChatID: chat, Mode: domain.ModeGeneral, InputKeys: keys, StatusMessageID: status.MessageID,
	})
	if err != nil {
		b.jobs.Release(ctx, res)
		log.Error("commit job failed", "error", err)
		_ = b.tg.EditMessageText(ctx, chat, status.MessageID, textTryAgain)
		return false
	}
	if b.created != nil {
		b.created.WithLabelValues(string(domain.ModeGeneral)).Inc()
	}
	log.Info("job created", "job_id", id.String(), "queue_before", before)
	if before > 0 {
		_ = b.tg.EditMessageText(ctx, chat, status.MessageID, textQueued(before))
	}
	return true
}

func (b *Bot) saveImage(ctx context.Context, img imageRef) (string, error) {
	f, err := b.tg.GetFile(ctx, img.fileID)
	if err != nil {
		return "", err
	}
	if f.FileSize > api.MaxDownloadBytes {
		return "", errTooBig
	}
	data, err := b.tg.DownloadFile(ctx, f.FilePath)
	if err != nil {
		return "", err
	}
	key := s3.NewInputKey(b.now(), img.ext)
	if err := b.store.Put(ctx, key, data, "image/"+img.ext); err != nil {
		return "", err
	}
	return key, nil
}

var errTooBig = errors.New("file too big")

func (b *Bot) replyDownloadError(ctx context.Context, log *slog.Logger, chat int64, err error) {
	if errors.Is(err, errTooBig) {
		b.send(ctx, chat, textFileTooBig)
		return
	}
	log.Error("download image failed", "error", err)
	b.send(ctx, chat, textTryAgain)
}

func (b *Bot) replyReserveError(ctx context.Context, log *slog.Logger, chat int64, err error) {
	switch {
	case errors.Is(err, jobs.ErrBusy):
		b.send(ctx, chat, textBusy)
	case errors.Is(err, jobs.ErrBlocked):
		b.send(ctx, chat, textBlocked)
	case errors.Is(err, jobs.ErrPromptLength):
		b.send(ctx, chat, textPromptLength(b.cfg.PromptMaxLen))
	case errors.Is(err, jobs.ErrQuota):
		b.send(ctx, chat, textQuota(b.cfg.FreeDailyQuota))
	default:
		log.Error("reserve failed", "error", err)
		b.send(ctx, chat, textTryAgain)
	}
}

// --- кнопки ------------------------------------------------------------------

// Keyboard — кнопки под результатом.
func Keyboard(jobID uuid.UUID) *api.InlineKeyboardMarkup {
	id := jobID.String()
	return &api.InlineKeyboardMarkup{InlineKeyboard: [][]api.InlineKeyboardButton{{
		{Text: buttonCutout, CallbackData: "cut:" + id},
		{Text: buttonAnotherQuery, CallbackData: "retry:" + id},
	}}}
}

func (b *Bot) handleCallback(ctx context.Context, q *api.CallbackQuery) {
	log := b.log.With("user_id", q.From.ID)
	action, rawID, _ := strings.Cut(q.Data, ":")
	id, err := uuid.Parse(rawID)
	if err != nil || (action != "cut" && action != "retry") {
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, "")
		return
	}
	job, err := b.repo.GetJob(ctx, id)
	if err != nil {
		log.Warn("callback job lookup failed", "job_id", rawID, "error", err)
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, textTryAgain)
		return
	}
	if job.UserID != q.From.ID {
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, textNotYourJob)
		return
	}
	chat := job.ChatID
	switch action {
	case "cut":
		b.sendCutout(ctx, log, q, job)
	case "retry":
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, "")
		if err := b.dialogs.SetAwaiting(ctx, job.UserID, job.InputKeys); err != nil {
			log.Error("save dialog failed", "error", err)
			b.send(ctx, chat, textTryAgain)
			return
		}
		b.send(ctx, chat, textAskPrompt)
	}
}

func (b *Bot) sendCutout(ctx context.Context, log *slog.Logger, q *api.CallbackQuery, job *domain.Job) {
	var resp segv1.SegmentResponse
	if err := protojson.Unmarshal(job.Result, &resp); err != nil || len(resp.GetImages()) == 0 ||
		resp.GetImages()[0].GetCutoutKey() == "" {
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, textNothingToCut)
		return
	}
	data, err := b.store.Get(ctx, resp.GetImages()[0].GetCutoutKey())
	if errors.Is(err, s3.ErrNotFound) {
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, "")
		b.send(ctx, job.ChatID, textPhotoExpired)
		return
	}
	if err != nil {
		log.Error("get cutout failed", "error", err)
		_ = b.tg.AnswerCallbackQuery(ctx, q.ID, textTryAgain)
		return
	}
	_ = b.tg.AnswerCallbackQuery(ctx, q.ID, "")
	if _, err := b.tg.SendDocument(ctx, job.ChatID, "cutout.png", data, textCutoutCaption); err != nil {
		log.Error("send cutout failed", "error", err)
	}
}

func (b *Bot) send(ctx context.Context, chat int64, text string) {
	if _, err := b.tg.SendMessage(ctx, chat, text, nil); err != nil {
		b.log.Error("send message failed", "chat_id", chat, "error", err)
	}
}

func sleep(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
