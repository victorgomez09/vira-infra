package controlplane

import (
	"encoding/base64"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestMeshRegistrationPersistsAddressesAndAuthenticates(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "cluster.db")
	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token1, token2 := strings.Repeat("a", 32), strings.Repeat("b", 32)
	secrets, err := NewSecretService("", `{"node-1":"`+token1+`","node-2":"`+token2+`"}`, "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api", "join", secrets)
	if err := server.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	key := func(b byte) string { return base64.StdEncoding.EncodeToString([]byte(strings.Repeat(string(b), 32))) }
	register := func(node, token, publicKey string) (*pb.MeshState, error) {
		return server.RefreshMesh(ctx, &pb.MeshRegistration{
			NodeId: node, Token: token, PublicKey: publicKey, EndpointIp: "192.0.2.1", ListenPort: 51820,
		})
	}
	if _, err := register("node-1", "join", key('a')); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("shared token accepted: %v", err)
	}
	first, err := register("node-1", token1, key('a'))
	if err != nil || first.GetNodeIp() != "10.245.0.1" || first.GetContainerSubnet() != "10.246.0.0/24" {
		t.Fatalf("first allocation: %v, %v", first, err)
	}
	if _, err := register("node-2", token2, key('a')); status.Code(err) != codes.AlreadyExists {
		t.Fatalf("duplicate public key accepted: %v", err)
	}
	second, err := register("node-2", token2, key('b'))
	if err != nil || second.GetNodeIp() != "10.245.0.2" || second.GetContainerSubnet() != "10.246.1.0/24" ||
		len(second.GetPeers()) != 1 || second.GetPeers()[0].GetNodeIp() != first.GetNodeIp() {
		t.Fatalf("second allocation: %v, %v", second, err)
	}
	restarted := NewServer(store, "api", "join", secrets)
	if err := restarted.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	again, err := restarted.RefreshMesh(ctx, &pb.MeshRegistration{
		NodeId: "node-1", Token: token1, PublicKey: key('a'), EndpointIp: "192.0.2.2", ListenPort: 51820,
	})
	if err != nil || again.GetNodeIp() != first.GetNodeIp() || again.GetContainerSubnet() != first.GetContainerSubnet() || len(again.Peers) != 1 {
		t.Fatalf("unstable allocation after restart: %v, %v", again, err)
	}
	if err := restarted.EnableMesh(ctx, store, "10.247.0.0/16", "10.246.0.0/16"); err == nil {
		t.Fatal("changed pools should be rejected")
	}
	revokedSecrets, err := NewSecretService("", `{"node-1":"`+token1+`"}`, "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	revoked := NewServer(store, "api", "join", revokedSecrets)
	if err := revoked.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	state, err := revoked.RefreshMesh(ctx, &pb.MeshRegistration{
		NodeId: "node-1", Token: token1, PublicKey: key('a'), EndpointIp: "192.0.2.1", ListenPort: 51820,
	})
	if err != nil || len(state.GetPeers()) != 0 {
		t.Fatalf("revoked node still advertised: %v, %v", state, err)
	}
}

func TestMeshPoolsMustBeDistinctPrivateNetworks(t *testing.T) {
	for _, value := range []string{"10.0.0.1/16", "192.168.0.0/24", "8.8.0.0/16", "::/16"} {
		if _, err := meshPool(value); err == nil {
			t.Fatalf("accepted invalid pool %s", value)
		}
	}
}

func TestMeshAllocationExhaustion(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := NewServer(store, "api", "join", SecretService{})
	if err := server.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 256; i++ {
		state, err := server.mesh.register(ctx, fmt.Sprintf("node-%d", i), fmt.Sprintf("key-%d", i), "192.0.2.1:51820")
		if err != nil {
			t.Fatalf("allocation %d: %v", i, err)
		}
		if i == 255 && (state.NodeIp != "10.245.1.0" || state.ContainerSubnet != "10.246.255.0/24") {
			t.Fatalf("unexpected final allocation: %v", state)
		}
	}
	if _, err := server.mesh.register(ctx, "overflow", "extra-key", "192.0.2.1:51820"); !errors.Is(err, errMeshFull) {
		t.Fatalf("expected exhausted pool, got %v", err)
	}
}
