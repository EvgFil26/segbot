// Package s3 — работа с MinIO/S3: один приватный бакет, префиксы inputs/ и outputs/.
package s3

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/google/uuid"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
	"github.com/minio/minio-go/v7/pkg/lifecycle"
)

// ErrNotFound — объекта нет в бакете (например, удалён lifecycle-правилом).
var ErrNotFound = errors.New("object not found")

// ErrLifecycleUnsupported — бакет создан, но правило удаления не применилось.
var ErrLifecycleUnsupported = errors.New("bucket lifecycle not supported")

// Store — обёртка над бакетом.
type Store struct {
	c      *minio.Client
	bucket string
}

// Config — параметры подключения.
type Config struct {
	Endpoint, AccessKey, SecretKey, Bucket string
	UseSSL                                 bool
}

// New создаёт клиент без сетевых вызовов.
func New(cfg Config) (*Store, error) {
	c, err := minio.New(cfg.Endpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""),
		Secure: cfg.UseSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("create s3 client: %w", err)
	}
	return &Store{c: c, bucket: cfg.Bucket}, nil
}

// EnsureBucket создаёт бакет и правило удаления inputs/ и outputs/ через retentionDays.
func (s *Store) EnsureBucket(ctx context.Context, retentionDays int) error {
	exists, err := s.c.BucketExists(ctx, s.bucket)
	if err != nil {
		return fmt.Errorf("check bucket: %w", err)
	}
	if !exists {
		if err := s.c.MakeBucket(ctx, s.bucket, minio.MakeBucketOptions{}); err != nil {
			return fmt.Errorf("make bucket: %w", err)
		}
	}
	cfg := lifecycle.NewConfiguration()
	for _, prefix := range []string{"inputs/", "outputs/"} {
		cfg.Rules = append(cfg.Rules, lifecycle.Rule{
			ID:         "expire-" + prefix[:len(prefix)-1],
			Status:     "Enabled",
			RuleFilter: lifecycle.Filter{Prefix: prefix},
			Expiration: lifecycle.Expiration{Days: lifecycle.ExpirationDays(retentionDays)},
		})
	}
	if err := s.c.SetBucketLifecycle(ctx, s.bucket, cfg); err != nil {
		// Не все S3-совместимые хранилища поддерживают lifecycle (например, SeaweedFS).
		// Это не повод не стартовать: старые файлы тогда чистятся вручную.
		return fmt.Errorf("%w: %v", ErrLifecycleUnsupported, err)
	}
	return nil
}

// Ping проверяет доступность бакета (для /readyz).
func (s *Store) Ping(ctx context.Context) error {
	ok, err := s.c.BucketExists(ctx, s.bucket)
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("bucket %q does not exist", s.bucket)
	}
	return nil
}

// NewInputKey возвращает ключ inputs/{YYYY-MM-DD}/{uuid}.{ext}.
func NewInputKey(now time.Time, ext string) string {
	return fmt.Sprintf("inputs/%s/%s.%s", now.UTC().Format("2006-01-02"), uuid.NewString(), ext)
}

// Put загружает объект.
func (s *Store) Put(ctx context.Context, key string, data []byte, contentType string) error {
	_, err := s.c.PutObject(ctx, s.bucket, key, bytes.NewReader(data), int64(len(data)),
		minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

// Get скачивает объект целиком.
func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	obj, err := s.c.GetObject(ctx, s.bucket, key, minio.GetObjectOptions{})
	if err != nil {
		return nil, fmt.Errorf("get %s: %w", key, err)
	}
	defer obj.Close()
	data, err := io.ReadAll(obj)
	if err != nil {
		if minio.ToErrorResponse(err).Code == "NoSuchKey" {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	return data, nil
}

// Exists проверяет наличие объекта.
func (s *Store) Exists(ctx context.Context, key string) (bool, error) {
	_, err := s.c.StatObject(ctx, s.bucket, key, minio.StatObjectOptions{})
	if err == nil {
		return true, nil
	}
	if minio.ToErrorResponse(err).Code == "NoSuchKey" {
		return false, nil
	}
	return false, fmt.Errorf("stat %s: %w", key, err)
}
