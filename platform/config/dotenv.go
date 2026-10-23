package config

import (
	"bufio"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
)

// LoadDotEnv sets the variables in a .env file that the process environment
// does not already have, and returns the keys it skipped because they were
// already set, so the caller can say so. A real environment variable always
// wins: deploys set config in the environment and have no .env, and a one-off
// `ADDR=:5000 make run` still works. A missing file is not an error.
//
// Lines are KEY=value; blank lines and lines starting with # are ignored, and
// one pair of matching quotes around a value is removed.
func LoadDotEnv(path string) (skipped []string, err error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()

	sc := bufio.NewScanner(f)
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		key = strings.TrimSpace(strings.TrimPrefix(key, "export "))
		if !ok || key == "" || strings.ContainsAny(key, " \t") {
			return skipped, fmt.Errorf("%s:%d: want KEY=value, got %q", path, n, line)
		}
		value = unquote(strings.TrimSpace(value))
		if _, set := os.LookupEnv(key); set {
			skipped = append(skipped, key)
			continue
		}
		if err := os.Setenv(key, value); err != nil {
			return skipped, err
		}
	}
	return skipped, sc.Err()
}

func unquote(v string) string {
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		return v[1 : len(v)-1]
	}
	return v
}
