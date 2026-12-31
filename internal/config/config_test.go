package config_test

import (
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

func TestProdRequiresTLSToTheDatabaseAndAPrivateAdminPort(t *testing.T) {
	_, err := config.Load(env(map[string]string{
		"APP_ENV": "prod", "DATABASE_URL": "postgres://db/fintech?sslmode=disable", "ADMIN_ADDR": ":4000",
	}))
	for _, want := range []string{"sslmode=require", "ADMIN_ADDR must differ"} {
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
	if _, err := config.Load(env(map[string]string{"APP_ENV": "prod", "DATABASE_URL": "postgres://db/fintech?sslmode=verify-full"})); err != nil {
		t.Fatalf("verify-full is fine: %v", err)
	}
}
