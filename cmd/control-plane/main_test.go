package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRunUsesSQLitePathFromDotenv(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	if err := os.WriteFile(".env", []byte("SQLITE_PATH=custom.db\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SQLITE_PATH", "")
	if err := os.Unsetenv("SQLITE_PATH"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("API_TOKEN", "test-api-token")
	t.Setenv("JOIN_TOKEN", "test-join-token")
	t.Setenv("APP_SECRETS_KEY", "")
	t.Setenv("NODE_TOKENS", "")
	t.Setenv("ROUTE_PROXY", "")
	t.Setenv("HTTP_ADDR", "invalid address")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "listen for REST") {
		t.Fatalf("expected listener error after opening SQLite, got %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "custom.db")); err != nil {
		t.Fatalf("SQLite database from .env not created: %v", err)
	}
}
