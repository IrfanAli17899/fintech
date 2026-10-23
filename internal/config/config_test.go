package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/irfanali17899/fintech/internal/config"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDevDefaults(t *testing.T) {
	c, err := config.Load(env(nil))
	if err != nil {
		t.Fatal(err)
	}
	if c.Env != config.Dev || c.Addr != ":4000" || c.DBMaxOpen != 25 || c.RequestTimeout != 15*time.Second || !strings.Contains(c.DatabaseURL, "localhost") {
		t.Fatalf("%+v", c)
	}
}

func TestProdRequiresADatabaseAndReportsEverything(t *testing.T) {
	_, err := config.Load(env(map[string]string{"APP_ENV": "prod", "DB_MAX_OPEN": "0", "REQUEST_TIMEOUT": "soon"}))
	if err == nil {
		t.Fatal("prod without DATABASE_URL must fail")
	}
	for _, want := range []string{"DATABASE_URL is required in prod", "DB_MAX_OPEN", "REQUEST_TIMEOUT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}

func TestEnvFileMustExistWhenNamed(t *testing.T) {
	t.Setenv("ENV_FILE", filepath.Join(t.TempDir(), "missing.env"))
	if _, _, err := config.FromEnv(); err == nil || !strings.Contains(err.Error(), "ENV_FILE") {
		t.Fatalf("a named env file that is missing must fail start-up, got %v", err)
	}
}

func TestEnvFileIsRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "app.env")
	if err := os.WriteFile(path, []byte("ADDR=:4300\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ENV_FILE", path)
	prev, had := os.LookupEnv("ADDR")
	os.Unsetenv("ADDR")
	t.Cleanup(func() {
		if had {
			os.Setenv("ADDR", prev)
		} else {
			os.Unsetenv("ADDR")
		}
	})
	c, _, err := config.FromEnv()
	if err != nil {
		t.Fatal(err)
	}
	if c.Addr != ":4300" {
		t.Fatalf("Addr = %q, want the value from ENV_FILE", c.Addr)
	}
}
