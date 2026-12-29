package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestCaddyRoutingHandoffRollbackAndDeletion(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Arch: "amd64", WgIp: "10.0.0.1", SelfFencing: true, RouteCoordination: true}, now); err != nil {
		t.Fatal(err)
	}
	metrics := &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: metrics}, now); err != nil {
		t.Fatal(err)
	}
	input := scheduledAppInput()
	input.Domain = "app.example.com"
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 2, TargetCPUPercent: 50, TargetMemoryPercent: 80}
	service := services.NewApps(store, secrets)
	app, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	replica := scheduledPlacements(t, ctx, store, app.ID)[0]
	heartbeat := func(status *pb.PlacementStatus) {
		t.Helper()
		if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: metrics,
			Placements: []*pb.Placement{{PlacementId: replica.id, Status: status}}}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	heartbeat(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 1, ContainerId: "old", HostPort: 10001})
	input.Image = "nginx:2"
	if _, err := service.Update(ctx, app.ID, input); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	old := &pb.BackendStatus{ContainerId: "old", ConfigVersion: 1, HostPort: 10001, HealthStatus: "healthy"}
	heartbeat(&pb.PlacementStatus{State: "running", HealthStatus: "starting", ObservedConfigVersion: 2,
		ContainerId: "new", HostPort: 10002, RolloutInProgress: true, PreviousBackends: []*pb.BackendStatus{old}})
	routes, err := readRoutes(ctx, store.db, time.Now())
	if err != nil || len(routes) != 1 || len(routes[0].backends) != 1 || routes[0].backends[0].container != "old" {
		t.Fatalf("old healthy backend should serve during startup: %+v, %v", routes, err)
	}
	var patched []map[string]any
	fail := true
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/id/vira-ingress/routes" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Method == http.MethodGet {
			w.Header().Set("ETag", `"routes v1"`)
			fmt.Fprint(w, `[{"@id":"vira-foreign","handle":[{"handler":"static_response","status_code":200}]}]`)
			return
		}
		if r.Method != http.MethodPatch || r.Header.Get("If-Match") != `"routes v1"` {
			t.Errorf("unexpected Caddy mutation: %s %s", r.Method, r.Header.Get("If-Match"))
		}
		if fail {
			http.Error(w, "conflict", http.StatusPreconditionFailed)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&patched); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	proxy, err := NewProxyController(store, ProxyConfig{Provider: "caddy", APIURL: server.URL, CaddyServerID: "vira-ingress"})
	if err != nil {
		t.Fatal(err)
	}
	heartbeat(&pb.PlacementStatus{State: "running", HealthStatus: "healthy", ObservedConfigVersion: 2,
		ContainerId: "new", HostPort: 10002, RolloutInProgress: true, PreviousBackends: []*pb.BackendStatus{old}, ReadyRequestId: "ready-1"})
	if err := store.approveRoutes(ctx, routes, time.Now()); err == nil {
		t.Fatal("stale route snapshot must not authorize the rollout")
	}
	if err := proxy.reconcile(ctx, time.Now()); err == nil {
		t.Fatal("proxy failure should block handoff")
	}
	assertRouteApproval(t, ctx, store, replica.node, "", "")
	fail = false
	if err := proxy.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertRouteApproval(t, ctx, store, replica.node, "new", "")
	if len(patched) != 2 || patched[1]["@id"] != "vira-foreign" {
		t.Fatalf("Caddy configuration was not preserved: %+v", patched)
	}
	heartbeat(&pb.PlacementStatus{State: "running", HealthStatus: "unhealthy", ObservedConfigVersion: 2,
		ContainerId: "new", HostPort: 10002, RolloutInProgress: true, PreviousBackends: []*pb.BackendStatus{old}, RollbackContainerId: "new", RollbackRequestId: "rollback-1"})
	if err := proxy.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertRouteApproval(t, ctx, store, replica.node, "", "new")
	heartbeat(&pb.PlacementStatus{State: "running", HealthStatus: "unhealthy", ObservedConfigVersion: 2,
		ContainerId: "new", HostPort: 10002, RollbackContainerId: "new", RollbackRequestId: "rollback-1"})
	if err := proxy.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertRouteApproval(t, ctx, store, replica.node, "", "new")
	routes, err = readRoutes(ctx, store.db, time.Now())
	if err != nil || len(routes[0].withdrawals) != 1 || len(routes[0].backends) != 0 {
		t.Fatalf("unhealthy backend was not withdrawn: %+v, %v", routes, err)
	}
	if pending, err := service.Delete(ctx, app.ID); err != nil || !pending {
		t.Fatalf("expected asynchronous deletion: %v", err)
	}
	if err := proxy.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if len(patched) != 1 || patched[0]["@id"] != "vira-foreign" {
		t.Fatalf("deletion did not remove only managed route: %+v", patched)
	}
	routes, err = readRoutes(ctx, store.db, time.Now())
	if err != nil || len(routes) != 1 || !routes[0].deleting || len(routes[0].draining) != 1 {
		t.Fatalf("expected pending deletion with draining placement: %+v, %v", routes, err)
	}
	if err := store.approveRoutes(ctx, routes, time.Now().Add(routeDrainDelay+time.Second)); err != nil {
		t.Fatal(err)
	}
	if apps, err := store.Apps(ctx, app.ID); err != nil || len(apps) != 0 {
		t.Fatalf("app was not deleted after draining: %+v, %v", apps, err)
	}
}

func TestRoutedAppsRequireCompatibleNodesAndUniqueDomains(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now)
	input := scheduledAppInput()
	input.Domain = "app.example.com"
	input.Autoscaling.MinReplicas = 1
	service := services.NewApps(store, secrets)
	app, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("legacy agent was assigned a routed app: %+v", got)
	}
	input.Slug = "other"
	if _, err := service.Create(ctx, input); !errors.Is(err, errDomainTaken) {
		t.Fatalf("duplicate domain accepted: %v", err)
	}
	input.Domain = "Bad.example.com"
	if _, err := service.Create(ctx, input); !errors.Is(err, errInvalidApp) {
		t.Fatalf("invalid domain accepted: %v", err)
	}
	input = scheduledAppInput()
	input.Autoscaling.MinReplicas = 1
	if _, err := service.Update(ctx, app.ID, input); !errors.Is(err, errRouteChange) {
		t.Fatalf("removing a managed domain was accepted: %v", err)
	}
	input.Domain = "manual.example.com"
	input.Autoscaling = nil
	input.Replicas = &[]models.Placement{{ID: "manual", NodeID: "node-1"}}
	if _, err := service.Create(ctx, input); !errors.Is(err, errRouteNode) {
		t.Fatalf("manual route accepted legacy agent: %v", err)
	}
}

func TestRoutedScaleDownWaitsForProxyAndCanBeCancelled(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	for _, id := range []string{"node-1", "node-2"} {
		if err := store.Handshake(ctx, &pb.Handshake{NodeId: id, Arch: "amd64", WgIp: "10.0.0.1", SelfFencing: true, RouteCoordination: true}, now); err != nil {
			t.Fatal(err)
		}
		if err := store.Heartbeat(ctx, id, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}}, now); err != nil {
			t.Fatal(err)
		}
	}
	input := scheduledAppInput()
	input.Domain = "scale.example.com"
	input.Autoscaling.MinReplicas = 1
	app, err := (services.NewApps(store, secrets)).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	setDesired := func(n int) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `UPDATE app_scheduling SET desired_replicas=? WHERE app_id=?`, n, app.ID); err != nil {
			t.Fatal(err)
		}
		if err := scheduler.reconcile(ctx, now); err != nil {
			t.Fatal(err)
		}
	}
	setDesired(2)
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 2 {
		t.Fatalf("expected two replicas, got %d", got)
	}
	setDesired(1)
	routes, err := readRoutes(ctx, store.db, now)
	if err != nil || len(routes) != 1 || len(routes[0].draining) != 1 {
		t.Fatalf("expected one draining replica: %+v, %v", routes, err)
	}
	setDesired(2)
	routes, err = readRoutes(ctx, store.db, now)
	if err != nil || len(routes[0].draining) != 0 {
		t.Fatalf("scale-up did not cancel pending removal: %+v, %v", routes, err)
	}
	setDesired(1)
	routes, err = readRoutes(ctx, store.db, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.approveRoutes(ctx, routes, now); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 2 {
		t.Fatalf("replica removed before drain delay: %d", got)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE route_drains SET started_at=?`, now.Add(-routeDrainDelay).UnixMilli()); err != nil {
		t.Fatal(err)
	}
	if err := store.approveRoutes(ctx, routes, now); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 1 {
		t.Fatalf("replica not removed after confirmed drain: %d", got)
	}
}

func assertRouteApproval(t *testing.T, ctx context.Context, store *Store, node, approved, rejected string) {
	t.Helper()
	snapshot, err := store.Snapshot(ctx, node, nil, true)
	if err != nil || len(snapshot.Update.Placements) != 1 {
		t.Fatalf("snapshot: %v", err)
	}
	spec := snapshot.Update.Placements[0].Spec
	if !spec.RouteManaged || spec.RouteApprovedContainerId != approved || spec.RouteRejectedContainerId != rejected {
		t.Fatalf("unexpected route approval: %v", spec)
	}
}

func TestTraefikRequiresAppliedRouterAndBackends(t *testing.T) {
	token := strings.Repeat("x", 32)
	applied := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/api/http/routers/"):
			fmt.Fprint(w, `{"status":"enabled","rule":"Host(`+"`app.example.com`"+`)","service":"vira-app@http","entryPoints":["websecure"],"tls":{"certResolver":"le"}}`)
		case strings.HasPrefix(r.URL.Path, "/api/http/services/"):
			url := "http://10.0.0.1:10001"
			if applied {
				url = "http://10.0.0.1:10002"
			}

			fmt.Fprintf(w, `{"status":"enabled","loadBalancer":{"servers":[{"url":%q}]}}`, url)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	proxy, err := NewProxyController(nil, ProxyConfig{Provider: "traefik", APIURL: server.URL,
		ProviderToken: token, CertificateResolver: "le", EntryPoint: "websecure"})
	if err != nil {
		t.Fatal(err)
	}
	routes := []applicationRoute{{id: "app", domain: "app.example.com", backends: []routeBackend{{address: "10.0.0.1:10002", approve: true}}}}
	if err := proxy.verifyTraefik(t.Context(), routes); err == nil {
		t.Fatal("unapplied backend must block approval")
	}
	applied = true
	if err := proxy.verifyTraefik(t.Context(), routes); err != nil {
		t.Fatal(err)
	}
	data, err := proxy.traefikConfig(routes)
	if err != nil {
		t.Fatal(err)
	}
	proxy.traefik = data
	rec := httptest.NewRecorder()
	proxy.TraefikHandler(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatal("provider endpoint must require authentication")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	proxy.TraefikHandler(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"certResolver":"le"`) {
		t.Fatalf("missing TLS configuration: %s", rec.Body.String())
	}
}

func TestCaddyRejectsConflictingUnmanagedHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Error("must not modify routes when an unmanaged host conflicts")
			return
		}
		w.Header().Set("ETag", `"routes v1"`)
		fmt.Fprint(w, `[{"@id":"foreign","match":[{"host":["*.example.com"]}],"handle":[{"handler":"static_response"}]}]`)
	}))
	defer server.Close()
	proxy, err := NewProxyController(nil, ProxyConfig{Provider: "caddy", APIURL: server.URL, CaddyServerID: "vira-ingress"})
	if err != nil {
		t.Fatal(err)
	}
	if err := proxy.applyCaddy(t.Context(), []applicationRoute{{id: "app", domain: "app.example.com"}}); err == nil {
		t.Fatal("expected conflicting unmanaged host to be rejected")
	}
}
