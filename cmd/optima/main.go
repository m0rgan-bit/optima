package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/m0rgan-bit/optima/internal/auth"
	"github.com/m0rgan-bit/optima/internal/config"
	"github.com/m0rgan-bit/optima/internal/database"
	"github.com/m0rgan-bit/optima/internal/db"
	"github.com/m0rgan-bit/optima/internal/httpapi"
	"github.com/m0rgan-bit/optima/internal/storage"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))

	cfg, err := config.Load()
	if err != nil {
		log.Error("invalid config", "err", err)
		os.Exit(1)
	}

	// Ctrl+C или сигнал остановки отменяют ctx, и всё приложение начинает завершаться.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := database.Migrate(cfg.DatabaseURL); err != nil {
		log.Error("migrations failed", "err", err)
		os.Exit(1)
	}
	log.Info("migrations applied")

	pool, err := database.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Error("database connection failed", "err", err)
		os.Exit(1)
	}
	defer pool.Close()

	imgStore := connectStorage(ctx, cfg, log)
	log.Info("object storage ready", "bucket", cfg.MinIOBucket)

	tokens, err := auth.NewTokenManager(cfg.JWTSecret, cfg.JWTTTL)
	if err != nil {
		log.Error("token manager failed", "err", err)
		os.Exit(1)
	}

	// queries — сгенерированные sqlc функции, работающие через пул соединений
	queries := db.New(pool)

	srv := &http.Server{
		Addr: ":" + cfg.HTTPPort,
		Handler: httpapi.NewRouter(httpapi.Deps{
			DB:         pool,
			Categories: queries,
			Users:      queries,
			Products:   queries,
			Images:     queries,
			Files:      imgStore,
			Tokens:     tokens,
			Log:        log,
		}),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second, // с запасом на загрузку картинок до 5 МБ
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	log.Info("server starting", "addr", srv.Addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Error("server failed", "err", err)
		os.Exit(1)
	}
	log.Info("server stopped")
}

// connectStorage подключается к MinIO. При запуске через Docker Compose хранилище может
// подняться чуть позже приложения, поэтому делаем несколько попыток, прежде чем сдаться.
func connectStorage(ctx context.Context, cfg config.Config, log *slog.Logger) *storage.Storage {
	const attempts = 15
	for i := 1; ; i++ {
		s, err := storage.New(ctx, cfg)
		if err == nil {
			return s
		}
		if i == attempts {
			log.Error("object storage failed", "err", err)
			os.Exit(1)
		}
		log.Warn("object storage not ready, retrying", "attempt", i, "err", err)
		select {
		case <-ctx.Done():
			os.Exit(1)
		case <-time.After(2 * time.Second):
		}
	}
}
