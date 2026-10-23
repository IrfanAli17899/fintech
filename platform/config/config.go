// Package config reads process settings from an environment once, at start-up,
// and collects every problem instead of stopping at the first, so a
// misconfigured deploy reports all of its mistakes in one failed start.
//
// It is the machinery only; each deployment lists its own settings.
package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Reader reads settings through getenv (os.Getenv in production, a map in
// tests) and records what is wrong with them.
type Reader struct {
	getenv   func(string) string
	problems []string
}

func NewReader(getenv func(string) string) *Reader { return &Reader{getenv: getenv} }

// Problem records a failed cross-check between settings.
func (r *Reader) Problem(format string, a ...any) {
	r.problems = append(r.problems, fmt.Sprintf(format, a...))
}

// Err is every problem found, joined, or nil.
func (r *Reader) Err() error {
	if len(r.problems) == 0 {
		return nil
	}
	return errors.New("config: " + strings.Join(r.problems, "; "))
}

// String is the value of key, or def when it is unset.
func (r *Reader) String(key, def string) string {
	if v := r.getenv(key); v != "" {
		return v
	}
	return def
}

// OneOf is String restricted to the allowed values.
func (r *Reader) OneOf(key, def string, allowed ...string) string {
	v := r.String(key, def)
	for _, a := range allowed {
		if v == a {
			return v
		}
	}
	r.Problem("%s must be one of %s, got %q", key, strings.Join(allowed, ", "), v)
	return def
}

// Int is the value of key as an integer within [min, max], or def when unset.
func (r *Reader) Int(key string, def, min, max int) int {
	raw := r.getenv(key)
	if raw == "" {
		return def
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < min || n > max {
		r.Problem("%s must be an integer from %d to %d, got %q", key, min, max, raw)
		return def
	}
	return n
}

// Duration is the value of key as a positive Go duration ("15s"), or def.
func (r *Reader) Duration(key string, def time.Duration) time.Duration {
	raw := r.getenv(key)
	if raw == "" {
		return def
	}
	d, err := time.ParseDuration(raw)
	if err != nil || d <= 0 {
		r.Problem("%s must be a positive duration such as 15s, got %q", key, raw)
		return def
	}
	return d
}
