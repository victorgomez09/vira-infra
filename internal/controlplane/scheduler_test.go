package controlplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestSchedulerPlacesScalesAndFailsOver(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	secrets := schedulerSecrets(t)
	scheduler := NewScheduler(store, secrets)
	for _, id := range []string{"node-1", "node-2"} {
		registerSchedulerNode(t, ctx, store, id, now)
	}
	app := createScheduledApp(t, ctx, store, secrets, nil)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 || placements[0].node == placements[1].node {
		t.Fatalf("expected two replicas on distinct nodes, got %+v", placements)
	}
	for _, p := range placements {
		reportScheduled(t, ctx, store, p, now, 40, true, false)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 3 {
		t.Fatalf("expected scale-up from 2 to 3, got %d", len(placements))
	}
	for _, p := range placements {
		reportScheduled(t, ctx, store, p, now.Add(time.Second), 0, true, false)
	}
	if err := scheduler.reconcile(ctx, now.Add(30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 3 {
		t.Fatalf("downscale ignored cooldown: %d", got)
	}
	future := now.Add(181 * time.Second)
	for _, p := range placements {
		reportScheduled(t, ctx, store, p, future, 0, true, false)
	}
	if err := scheduler.reconcile(ctx, future); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 {
		t.Fatalf("expected downscale to 2 after cooldown, got %d", len(placements))
	}

	failed := placements[0]
	other := "node-1"
	if failed.node == other {
		other = "node-2"
	}
	registerSchedulerNode(t, ctx, store, other, future.Add(61*time.Second))
	if err := scheduler.reconcile(ctx, future.Add(61*time.Second)); err != nil {
		t.Fatal(err)
	}
	moved := scheduledPlacements(t, ctx, store, app.ID)
	for _, p := range moved {
		if p.node == failed.node {
			t.Fatalf("replica remained assigned to failed node: %+v", p)
		}
	}
	if len(moved) != 2 {
		t.Fatalf("failover changed desired count: %+v", moved)
	}
}

func TestSchedulerRolloutIsSequentialAndKeepsRevisionSecrets(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	secrets := schedulerSecrets(t)
	scheduler := NewScheduler(store, secrets)
	registerSchedulerNode(t, ctx, store, "node-1", now)
	registerSchedulerNode(t, ctx, store, "node-2", now)
	app := createScheduledApp(t, ctx, store, secrets, []byte("old secret"))
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	for _, p := range placements {
		reportScheduled(t, ctx, store, p, now, 0, true, false)
	}
	input := scheduledAppInput()
	input.Image = "nginx:2"
	input.Secrets = &[]models.SecretInput{{SecretRef: models.SecretRef{Filename: "config", MountPath: "/run/config"}, Content: []byte("new secret")}}
	if _, err := (services.NewApps(store, secrets)).Update(ctx, app.ID, input); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 || placements[0].version != 2 || placements[1].version != 1 {
		t.Fatalf("expected one replica to advance, got %+v", placements)
	}
	for _, p := range placements {
		snapshot, err := services.NewPlacements(store.PlacementStore, secrets).Desired(ctx, p.node, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Placements) != 1 || len(snapshot.Placements[0].Spec.SecretFiles) != 1 {
			t.Fatal("snapshot missing versioned secret")
		}
		want := "old secret"
		if p.version == 2 {
			want = "new secret"
		}
		if string(snapshot.Placements[0].Spec.SecretFiles[0].Content) != want {
			t.Fatalf("wrong secret for version %d", p.version)
		}
	}
	failed := placements[0]
	failed.version = 1
	reportScheduled(t, ctx, store, failed, now.Add(2*time.Second), 0, true, false)
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); got[1].version != 1 {
		t.Fatalf("advanced after failed first update: %+v", got)
	}
	reportScheduled(t, ctx, store, placements[0], now.Add(2*time.Second), 0, true, true)
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); got[1].version != 1 {
		t.Fatalf("advanced while old container still exists: %+v", got)
	}
	reportScheduled(t, ctx, store, placements[0], now.Add(3*time.Second), 0, true, false)
	if err := scheduler.reconcile(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); got[1].version != 2 {
		t.Fatalf("did not advance after first replica completed rollout: %+v", got)
	}
}

func TestSchedulerIgnoresMissingAndInvalidTelemetry(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	secrets := schedulerSecrets(t)
	scheduler := NewScheduler(store, secrets)
	registerSchedulerNode(t, ctx, store, "node-1", now)
	registerSchedulerNode(t, ctx, store, "node-2", now)
	app := createScheduledApp(t, ctx, store, secrets, nil)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	for _, p := range placements {
		reportScheduled(t, ctx, store, p, now, 40, true, false)
	}
	if err := store.Heartbeat(ctx, placements[0].node, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 2 {
		t.Fatalf("scaled from stale placement status: %d", got)
	}
	reportScheduled(t, ctx, store, placements[0], now.Add(2*time.Second), 40, false, false)
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 2 {
		t.Fatalf("scaled from invalid CPU sample: %d", got)
	}
	reportScheduled(t, ctx, store, placements[0], now.Add(3*time.Second), 40, true, false)
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: placements[0].node, Arch: "amd64", SelfFencing: true}, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(4*time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 2 {
		t.Fatalf("scaled from telemetry predating reconnect: %d", got)
	}
}

func TestSchedulerRequiresCompatibleFencedNodesWithCapacity(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	secrets := schedulerSecrets(t)
	scheduler := NewScheduler(store, secrets)
	for _, h := range []*pb.Handshake{
		{NodeId: "node-1", Arch: "amd64"},
		{NodeId: "node-2", Arch: "arm64", SelfFencing: true},
		{NodeId: "node-3", Arch: "amd64", SelfFencing: true},
	} {
		if err := store.Handshake(ctx, h, now); err != nil {
			t.Fatal(err)
		}
		if err := store.Heartbeat(ctx, h.NodeId, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 100, RamFreeMb: 80}}, now); err != nil {
			t.Fatal(err)
		}
	}
	input := scheduledAppInput()
	input.TargetArch = "amd64"
	app, err := (services.NewApps(store, secrets)).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 0 {
		t.Fatalf("scheduled on incompatible, unprotected or unfenced node: %d", got)
	}
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-2", Arch: "amd64", SelfFencing: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-2", &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 100, RamFreeMb: 80}}, now); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 1 || got[0].node != "node-2" {
		t.Fatalf("expected one replica constrained by capacity: %+v", got)
	}
	registerSchedulerNode(t, ctx, store, "node-1", now)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 2 || got[0].node == got[1].node {
		t.Fatalf("did not schedule remaining replica when capacity became available: %+v", got)
	}
}

func TestAutoscaleCapsExtremelyHighValidCPU(t *testing.T) {
	now := time.Now()
	app := models.App{
		AppConfig: models.AppConfig{CPUMillicores: 500, MemoryBytes: 64 << 20},
		Autoscaling: &models.Autoscaling{
			MinReplicas: 1, MaxReplicas: 5, DesiredReplicas: 1, TargetCPUPercent: 50, TargetMemoryPercent: 80,
		},
		ConfigVersion: 1,
	}
	replicas := []scheduledReplica{{
		node: "node-1", version: 1,
		status: &pb.PlacementStatus{State: "running", HealthStatus: "healthy",
			ObservedConfigVersion: 1, CpuSampleValid: true, CpuPercent: math.MaxFloat32, MemorySampleValid: true},
	}}
	nodes := map[string]*schedulerNode{"node-1": {lastSeen: now}}
	if got, ok := autoscaleCount(app, replicas, nodes, now, time.Time{}); !ok || got != 5 {
		t.Fatalf("expected maximum scale-up, got %d, valid=%v", got, ok)
	}
}

func testSchedulerStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "scheduler.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Error(err)
		}
	})
	return store
}

func schedulerSecrets(t *testing.T) SecretService {
	t.Helper()
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	tokens := fmt.Sprintf(`{"node-1":"%s","node-2":"%s"}`, strings.Repeat("a", 32), strings.Repeat("b", 32))
	secrets, err := NewSecretService(key, tokens, "api-token", "join-token")
	if err != nil {
		t.Fatal(err)
	}
	return secrets
}

func registerSchedulerNode(t *testing.T, ctx context.Context, store *Store, id string, now time.Time) {
	t.Helper()
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: id, Hostname: id, WgIp: "10.0.0.1", Arch: "amd64", SelfFencing: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, id, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}}, now); err != nil {
		t.Fatal(err)
	}
}

func scheduledAppInput() appInput {
	return appInput{
		AppConfig:   models.AppConfig{Slug: "web", Image: "nginx:1", InternalPort: 80, CPUMillicores: 500, MemoryBytes: 64 << 20},
		Autoscaling: &models.Autoscaling{MinReplicas: 2, MaxReplicas: 3, TargetCPUPercent: 50, TargetMemoryPercent: 80},
	}
}

func createScheduledApp(t *testing.T, ctx context.Context, store *Store, secrets SecretService, content []byte) models.App {
	t.Helper()
	input := scheduledAppInput()
	if content != nil {
		input.Secrets = &[]models.SecretInput{{SecretRef: models.SecretRef{Filename: "config", MountPath: "/run/config"}, Content: content}}
	}
	app, err := (services.NewApps(store, secrets)).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	return app
}

func scheduledPlacements(t *testing.T, ctx context.Context, store *Store, appID string) []scheduledReplica {
	t.Helper()
	rows, err := store.db.QueryContext(ctx, `SELECT placement_id, node_id, desired_version FROM placements WHERE managed_app_id=? ORDER BY placement_id`, appID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var placements []scheduledReplica
	for rows.Next() {
		var p scheduledReplica
		if err := rows.Scan(&p.id, &p.node, &p.version); err != nil {
			t.Fatal(err)
		}
		placements = append(placements, p)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return placements
}

func reportScheduled(t *testing.T, ctx context.Context, store *Store, p scheduledReplica, now time.Time, cpu float32, valid, rollout bool) {
	t.Helper()
	rows, err := store.db.QueryContext(ctx, `SELECT placement_id, status FROM placements WHERE node_id=? AND placement_id<>? AND status IS NOT NULL`, p.node, p.id)
	if err != nil {
		t.Fatal(err)
	}
	var observed []*pb.Placement
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			t.Fatal(err)
		}
		status := &pb.PlacementStatus{}
		if err := protojson.Unmarshal(data, status); err != nil {
			t.Fatal(err)
		}
		observed = append(observed, &pb.Placement{PlacementId: id, Status: status})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	observed = append(observed, &pb.Placement{PlacementId: p.id, Status: &pb.PlacementStatus{
		State: "running", HealthStatus: "healthy", ObservedConfigVersion: p.version,
		CpuPercent: cpu, CpuSampleValid: valid, MemorySampleValid: valid, RolloutInProgress: rollout,
	}})
	err = store.Heartbeat(ctx, p.node, &pb.Heartbeat{
		Metrics:    &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000},
		Placements: observed,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
}
