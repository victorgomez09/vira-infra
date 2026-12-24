package main

import (
	"context"
	"strings"
	"testing"
)

func TestDashboardRejectsNonLoopbackListener(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("API_TOKEN", "test-api-token")
	t.Setenv("JOIN_TOKEN", "test-join-token")
	t.Setenv("APP_SECRETS_KEY", "")
	t.Setenv("NODE_TOKENS", "")
	t.Setenv("ROUTE_PROXY", "")
	t.Setenv("HTTP_ADDR", "127.0.0.1:0")
	t.Setenv("DASHBOARD_ADDR", "0.0.0.0:0")
	t.Setenv("GRPC_TLS_CERT", "")
	t.Setenv("GRPC_TLS_KEY", "")
	t.Setenv("GRPC_TLS_AUTO_DIR", "")
	t.Setenv("GRPC_TLS_SERVER_NAME", "")
	t.Setenv("MESH_ENABLED", "false")
	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "must listen on a loopback") {
		t.Fatalf("expected non-loopback listener error, got %v", err)
	}
}
