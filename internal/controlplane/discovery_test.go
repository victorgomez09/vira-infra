package controlplane

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestInternalServicesUseOnlyHealthyMeshEndpoints(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	if err := server.EnableMesh(ctx, store, "10.245.0.0/16", "10.246.0.0/16"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now)
	registerSchedulerNode(t, ctx, store, "node-2", now)
	if _, err := store.db.ExecContext(ctx, `INSERT INTO mesh_nodes(node_id,allocation,public_key,endpoint) VALUES
		('node-1',0,'key-1','endpoint-1'),('node-2',1,'key-2','endpoint-2')`); err != nil {
		t.Fatal(err)
	}
	input := scheduledAppInput()
	input.InternalName = "api"
	app, err := services.NewApps(store, secrets).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Slug = "other"
	if _, err := services.NewApps(store, secrets).Create(ctx, input); !errors.Is(err, models.ErrInternalNameTaken) {
		t.Fatalf("duplicate internal name: %v", err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 {
		t.Fatalf("expected two placements: %+v", placements)
	}
	for _, p := range placements {
		address := "10.246.0.2"
		if p.node == "node-2" {
			address = "10.246.1.2"
		}
		state, err := protojson.Marshal(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ContainerIp: address})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.db.ExecContext(ctx, `UPDATE placements SET status=? WHERE placement_id=?`, state, p.id); err != nil {
			t.Fatal(err)
		}
	}
	records, err := server.internalServices(ctx)
	if err != nil || len(records) != 1 || records[0].Name != "api" || !reflect.DeepEqual(records[0].Addresses, []string{"10.246.0.2", "10.246.1.2"}) {
		t.Fatalf("catalog: %v %v", records, err)
	}
	state, err := protojson.Marshal(&pb.PlacementStatus{State: "running", HealthStatus: "unhealthy", ContainerIp: "10.246.0.2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE placements SET status=? WHERE node_id='node-1'`, state); err != nil {
		t.Fatal(err)
	}
	records, err = server.internalServices(ctx)
	if err != nil || !reflect.DeepEqual(records[0].Addresses, []string{"10.246.1.2"}) {
		t.Fatalf("unhealthy endpoint included: %v %v", records, err)
	}
	state, err = protojson.Marshal(&pb.PlacementStatus{
		State: "running", HealthStatus: "unhealthy",
		PreviousBackends: []*pb.BackendStatus{
			{HealthStatus: "healthy", ContainerIp: "10.246.0.3"},
			{HealthStatus: "healthy", ContainerIp: "10.246.1.99"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE placements SET status=? WHERE node_id='node-1'`, state); err != nil {
		t.Fatal(err)
	}
	records, err = server.internalServices(ctx)
	if err != nil || !reflect.DeepEqual(records[0].Addresses, []string{"10.246.0.3", "10.246.1.2"}) {
		t.Fatalf("previous healthy backend or subnet validation: %v %v", records, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE nodes SET last_heartbeat=? WHERE node_id='node-1'`, now.Add(-2*offlineAfter).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	records, err = server.internalServices(ctx)
	if err != nil || !reflect.DeepEqual(records[0].Addresses, []string{"10.246.1.2"}) {
		t.Fatalf("offline node included: %v %v", records, err)
	}
}
