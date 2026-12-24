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

func TestRunRejectsIncompleteTLSConfiguration(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GRPC_TLS_CERT", "cert.pem")
	t.Setenv("GRPC_TLS_KEY", "")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "GRPC_TLS_CERT and GRPC_TLS_KEY") {
		t.Fatalf("expected incomplete TLS configuration error, got %v", err)
	}
}

func TestRunRejectsUnreadableTLSCertificate(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GRPC_TLS_CERT", "missing-cert.pem")
	t.Setenv("GRPC_TLS_KEY", "missing-key.pem")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "configure gRPC TLS") {
		t.Fatalf("expected TLS certificate error, got %v", err)
	}
}

func TestRunCreatesAutomaticTLSIdentity(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("GRPC_TLS_CERT", "")
	t.Setenv("GRPC_TLS_KEY", "")
	t.Setenv("GRPC_TLS_AUTO_DIR", filepath.Join(dir, "tls"))
	t.Setenv("GRPC_TLS_SERVER_NAME", "control.example")
	t.Setenv("API_TOKEN", "test-api-token")
	t.Setenv("JOIN_TOKEN", "test-join-token")
	t.Setenv("APP_SECRETS_KEY", "")
	t.Setenv("NODE_TOKENS", "")
	t.Setenv("ROUTE_PROXY", "")
	t.Setenv("HTTP_ADDR", "invalid address")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "listen for REST") {
		t.Fatalf("expected listener error after creating TLS identity, got %v", err)
	}

	if _, err := os.Stat(filepath.Join(dir, "tls", "ca.crt")); err != nil {
		t.Fatalf("public CA not created: %v", err)
	}
}

func TestRunRequiresTLSForManagedMesh(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("MESH_ENABLED", "true")
	t.Setenv("GRPC_TLS_CERT", "")
	t.Setenv("GRPC_TLS_KEY", "")
	t.Setenv("GRPC_TLS_AUTO_DIR", "")
	t.Setenv("GRPC_TLS_SERVER_NAME", "")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "MESH_ENABLED requires gRPC TLS") {
		t.Fatalf("expected TLS requirement error, got %v", err)
	}
}
