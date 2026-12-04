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

	"github.com/sergeybataev/wilma-hub/internal/api"
	"github.com/sergeybataev/wilma-hub/internal/config"
	"github.com/sergeybataev/wilma-hub/internal/intelligence"
	"github.com/sergeybataev/wilma-hub/internal/notifier"
	"github.com/sergeybataev/wilma-hub/internal/notifier/slack"
	"github.com/sergeybataev/wilma-hub/internal/notifier/telegram"
	"github.com/sergeybataev/wilma-hub/internal/orchestrator"
	"github.com/sergeybataev/wilma-hub/internal/store"
	"github.com/sergeybataev/wilma-hub/internal/store/postgres"
	"github.com/sergeybataev/wilma-hub/internal/store/sqlite"
	"github.com/sergeybataev/wilma-hub/internal/store/sqlstore"
	"github.com/sergeybataev/wilma-hub/internal/telemetry"
	"github.com/sergeybataev/wilma-hub/internal/wilma"
)

var version = "dev"

func main() {
	boot, err := config.LoadBootConfig()
	if err != nil {
		slog.Error("invalid boot configuration", "err", err)
		os.Exit(1)
	}
	if boot.ServiceVersion == "dev" && version != "dev" {
		boot.ServiceVersion = version
	}

	level := slog.LevelInfo
	switch boot.LogLevel {
	case "debug":
		level = slog.LevelDebug
	case "warn":
		level = slog.LevelWarn
	case "error":
		level = slog.LevelError
	}
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	var dbStore *sqlstore.DBStore
	switch boot.StorageDriver {
	case "postgres":
		dbStore, err = postgres.Open(ctx, boot.DatabaseURL)
	case "sqlite":
		dbStore, err = sqlite.Open(ctx, boot.DatabaseURL)
	}
	if err != nil {
		logger.Error("open store failed", "driver", boot.StorageDriver, "err", err)
		os.Exit(1)
	}
	defer dbStore.Close()

	if boot.AutoMigrate {
		if err := store.RunMigrations(ctx, boot.StorageDriver, dbStore.DB()); err != nil {
			logger.Error("database migration failed", "err", err)
			os.Exit(1)
		}
	}

	overrides := make(map[string]store.StudentMetadata)
	bootCfg, err := config.LoadBootstrapConfig(boot)
	if err != nil {
		logger.Error("load bootstrap config failed", "err", err)
		os.Exit(1)
	}
	if bootCfg != nil {
		if err := dbStore.SeedBootstrap(ctx, *bootCfg, boot.BootstrapOverwrite); err != nil {
			logger.Error("seed bootstrap config failed", "err", err)
			os.Exit(1)
		}
		for _, ov := range bootCfg.StudentOverrides {
			if ov.StudentNumber != "" {
				overrides[ov.StudentNumber] = store.StudentMetadata{
					Nickname:       ov.Nickname,
					SchoolLabel:    ov.SchoolLabel,
					SchoolAddress:  ov.SchoolAddress,
					CommuteTag:     ov.CommuteTag,
					GradeScaleHint: ov.GradeScaleHint,
				}
			}
		}
	}

	tel, err := telemetry.New(ctx, boot)
	if err != nil {
		logger.Error("telemetry init failed", "err", err)
		os.Exit(1)
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tel.Shutdown(shutCtx)
	}()

	wilmaClient := wilma.NewClient()
	llmClient := intelligence.NewOpenAICompatClient()
	notifiers := []notifier.Notifier{
		telegram.New(logger),
		slack.New(),
	}

	orch := orchestrator.New(dbStore, wilmaClient, wilmaClient, llmClient, notifiers, tel, overrides, boot.ServiceVersion, logger)
	if err := orch.Start(ctx); err != nil {
		logger.Error("orchestrator startup failed", "err", err)
		os.Exit(1)
	}

	handler := api.NewHandler(dbStore, orch, tel)
	httpSrv := &http.Server{
		Addr:              boot.HTTPListenAddr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		logger.Info("wilma-hub listening", "addr", boot.HTTPListenAddr, "driver", boot.StorageDriver, "telemetry", boot.TelemetryExporter)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server error", "err", err)
			stop()
		}
	}()

	<-ctx.Done()
	logger.Info("shutting down gracefully")
	shutCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_ = httpSrv.Shutdown(shutCtx)
}
