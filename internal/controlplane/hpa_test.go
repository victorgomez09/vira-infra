package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestAppDefaultsToFixedReplicaAndCanToggleHPA(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	router := server.Router()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s: got %d: %s", method, rec.Code, rec.Body.String())
		}
		return rec
	}
	base := `"slug":"fixed","image":"nginx:alpine","internal_port":80,"cpu_millicores":500,"memory_bytes":67108864`
	rec := call(http.MethodPost, "/api/v1/apps", `{`+base+`}`, http.StatusCreated)
	var app models.App
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatal(err)
	}
	if app.ReplicaCount != 1 || app.Autoscaling == nil || app.Autoscaling.IsEnabled() || app.Autoscaling.DesiredReplicas != 1 {
		t.Fatalf("incorrect default: %+v", app)
	}
	path := "/api/v1/apps/" + app.ID
	call(http.MethodPut, path, `{`+base+`,"replica_count":3}`, http.StatusOK)
	app, err := server.apps.Get(ctx, app.ID)
	if err != nil || app.Autoscaling.IsEnabled() || app.ReplicaCount != 3 || app.Autoscaling.DesiredReplicas != 3 {
		t.Fatalf("fixed count not updated: %+v %v", app, err)
	}
	call(http.MethodPut, path, `{`+base+`,"autoscaling":{"target_cpu_percent":70}}`, http.StatusBadRequest)
	call(http.MethodPut, path, `{`+base+`,"autoscaling":{"target_cpu_percent":70,"target_memory_percent":80}}`, http.StatusOK)
	app, err = server.apps.Get(ctx, app.ID)
	if err != nil || !app.Autoscaling.IsEnabled() || app.Autoscaling.MinReplicas != 1 ||
		app.Autoscaling.MaxReplicas != 5 || app.Autoscaling.DesiredReplicas != 3 || app.Autoscaling.TargetMemoryPercent != 80 {
		t.Fatalf("HPA defaults or current count incorrect: %+v %v", app, err)
	}
	call(http.MethodPut, path, `{`+base+`,"replica_count":2,"autoscaling":{"enabled":false}}`, http.StatusOK)
	app, err = server.apps.Get(ctx, app.ID)
	if err != nil || app.Autoscaling.IsEnabled() || app.Autoscaling.DesiredReplicas != 2 {
		t.Fatalf("HPA was not disabled: %+v %v", app, err)
	}
}

func TestAutoscaleUsesLargerCPUOrMemoryRecommendation(t *testing.T) {
	now := time.Now()
	app := models.App{AppConfig: models.AppConfig{CPUMillicores: 1000, MemoryBytes: 1000},
		Autoscaling: &models.Autoscaling{MinReplicas: 1, MaxReplicas: 5, DesiredReplicas: 2,
			TargetCPUPercent: 50, TargetMemoryPercent: 50}, ConfigVersion: 1}
	nodes := map[string]*schedulerNode{"node": {lastSeen: now}}
	replicas := []scheduledReplica{
		{node: "node", version: 1, status: &pb.PlacementStatus{State: "running", HealthStatus: "healthy",
			ObservedConfigVersion: 1, CpuSampleValid: true, MemorySampleValid: true, CpuPercent: 25, MemoryBytes: 750}},
		{node: "node", version: 1, status: &pb.PlacementStatus{State: "running", HealthStatus: "healthy",
			ObservedConfigVersion: 1, CpuSampleValid: true, MemorySampleValid: true, CpuPercent: 25, MemoryBytes: 750}},
	}
	if got, ok := autoscaleCount(app, replicas, nodes, now, time.Time{}); !ok || got != 3 {
		t.Fatalf("memory should scale to 3: %d %v", got, ok)
	}
	replicas[0].status.CpuPercent, replicas[1].status.CpuPercent = 100, 100
	if got, ok := autoscaleCount(app, replicas, nodes, now, time.Time{}); !ok || got != 4 {
		t.Fatalf("CPU should scale to 4: %d %v", got, ok)
	}
	replicas[0].status.MemorySampleValid = false
	if _, ok := autoscaleCount(app, replicas, nodes, now, time.Time{}); ok {
		t.Fatal("scaled with a missing memory sample")
	}
}

func TestFixedReplicasIgnoreAutoscalingMetrics(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Now()
	secrets := schedulerSecrets(t)
	registerSchedulerNode(t, ctx, store, "node-1", now)
	input := scheduledAppInput()
	input.Autoscaling = nil
	app, err := NewServer(store, "api-token", "join-token", secrets).apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 1 {
		t.Fatalf("expected one fixed replica: %+v", placements)
	}
	reportScheduled(t, ctx, store, placements[0], now.Add(time.Second), 500, true, false)
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := len(scheduledPlacements(t, ctx, store, app.ID)); got != 1 {
		t.Fatalf("fixed replica count changed with load: %d", got)
	}
}
