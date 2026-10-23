package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/irfanali17899/fintech/internal/app"
	"github.com/irfanali17899/fintech/internal/config"
	"github.com/irfanali17899/fintech/ledger"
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
	level, _ := obs.ParseLevel(cfg.LogLevel) // validated by config
	slog.SetDefault(obs.NewLogger(os.Stdout, level, cfg.Env == config.Prod))
	for _, k := range skipped {
		slog.Warn(".env key ignored, already set in the environment", "key", k)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		fatal("database", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.DBMaxOpen)
	db.SetMaxIdleConns(cfg.DBMaxOpen)

	// the modules of this deployment, in dependency order
	railsMod := rails.New(db)
	ledgerMod := ledger.New(db, railsMod.Registry())
	mods := []app.Module{railsMod, ledgerMod}

	if err := app.Prepare(ctx, db, cfg.DatabaseURL, mods); err != nil {
		fatal("prepare", err)
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		fatal("listen", err)
	}
	srv := &app.Server{DB: db, Modules: mods, RequestTimeout: cfg.RequestTimeout, ShutdownTimeout: cfg.ShutdownTimeout}
	if err := srv.Run(ctx, ln); err != nil {
		fatal("server", err)
	}
}

func fatal(stage string, err error) {
	slog.Error("start-up failed", "stage", stage, "error", err)
	os.Exit(1)
}
