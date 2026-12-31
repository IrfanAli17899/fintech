package main

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/irfanali17899/fintech/internal/app"
	"github.com/irfanali17899/fintech/internal/config"
	"github.com/irfanali17899/fintech/ledger"
	"github.com/irfanali17899/fintech/payments"
	platformconfig "github.com/irfanali17899/fintech/platform/config"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/platform/obs"
	"github.com/irfanali17899/fintech/rails"
)

func main() {
	cfg, skipped, err := platformconfig.FromEnv(config.Load)
	if err != nil {
		fatal("config", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	otelLogs, shutdownTelemetry, err := obs.Start(ctx, obs.Telemetry{
		Endpoint:       cfg.OTLPEndpoint,
		Service:        "fintech",
		Environment:    cfg.Env,
		SampleRatio:    cfg.TraceSampleRatio,
		MetricInterval: 10 * time.Second,
	})
	if err != nil {
		fatal("telemetry", err)
	}
	defer func() {
		// its own deadline: the signal context is already cancelled here
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := shutdownTelemetry(sctx); err != nil {
			slog.Error("telemetry flush failed", "error", err)
		}
	}()

	level, _ := obs.ParseLevel(cfg.LogLevel) // validated by config
	var extra []slog.Handler
	if otelLogs != nil {
		extra = append(extra, otelLogs)
	}
	slog.SetDefault(obs.NewLogger(os.Stdout, level, cfg.Env == config.Prod, extra...))
	for _, k := range skipped {
		slog.Warn(".env key ignored, already set in the environment", "key", k)
	}
	slog.Info("telemetry", "otlp_endpoint", cfg.OTLPEndpoint, "trace_sample_ratio", cfg.TraceSampleRatio)

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		fatal("database", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.DBMaxOpen)
	db.SetMaxIdleConns(cfg.DBMaxOpen)
	// the append-only guarantees are triggers and grants; a superuser can
	// switch off the one and ignores the other
	if super, err := db.IsSuperuser(ctx); err != nil {
		fatal("database", err)
	} else if super && cfg.Env == config.Prod {
		fatal("database", errors.New("refusing to run as a Postgres superuser in prod; use a role that owns the schemas"))
	}

	// the modules of this deployment, in dependency order
	railsMod := rails.New(db)
	ledgerMod := ledger.New(db, ledger.WithMaxBackdate(cfg.MaxBackdate), ledger.WithKeyTTL(cfg.KeyTTL))
	paymentsMod := payments.New(db, ledgerMod.API(), railsMod.Registry())
	mods := []app.Module{railsMod, ledgerMod, paymentsMod}

	if err := app.Prepare(ctx, db, cfg.DatabaseURL, mods); err != nil {
		fatal("prepare", err)
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		fatal("listen", err)
	}
	adminLn, err := net.Listen("tcp", cfg.AdminAddr)
	if err != nil {
		fatal("listen admin", err)
	}
	srv := &app.Server{DB: db, Modules: mods, RequestTimeout: cfg.RequestTimeout, ShutdownTimeout: cfg.ShutdownTimeout}
	if err := srv.Run(ctx, ln, adminLn); err != nil {
		fatal("server", err)
	}
}

func fatal(stage string, err error) {
	slog.Error("start-up failed", "stage", stage, "error", err)
	os.Exit(1)
}
