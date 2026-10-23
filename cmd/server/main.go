package main

import (
	"context"
	"log"
	"net"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/irfanali17899/fintech/internal/app"
	"github.com/irfanali17899/fintech/ledger"
	"github.com/irfanali17899/fintech/platform/database"
	"github.com/irfanali17899/fintech/rails"
)

func main() {
	dbURL := env("DATABASE_URL", "postgres://fintech:fintech@localhost:5432/fintech?sslmode=disable")
	addr := env("ADDR", ":4000")

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Connect(ctx, dbURL)
	if err != nil {
		log.Fatalf("database: %v", err)
	}
	defer db.Close()
	if v := os.Getenv("DB_MAX_OPEN"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			log.Fatalf("DB_MAX_OPEN must be a positive integer, got %q", v)
		}
		db.SetMaxOpenConns(n)
		db.SetMaxIdleConns(n)
	}

	// the modules of this deployment, in dependency order
	railsMod := rails.New(db)
	ledgerMod := ledger.New(db, railsMod.Registry())
	mods := []app.Module{railsMod, ledgerMod}

	if err := app.Prepare(ctx, db, dbURL, mods); err != nil {
		log.Fatal(err)
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatal(err)
	}
	srv := &app.Server{DB: db, Modules: mods, RequestTimeout: 15 * time.Second, ShutdownTimeout: 10 * time.Second}
	if err := srv.Run(ctx, ln); err != nil {
		log.Fatal(err)
	}
}

func env(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
