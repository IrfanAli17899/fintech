package config_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/irfanali17899/fintech/platform/config"
)

func writeEnv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDotEnvFillsGapsAndNeverOverrides(t *testing.T) {
	t.Setenv("DOTENV_SHELL", "from-shell")
	path := writeEnv(t, `
# a comment
DOTENV_PLAIN=plain
DOTENV_QUOTED="postgres://u:p@h/db?sslmode=disable"
export DOTENV_EXPORTED='single'
DOTENV_SHELL=from-file
`)
	t.Cleanup(func() {
		for _, k := range []string{"DOTENV_PLAIN", "DOTENV_QUOTED", "DOTENV_EXPORTED"} {
			os.Unsetenv(k)
		}
	})
	skipped, err := config.LoadDotEnv(path)
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{
		"DOTENV_PLAIN":    "plain",
		"DOTENV_QUOTED":   "postgres://u:p@h/db?sslmode=disable",
		"DOTENV_EXPORTED": "single",
		"DOTENV_SHELL":    "from-shell", // the real environment wins
	} {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
	if strings.Join(skipped, ",") != "DOTENV_SHELL" {
		t.Fatalf("skipped = %v, want the key the shell already set", skipped)
	}
}

func TestDotEnvMissingFileIsFine(t *testing.T) {
	if _, err := config.LoadDotEnv(filepath.Join(t.TempDir(), "absent")); err != nil {
		t.Fatal(err)
	}
}

func TestDotEnvBadLineNamesTheLine(t *testing.T) {
	_, err := config.LoadDotEnv(writeEnv(t, "OK=1\nnot a setting\n"))
	if err == nil || !strings.Contains(err.Error(), ":2:") {
		t.Fatalf("want an error naming line 2, got %v", err)
	}
}
