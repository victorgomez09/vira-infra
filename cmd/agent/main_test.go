package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/test/bufconn"
)

func TestControlCredentialsVerifyServerIdentity(t *testing.T) {
	fixture := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	cert := fixture.TLS.Certificates[0]
	fixture.Close()
	caFile := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]}), 0600); err != nil {
		t.Fatal(err)
	}
	transport, err := controlCredentials(caFile)
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	})))
	healthpb.RegisterHealthServer(server, health.NewServer())
	go server.Serve(listener)
	t.Cleanup(server.Stop)

	for _, tc := range []struct {
		name      string
		authority string
		transport credentials.TransportCredentials
		wantError bool
	}{
		{name: "trusted identity", authority: "127.0.0.1", transport: transport},
		{name: "wrong identity", authority: "wrong.example", transport: transport, wantError: true},
		{name: "untrusted certificate", authority: "127.0.0.1", transport: credentials.NewTLS(&tls.Config{
			RootCAs: x509.NewCertPool(), MinVersion: tls.VersionTLS12,
		}), wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, err := grpc.NewClient("passthrough:///"+tc.authority,
				grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
					return listener.DialContext(ctx)
				}),
				grpc.WithAuthority(tc.authority),
				grpc.WithTransportCredentials(tc.transport))
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
			if (err != nil) != tc.wantError {
				t.Fatalf("health check error = %v, wantError = %v", err, tc.wantError)
			}
		})
	}
	if _, err := controlCredentials(filepath.Join(t.TempDir(), "missing.pem")); err == nil {
		t.Fatal("expected an error for a missing CA")
	}
}

func TestLoadNodeIDPersistsIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	first, err := loadNodeID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" {
		t.Fatal("expected a node ID")
	}
	data, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != first {
		t.Fatalf("stored node ID %q differs from %q", data, first)
	}
	info, err := os.Stat(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("node ID permissions are too permissive: %o", info.Mode().Perm())
	}
	second, err := loadNodeID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("node ID changed from %q to %q", first, second)
	}
}

func TestLoadNodeIDReportsFilesystemErrors(t *testing.T) {
	t.Run("data directory cannot be created", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(parent, nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := loadNodeID(filepath.Join(parent, "data"))
		if err == nil || !strings.Contains(err.Error(), "create data directory") {
			t.Fatalf("expected directory creation error, got %v", err)
		}
	})
	t.Run("node identity cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "node_id"), 0700); err != nil {
			t.Fatal(err)
		}
		_, err := loadNodeID(dir)
		if err == nil || !strings.Contains(err.Error(), "read node identity") {
			t.Fatalf("expected node identity read error, got %v", err)
		}
	})
}
