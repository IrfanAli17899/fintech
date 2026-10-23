package config_test

import (
	"strings"
	"testing"
	"time"

	"github.com/irfanali17899/fintech/platform/config"
)

func env(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

func TestDefaultsWhenUnset(t *testing.T) {
	r := config.NewReader(env(nil))
	if r.String("A", "x") != "x" || r.Int("B", 5, 1, 10) != 5 || r.Duration("C", time.Second) != time.Second || r.OneOf("D", "dev", "dev", "prod") != "dev" {
		t.Fatal("defaults not applied")
	}
	if r.Err() != nil {
		t.Fatalf("unset values are not problems: %v", r.Err())
	}
}

func TestEveryProblemIsReported(t *testing.T) {
	r := config.NewReader(env(map[string]string{"N": "abc", "M": "99", "D": "-1s", "E": "staging"}))
	r.Int("N", 1, 1, 10)
	r.Int("M", 1, 1, 10)
	r.Duration("D", time.Second)
	r.OneOf("E", "dev", "dev", "prod")
	r.Problem("X is required in prod")
	err := r.Err()
	if err == nil {
		t.Fatal("no error")
	}
	for _, want := range []string{"N must be", "M must be", "D must be", "E must be one of dev, prod", "X is required in prod"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("missing %q in %v", want, err)
		}
	}
}
