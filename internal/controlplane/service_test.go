package controlplane

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestNodeLivenessExpiresAndRecoversOnHeartbeat(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	now := time.Date(2026, 12, 16, 11, 0, 0, 0, time.UTC)
	service := stateService{
		nodes:      services.NewNodes(store.NodeStore, func() time.Time { return now }),
		placements: services.NewPlacements(store.PlacementStore, SecretService{}),
	}
	if _, err := service.connect(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", Arch: "amd64", WgIp: "10.10.0.2"}, false); err != nil {
		t.Fatal(err)
	}
	assertStatus := func(want string) {
		t.Helper()
		nodes, err := service.nodes.List(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(nodes) != 1 || nodes[0].Status != want {
			t.Fatalf("want one %s node, got %+v", want, nodes)
		}
	}

	now = now.Add(15 * time.Second)
	assertStatus("online")
	now = now.Add(time.Millisecond)
	assertStatus("offline")
	update, err := service.syncHeartbeat(ctx, "node-1", &pb.Heartbeat{}, 0, false)
	if err != nil || update != nil {
		t.Fatalf("heartbeat with unchanged desired revision: update=%v err=%v", update, err)
	}
	assertStatus("online")
}
