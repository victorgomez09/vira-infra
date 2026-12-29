package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadDotenvAndEnvironmentPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	content := "SQLITE_PATH=from-file.db\nAPI_TOKEN=file-token\nNODE_TOKENS='{\"node-1\":\"fixture\"}'\nHTTP_ADDR=127.0.0.1:9999\nBUILD_REGISTRY=registry.example.com\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"API_TOKEN": "env-token", "HTTP_ADDR": ""}
	cfg, err := load(path, func(key string) (string, bool) { value, ok := env[key]; return value, ok })
	if err != nil {
		t.Fatal(err)
	}
	if cfg.SQLitePath != "from-file.db" || cfg.APIToken != "env-token" ||
		cfg.NodeTokens != `{"node-1":"fixture"}` || cfg.HTTPAddr != "127.0.0.1:8080" || cfg.BuildRegistry != "registry.example.com" {
		t.Fatalf("unexpected configuration: %+v", cfg)
	}
}

func TestLoadMissingAndMalformedFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	noEnv := func(string) (string, bool) { return "", false }
	cfg, err := load(path, noEnv)
	if err != nil || cfg.SQLitePath != "control-plane.db" || cfg.GRPCAddr != "127.0.0.1:50051" {
		t.Fatalf("missing optional file: config=%+v err=%v", cfg, err)
	}

	if err := os.WriteFile(path, []byte("API_TOKEN='private-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := load(path, noEnv); err == nil || !strings.Contains(err.Error(), "invalid dotenv syntax") ||
		strings.Contains(err.Error(), "private-fixture") {
		t.Fatalf("expected invalid file error, got %v", err)
	}
}

func TestLoadPreferredUsesLegacyOnlyWhenServiceFileMissing(t *testing.T) {
	dir := t.TempDir()
	preferred := filepath.Join(dir, "control-plane.env")
	legacy := filepath.Join(dir, ".env")
	if err := os.WriteFile(legacy, []byte("SQLITE_PATH=legacy.db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SQLITE_PATH", "")
	if err := os.Unsetenv("SQLITE_PATH"); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadPreferred(preferred, legacy)
	if err != nil || cfg.SQLitePath != "legacy.db" {
		t.Fatalf("legacy config not used: %+v %v", cfg, err)
	}
	if err := os.WriteFile(preferred, []byte("SQLITE_PATH=service.db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err = LoadPreferred(preferred, legacy)
	if err != nil || cfg.SQLitePath != "service.db" {
		t.Fatalf("service config not preferred: %+v %v", cfg, err)
	}
	if err := os.WriteFile(preferred, []byte("TOKEN='invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadPreferred(preferred, legacy); err == nil {
		t.Fatal("malformed service config silently fell back to legacy file")
	}
}
