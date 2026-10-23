package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"syscall"

	"github.com/irfanali17899/fintech/internal/app"
	"github.com/irfanali17899/fintech/internal/config"
	"github.com/irfanali17899/fintech/ledger"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails"
)

func main() {
	cfg, skipped, err := config.FromEnv()
	if err != nil {
		log.Fatal(err)
	}
	for _, k := range skipped {
		log.Printf(".env: %s ignored, already set in the environment", k)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()
	db.SetMaxOpenConns(cfg.DBMaxOpen)
	db.SetMaxIdleConns(cfg.DBMaxOpen)

	// the modules of this deployment, in dependency order
	railsMod := rails.New(db)
	ledgerMod := ledger.New(db, railsMod.Registry())
	mods := []app.Module{railsMod, ledgerMod}

	if err := app.Prepare(ctx, db, cfg.DatabaseURL, mods); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", cfg.Addr)
	if err != nil {
		log.Fatal(err)
	}
	srv := &app.Server{DB: db, Modules: mods, RequestTimeout: cfg.RequestTimeout, ShutdownTimeout: cfg.ShutdownTimeout}
	if err := srv.Run(ctx, ln); err != nil {
		log.Fatal(err)
	}
}
