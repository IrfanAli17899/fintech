// Package config lists this deployment's settings: every environment variable
// the server reads, its default, and the checks between them.
package config

import (
	"fmt"
	"os"
	"time"

	"github.com/irfanali17899/fintech/platform/config"
)

const (
	Dev  = "dev"
	Prod = "prod"
)

type Config struct {
	Env         string // APP_ENV: dev or prod
	Addr        string // ADDR: where the server listens
	DatabaseURL string // DATABASE_URL: required in prod; dev has a local default
	// DBMaxOpen is the pool size per replica. A rail-backed post holds two
	// connections, so replicas × DB_MAX_OPEN must stay under Postgres's
	// max_connections with headroom (docs/ARCHITECTURE.md).
	DBMaxOpen       int
	RequestTimeout  time.Duration // REQUEST_TIMEOUT: deadline on every request
	ShutdownTimeout time.Duration // SHUTDOWN_TIMEOUT: grace for in-flight requests
	LogLevel        string        // LOG_LEVEL: debug, info, warn or error
}

const devDatabaseURL = "postgres://fintech:fintech@localhost:5432/fintech?sslmode=disable"

// Load reads the settings through getenv and reports every problem at once.
func Load(getenv func(string) string) (Config, error) {
	r := config.NewReader(getenv)
	c := Config{
		Env:             r.OneOf("APP_ENV", Dev, Dev, Prod),
		Addr:            r.String("ADDR", ":4000"),
		DatabaseURL:     r.String("DATABASE_URL", ""),
		DBMaxOpen:       r.Int("DB_MAX_OPEN", 25, 1, 1000),
		RequestTimeout:  r.Duration("REQUEST_TIMEOUT", 15*time.Second),
		ShutdownTimeout: r.Duration("SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:        r.OneOf("LOG_LEVEL", "info", "debug", "info", "warn", "error"),
	}
	if c.DatabaseURL == "" {
		if c.Env == Prod {
			r.Problem("DATABASE_URL is required in prod")
		}
		c.DatabaseURL = devDatabaseURL
	}
	if err := r.Err(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// FromEnv loads the env file into the process environment (filling gaps only;
// a real environment variable wins), then reads the settings. It returns the
// keys the file could not set because the environment already had them.
//
// The file is ENV_FILE when set (a mounted secret such as
// /vault/secrets/app.env), which must then exist; otherwise .env in the
// working directory, if there is one.
func FromEnv() (Config, []string, error) {
	path := os.Getenv("ENV_FILE")
	if path != "" {
		if _, err := os.Stat(path); err != nil {
			return Config{}, nil, fmt.Errorf("config: ENV_FILE %q: %w", path, err)
		}
	} else {
		path = ".env"
	}
	skipped, err := config.LoadDotEnv(path)
	if err != nil {
		return Config{}, nil, err
	}
	c, err := Load(os.Getenv)
	return c, skipped, err
}
