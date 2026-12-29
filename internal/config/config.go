// Package config lists this deployment's settings: every environment variable
// the server reads, its default, and the checks between them. Loading them
// (the env file, the environment) is platform/config.FromEnv.
package config

import (
	"strings"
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
	AdminAddr   string // ADMIN_ADDR: where admin routes listen; keep it private
	DatabaseURL string // DATABASE_URL: required in prod; dev has a local default
	// DBMaxOpen is the pool size per replica. A rail-backed post holds two
	// connections, so replicas × DB_MAX_OPEN must stay under Postgres's
	// max_connections with headroom (docs/ARCHITECTURE.md).
	DBMaxOpen       int
	RequestTimeout  time.Duration // REQUEST_TIMEOUT: deadline on every request
	ShutdownTimeout time.Duration // SHUTDOWN_TIMEOUT: grace for in-flight requests
	LogLevel        string        // LOG_LEVEL: debug, info, warn or error
	// OTLPEndpoint is the OpenTelemetry collector (OTLP over HTTP), e.g.
	// http://localhost:4318. Empty turns traces, metrics and log export off.
	OTLPEndpoint string
	// TraceSampleRatio is the share of new traces kept, 0 to 1.
	TraceSampleRatio float64
	// MaxBackdate (LEDGER_MAX_BACKDATE) is how far before now a transaction's
	// effective date may be.
	MaxBackdate time.Duration
	// KeyTTL (IDEMPOTENCY_KEY_TTL) is how long a caller's idempotency key is kept.
	KeyTTL time.Duration
}

const devDatabaseURL = "postgres://fintech:fintech@localhost:5432/fintech?sslmode=disable"

// Load reads the settings through getenv and reports every problem at once.
func Load(getenv func(string) string) (Config, error) {
	r := config.NewReader(getenv)
	c := Config{
		Env:             r.OneOf("APP_ENV", Dev, Dev, Prod),
		Addr:            r.String("ADDR", ":4000"),
		AdminAddr:       r.String("ADMIN_ADDR", "127.0.0.1:4001"),
		DatabaseURL:     r.String("DATABASE_URL", ""),
		DBMaxOpen:       r.Int("DB_MAX_OPEN", 25, 1, 1000),
		RequestTimeout:  r.Duration("REQUEST_TIMEOUT", 15*time.Second),
		ShutdownTimeout: r.Duration("SHUTDOWN_TIMEOUT", 10*time.Second),
		LogLevel:        r.OneOf("LOG_LEVEL", "info", "debug", "info", "warn", "error"),
		OTLPEndpoint:    r.String("OTEL_EXPORTER_OTLP_ENDPOINT", ""),
		MaxBackdate:     r.Duration("LEDGER_MAX_BACKDATE", 30*24*time.Hour),
		KeyTTL:          r.Duration("IDEMPOTENCY_KEY_TTL", 30*24*time.Hour),
	}
	// percent, so the setting stays an integer: 100 keeps every trace
	c.TraceSampleRatio = float64(r.Int("TRACE_SAMPLE_PERCENT", 100, 0, 100)) / 100
	if c.OTLPEndpoint != "" && !strings.HasPrefix(c.OTLPEndpoint, "http://") && !strings.HasPrefix(c.OTLPEndpoint, "https://") {
		r.Problem("OTEL_EXPORTER_OTLP_ENDPOINT must be an http(s) URL, got %q", c.OTLPEndpoint)
	}
	if c.DatabaseURL == "" {
		if c.Env == Prod {
			r.Problem("DATABASE_URL is required in prod")
		}
		c.DatabaseURL = devDatabaseURL
	}
	if c.Env == Prod && !strings.Contains(c.DatabaseURL, "sslmode=require") && !strings.Contains(c.DatabaseURL, "sslmode=verify-") {
		r.Problem("DATABASE_URL must set sslmode=require or sslmode=verify-full in prod")
	}
	if c.AdminAddr == c.Addr {
		r.Problem("ADMIN_ADDR must differ from ADDR: admin routes stay off the public listener")
	}
	if err := r.Err(); err != nil {
		return Config{}, err
	}
	return c, nil
}
