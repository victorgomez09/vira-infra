package controlplane

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestL4ServiceSchedulingAndLifecycle(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now)
	apps := services.NewApps(store, secrets)
	input := scheduledAppInput()
	input.Slug = "dns"
	input.InternalPort = 53
	input.TransportProtocol = "udp"
	input.HealthProtocol = "tcp"
	input.HealthPort = 8080
	input.PublicPort = 5353
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}
	app, err := apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("legacy node received UDP service: %+v", got)
	}
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Arch: "amd64", WgIp: "10.0.0.1",
		SelfFencing: true, RouteCoordination: true, TcpHealth: true, L4Services: true}, now); err != nil {
		t.Fatal(err)
	}
	metrics := &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: metrics}, now); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 1 {
		t.Fatalf("expected one placement: %+v", placements)
	}
	snapshot, err := services.NewPlacements(store.PlacementStore, secrets).Desired(ctx, "node-1", nil, true)
	if err != nil || len(snapshot.GetPlacements()) != 1 {
		t.Fatalf("snapshot: %v, %v", snapshot, err)
	}
	spec := snapshot.Placements[0].Spec
	if spec.TransportProtocol != "udp" || spec.HealthPort != 8080 || !spec.RouteManaged {
		t.Fatalf("incorrect UDP placement: %v", spec)
	}
	status := &pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 1, ContainerId: "container", HostPort: 40000}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: metrics,
		Placements: []*pb.Placement{{PlacementId: placements[0].id, Status: status}}}, now); err != nil {
		t.Fatal(err)
	}
	routes, err := readRoutes(ctx, store.db, now)
	if err != nil || len(routes) != 1 || routes[0].protocol != "udp" || routes[0].publicPort != 5353 ||
		len(routes[0].backends) != 1 || routes[0].backends[0].address != "10.0.0.1:40000" {
		t.Fatalf("unexpected UDP routes: %+v, %v", routes, err)
	}
	input.Slug = "duplicate"
	if _, err := apps.Create(ctx, input); !errors.Is(err, models.ErrPublicPortTaken) {
		t.Fatalf("duplicate public UDP port accepted: %v", err)
	}
	input.Slug = "dns"
	input.HealthPort = 8081
	if _, err := apps.Update(ctx, app.ID, input); !errors.Is(err, models.ErrTransportChange) {
		t.Fatalf("health port changed during rollout: %v", err)
	}
	if pending, err := apps.Delete(ctx, app.ID); err != nil || !pending {
		t.Fatalf("public route must drain on deletion: pending=%v error=%v", pending, err)
	}
	routes, err = readRoutes(ctx, store.db, now)
	if err != nil || len(routes) != 1 || !routes[0].deleting || len(routes[0].draining) != 1 {
		t.Fatalf("deleted route did not drain: %+v, %v", routes, err)
	}
	if err := store.approveRoutes(ctx, routes, now); err != nil {
		t.Fatal(err)
	}
	if err := store.approveRoutes(ctx, routes, now.Add(routeDrainDelay+time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := apps.Get(ctx, app.ID); !errors.Is(err, models.ErrAppNotFound) {
		t.Fatalf("drained application was not deleted: %v", err)
	}
}

func TestUDPRequiresIndependentHealthPort(t *testing.T) {
	input := scheduledAppInput()
	input.TransportProtocol = "udp"
	apps := services.NewApps(testSchedulerStore(t), schedulerSecrets(t))
	if _, err := apps.Create(t.Context(), input); !errors.Is(err, models.ErrInvalidApp) {
		t.Fatalf("UDP service without health port accepted: %v", err)
	}

	input.HealthPort = 8080
	input.Domain = "service.example.com"
	if _, err := apps.Create(t.Context(), input); !errors.Is(err, models.ErrInvalidApp) {
		t.Fatalf("UDP service accepted an HTTP domain: %v", err)
	}
}

func TestPublicL4RequiresTraefik(t *testing.T) {
	server := NewServer(testSchedulerStore(t), "api-token", "join-token", schedulerSecrets(t))
	body := `{"slug":"db","image":"db:1","internal_port":5432,"public_port":5432,"health_protocol":"tcp","cpu_millicores":100,"memory_bytes":100000000,"autoscaling":{"min_replicas":1,"max_replicas":1,"target_cpu_percent":70,"target_memory_percent":80}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("public L4 without Traefik: %d %s", rec.Code, rec.Body.String())
	}
	server.SetProxy(&ProxyController{config: ProxyConfig{Provider: "traefik"}})
	req = httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer api-token")
	rec = httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("public L4 with Traefik: %d %s", rec.Code, rec.Body.String())
	}
}

func TestManualUDPRejectsLegacyNode(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	registerSchedulerNode(t, ctx, store, "node-1", time.Now())
	p := &pb.Placement{PlacementId: "p1", AppId: "app", NodeId: "node-1", Spec: &pb.PlacementSpec{
		AppSlug: "app", Image: "image", ConfigVersion: 1, InternalPort: 53, TransportProtocol: "udp", HealthPort: 8080,
	}}
	_, err := services.NewPlacements(store.PlacementStore, secrets).Replace(ctx, "node-1", []*pb.Placement{p})
	if !errors.Is(err, models.ErrL4Node) {
		t.Fatalf("legacy node accepted a UDP placement: %v", err)
	}
}
