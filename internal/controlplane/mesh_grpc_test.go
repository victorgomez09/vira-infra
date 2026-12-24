package controlplane

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"net"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/tlsidentity"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

func TestMeshTLSRegistrationAndHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token := strings.Repeat("x", 32)
	secrets, err := NewSecretService("", `{"node-1":"`+token+`"}`, "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api", "join", secrets)
	if err := server.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	cert, err := tlsidentity.LoadOrCreate(dir, "control.example")
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
	})))
	pb.RegisterClusterControlServer(grpcServer, server)
	go grpcServer.Serve(listener)
	t.Cleanup(grpcServer.Stop)
	clientTLS, err := credentials.NewClientTLSFromFile(filepath.Join(dir, tlsidentity.CAFile), "control.example")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient("passthrough:///control.example",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}), grpc.WithTransportCredentials(clientTLS))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	rpc := pb.NewClusterControlClient(conn)
	state, err := rpc.RefreshMesh(ctx, &pb.MeshRegistration{
		NodeId: "node-1", Token: token, PublicKey: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32))),
		EndpointIp: "192.0.2.1", ListenPort: 51820,
	})
	if err != nil || state.GetNodeIp() != "10.245.0.1" {
		t.Fatalf("mesh registration: %v, %v", state, err)
	}
	wrong := connectAgent(t, ctx, rpc, token)
	if _, err := wrong.Recv(); status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("unassigned handshake IP accepted: %v", err)
	}
	stream, err := rpc.StreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: &pb.Handshake{
		NodeId: "node-1", JoinToken: token, Hostname: "worker", Arch: "amd64", WgIp: state.NodeIp,
	}}}); err != nil {
		t.Fatal(err)
	}
	receiveDesired(t, stream)
}
