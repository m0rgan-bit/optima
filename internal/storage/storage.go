// Package storage отвечает за хранение файлов (картинок товаров) в MinIO.
package storage

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"

	"github.com/m0rgan-bit/optima/internal/config"
)

type Storage struct {
	client    *minio.Client
	bucket    string
	publicURL string
}

// New подключается к MinIO, создаёт бакет, если его ещё нет, и разрешает всем читать файлы из него.
func New(ctx context.Context, cfg config.Config) (*Storage, error) {
	client, err := minio.New(cfg.MinIOEndpoint, &minio.Options{
		Creds:  credentials.NewStaticV4(cfg.MinIOAccessKey, cfg.MinIOSecretKey, ""),
		Secure: cfg.MinIOUseSSL,
	})
	if err != nil {
		return nil, fmt.Errorf("create minio client: %w", err)
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	exists, err := client.BucketExists(ctx, cfg.MinIOBucket)
	if err != nil {
		return nil, fmt.Errorf("check bucket: %w", err)
	}
	if !exists {
		if err := client.MakeBucket(ctx, cfg.MinIOBucket, minio.MakeBucketOptions{}); err != nil {
			return nil, fmt.Errorf("create bucket: %w", err)
		}
	}
	if err := client.SetBucketPolicy(ctx, cfg.MinIOBucket, publicReadPolicy(cfg.MinIOBucket)); err != nil {
		return nil, fmt.Errorf("set bucket policy: %w", err)
	}

	return &Storage{client: client, bucket: cfg.MinIOBucket, publicURL: cfg.MinIOPublicURL}, nil
}

// publicReadPolicy разрешает всем скачивать файлы по прямой ссылке (s3:GetObject),
// но не разрешает смотреть список файлов в бакете и что-либо загружать или удалять.
func publicReadPolicy(bucket string) string {
	return fmt.Sprintf(`{
  "Version": "2012-10-17",
  "Statement": [{
    "Effect": "Allow",
    "Principal": {"AWS": ["*"]},
    "Action": ["s3:GetObject"],
    "Resource": ["arn:aws:s3:::%s/*"]
  }]
}`, bucket)
}

// URL возвращает ссылку, по которой файл с таким ключом открывается в браузере.
func (s *Storage) URL(key string) string {
	return strings.TrimRight(s.publicURL, "/") + "/" + s.bucket + "/" + key
}

// Put загружает файл в хранилище под указанным ключом.
func (s *Storage) Put(ctx context.Context, key string, r io.Reader, size int64, contentType string) error {
	_, err := s.client.PutObject(ctx, s.bucket, key, r, size, minio.PutObjectOptions{ContentType: contentType})
	if err != nil {
		return fmt.Errorf("put object %q: %w", key, err)
	}
	return nil
}

// Delete удаляет файл. Если такого файла нет, это не ошибка.
func (s *Storage) Delete(ctx context.Context, key string) error {
	if err := s.client.RemoveObject(ctx, s.bucket, key, minio.RemoveObjectOptions{}); err != nil {
		return fmt.Errorf("remove object %q: %w", key, err)
	}
	return nil
}
