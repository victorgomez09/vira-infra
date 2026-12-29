package controlplane

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

func TestRESTAndAgentSyncThroughSQLite(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "cluster.db")
	api, rpc, stop := startControlPlane(t, ctx, path, SecretService{})
	defer stop()

	const placementPath = "/api/v1/nodes/node-1/placements"
	const assignment = `{"placements":[{"placement_id":"replica-1","app_id":"app-1","spec":{
		"app_slug":"example","image":"nginx:1.28","config_version":1,"internal_port":80
	}}]}`
	request(t, api, http.MethodGet, "/api/v1/nodes", "", "", http.StatusUnauthorized)
	request(t, api, http.MethodPut, placementPath, "api-token", assignment, http.StatusNotFound)
	stream := connectAgent(t, ctx, rpc, "wrong-token")
	if _, err := stream.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("invalid token: got %v", err)
	}

	stream = connectAgent(t, ctx, rpc, "join-token")
	initial := receiveDesired(t, stream)
	if initial.Revision != 0 || len(initial.Placements) != 0 {
		t.Fatalf("unexpected initial snapshot: %v", initial)
	}
	request(t, api, http.MethodPut, placementPath, "api-token", `{"placements":null}`, http.StatusBadRequest)
	request(t, api, http.MethodPut, placementPath, "api-token", assignment, http.StatusOK)
	sendHeartbeat(t, stream, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, UptimeSeconds: 100}})
	desired := receiveDesired(t, stream)
	if desired.Revision != 1 || len(desired.Placements) != 1 ||
		desired.Placements[0].GetSpec().GetImage() != "nginx:1.28" || desired.Placements[0].NodeId != "node-1" {
		t.Fatalf("agent did not receive assignment: %v", desired)
	}

	sendHeartbeat(t, stream, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, UptimeSeconds: 100}, Placements: []*pb.Placement{
		{PlacementId: "replica-1", Spec: &pb.PlacementSpec{Image: "not-authoritative"},
			Status: &pb.PlacementStatus{State: "running", HealthStatus: "healthy", HostPort: 31234, CpuSampleValid: true}},
		{PlacementId: "not-assigned", Status: &pb.PlacementStatus{State: "running"}},
	}})
	if err := stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); !errors.Is(err, io.EOF) {
		t.Fatalf("closing sync stream: %v", err)
	}
	stop()

	api, rpc, stop = startControlPlane(t, ctx, path, SecretService{})
	defer stop()
	nodes := request(t, api, http.MethodGet, "/api/v1/nodes", "api-token", "", http.StatusOK)
	for _, field := range []string{`"node_id":"node-1"`, `"status":"online"`, `"cpu_cores":4`} {
		if !strings.Contains(nodes, field) {
			t.Fatalf("persisted node missing %s: %s", field, nodes)
		}
	}
	storedJSON := request(t, api, http.MethodGet, placementPath, "api-token", "", http.StatusOK)
	stored := &pb.DesiredStateUpdate{}
	if err := protojson.Unmarshal([]byte(storedJSON), stored); err != nil {
		t.Fatal(err)
	}
	if stored.Revision != 1 || len(stored.Placements) != 1 ||
		stored.Placements[0].GetStatus().GetHostPort() != 31234 ||
		!stored.Placements[0].GetStatus().GetCpuSampleValid() ||
		stored.Placements[0].GetSpec().GetImage() != "nginx:1.28" {
		t.Fatalf("unexpected state in SQLite: %v", stored)
	}

	stream = connectAgent(t, ctx, rpc, "join-token")
	restored := receiveDesired(t, stream)
	if restored.Revision != 1 || len(restored.Placements) != 1 || restored.Placements[0].Status != nil {
		t.Fatalf("unexpected desired state after reconnect: %v", restored)
	}
	request(t, api, http.MethodPut, placementPath, "api-token", `{"placements":[]}`, http.StatusOK)
	sendHeartbeat(t, stream, &pb.Heartbeat{})
	removed := receiveDesired(t, stream)
	if removed.Revision != 2 || len(removed.Placements) != 0 {
		t.Fatalf("agent did not receive removal: %v", removed)
	}
}

func TestFencingAgentReceivesHeartbeatAcknowledgements(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, rpc, stop := startControlPlane(t, ctx, filepath.Join(t.TempDir(), "cluster.db"), SecretService{})
	defer stop()
	stream, err := rpc.StreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: &pb.Handshake{
		NodeId: "node-1", Hostname: "worker", WgIp: "10.10.0.2", Arch: "amd64", JoinToken: "join-token", SelfFencing: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	receiveDesired(t, stream)
	sendHeartbeat(t, stream, &pb.Heartbeat{})
	msg, err := stream.Recv()
	if err != nil || msg.GetHeartbeatAck() == nil {
		t.Fatalf("expected heartbeat acknowledgement, got %v, %v", msg, err)
	}
}

func TestPlacementChangesArePushedWithoutHeartbeat(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	api, rpc, stop := startControlPlane(t, ctx, filepath.Join(t.TempDir(), "cluster.db"), SecretService{})
	defer stop()
	stream := connectAgent(t, ctx, rpc, "join-token")
	receiveDesired(t, stream)
	request(t, api, http.MethodPut, "/api/v1/nodes/node-1/placements", "api-token",
		`{"placements":[{"placement_id":"replica","app_id":"app","spec":{"app_slug":"example","image":"nginx:1","config_version":1,"internal_port":80}}]}`, http.StatusOK)
	update := receiveDesired(t, stream)
	if len(update.Placements) != 1 || update.Placements[0].PlacementId != "replica" {
		t.Fatalf("unexpected pushed placement: %v", update)
	}
}

func TestRequireIndividualNodeTokens(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	token := strings.Repeat("a", 32)
	secrets, err := NewSecretService("", `{"node-1":"`+token+`"}`, "api-token", "join-token")
	if err != nil {
		t.Fatal(err)
	}
	_, rpc, stop := startControlPlane(t, ctx, filepath.Join(t.TempDir(), "cluster.db"), secrets, true)
	defer stop()

	stream := connectNode(t, ctx, rpc, "other-node", "join-token")
	if _, err := stream.Recv(); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("shared token should be rejected: %v", err)
	}
	stream = connectAgent(t, ctx, rpc, token)
	receiveDesired(t, stream)
}

func TestObservedTransitionsDoNotChangeDesiredRevision(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	api, rpc, stop := startControlPlane(t, ctx, filepath.Join(t.TempDir(), "cluster.db"), SecretService{})
	defer stop()
	stream := connectAgent(t, ctx, rpc, "join-token")
	receiveDesired(t, stream)

	const placementPath = "/api/v1/nodes/node-1/placements"
	assign := func(version string) {
		request(t, api, http.MethodPut, placementPath, "api-token",
			`{"placements":[{"placement_id":"replica-1","app_id":"app-1","spec":{
				"app_slug":"example","image":"nginx:1.28","config_version":`+version+`,"internal_port":80
			}}]}`, http.StatusOK)
		sendHeartbeat(t, stream, &pb.Heartbeat{})
	}
	assertDesired := func(revision uint64, version uint32) {
		t.Helper()
		desired := receiveDesired(t, stream)
		if desired.Revision != revision || len(desired.Placements) != 1 ||
			desired.Placements[0].GetSpec().GetConfigVersion() != version || desired.Placements[0].Status != nil {
			t.Fatalf("unexpected desired state: %v", desired)
		}
	}
	report := func(observed *pb.PlacementStatus, revision uint64, desiredVersion uint32) {
		t.Helper()
		sendHeartbeat(t, stream, &pb.Heartbeat{Placements: []*pb.Placement{{PlacementId: "replica-1", Status: observed}}})
		ticker := time.NewTicker(5 * time.Millisecond)
		defer ticker.Stop()
		for {
			raw := request(t, api, http.MethodGet, placementPath, "api-token", "", http.StatusOK)
			update := &pb.DesiredStateUpdate{}
			if err := protojson.Unmarshal([]byte(raw), update); err != nil {
				t.Fatal(err)
			}
			if update.Revision != revision || len(update.Placements) != 1 ||
				update.Placements[0].GetSpec().GetConfigVersion() != desiredVersion {
				t.Fatalf("heartbeat changed desired state: %v", update)
			}
			if proto.Equal(update.Placements[0].Status, observed) {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("waiting for %v, last API response: %s", observed, raw)
			case <-ticker.C:
			}
		}
	}

	assign("1")
	assertDesired(1, 1)
	report(&pb.PlacementStatus{State: "pending"}, 1, 1)
	report(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 1, ContainerId: "first"}, 1, 1)
	report(&pb.PlacementStatus{State: "restarting", ObservedConfigVersion: 1, ContainerId: "first"}, 1, 1)
	report(&pb.PlacementStatus{State: "running", HealthStatus: "starting", ObservedConfigVersion: 1, ContainerId: "replacement"}, 1, 1)

	assign("2")
	assertDesired(2, 2)
	report(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 1, ContainerId: "replacement"}, 2, 2)
	report(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 2, ContainerId: "updated"}, 2, 2)
}

func startControlPlane(t *testing.T, ctx context.Context, path string, secrets SecretService, requireNodeTokens ...bool) (http.Handler, pb.ClusterControlClient, func()) {
	t.Helper()
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api-token", "join-token", secrets)
	if len(requireNodeTokens) > 0 && requireNodeTokens[0] {
		server.RequireNodeTokens()
	}
	grpcServer := grpc.NewServer(grpc.WaitForHandlers(true))
	pb.RegisterClusterControlServer(grpcServer, server)
	listener := bufconn.Listen(1 << 20)
	serving := make(chan error, 1)
	go func() { serving <- grpcServer.Serve(listener) }()
	conn, err := grpc.NewClient("passthrough:///test",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	stop := func() {
		grpcServer.Stop()
		if err := <-serving; err != nil && !errors.Is(err, grpc.ErrServerStopped) {
			t.Error(err)
		}
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	}
	if err != nil {
		stop()
		t.Fatal(err)
	}
	return server.Router(), pb.NewClusterControlClient(conn), sync.OnceFunc(func() {
		if err := conn.Close(); err != nil {
			t.Error(err)
		}
		stop()
	})
}

func connectAgent(t *testing.T, ctx context.Context, rpc pb.ClusterControlClient, token string) pb.ClusterControl_StreamSyncClient {
	t.Helper()
	return connectNode(t, ctx, rpc, "node-1", token)
}

func connectNode(t *testing.T, ctx context.Context, rpc pb.ClusterControlClient, nodeID, token string) pb.ClusterControl_StreamSyncClient {
	t.Helper()
	stream, err := rpc.StreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: &pb.Handshake{
		NodeId: nodeID, Hostname: "worker", WgIp: "10.10.0.2", Arch: "amd64", JoinToken: token,
	}}}); err != nil && !errors.Is(err, io.EOF) {
		t.Fatal(err)
	}
	return stream
}

func sendHeartbeat(t *testing.T, stream pb.ClusterControl_StreamSyncClient, heartbeat *pb.Heartbeat) {
	t.Helper()
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Heartbeat{Heartbeat: heartbeat}}); err != nil {
		t.Fatal(err)
	}
}

func receiveDesired(t *testing.T, stream pb.ClusterControl_StreamSyncClient) *pb.DesiredStateUpdate {
	t.Helper()
	msg, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	if msg.GetDesiredState() == nil {
		t.Fatalf("expected desired state, got %v", msg)
	}
	return msg.GetDesiredState()
}

func request(t *testing.T, api http.Handler, method, path, token, body string, expected int) string {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rec := httptest.NewRecorder()
	api.ServeHTTP(rec, req)
	if rec.Code != expected {
		t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, expected, rec.Body.String())
	}
	return rec.Body.String()
}
