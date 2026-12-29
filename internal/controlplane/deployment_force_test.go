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

func TestDeploymentWithoutBuildPreservesApplicationAndForcesPull(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	input := scheduledAppInput()
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 3, TargetCPUPercent: 60, TargetMemoryPercent: 80}
	input.MigrationCommand = []string{"migrate"}
	input.Secrets = &[]models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/run/db"}, Content: []byte("secret"),
	}}
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	call := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		return rec
	}
	if got := call(`{"app_id":"missing"}`).Code; got != http.StatusNotFound {
		t.Fatalf("missing application: %d", got)
	}
	if got := call(`{"app_id":"` + app.ID + `","build":true}`).Code; got != http.StatusBadRequest {
		t.Fatalf("build without source accepted: %d", got)
	}
	rec := call(`{"app_id":"` + app.ID + `"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("redeploy: %d %s", rec.Code, rec.Body.String())
	}
	if got := call(`{"app_id":"` + app.ID + `"}`).Code; got != http.StatusConflict {
		t.Fatalf("overlapping deployment accepted: %d", got)
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := server.apps.Get(ctx, app.ID)
	if err != nil || updated.ConfigVersion != app.ConfigVersion+1 || updated.Image != app.Image ||
		!updated.PullImage || updated.Autoscaling.MinReplicas != 1 || updated.Autoscaling.MaxReplicas != 3 ||
		updated.Autoscaling.TargetCPUPercent != 60 || len(updated.Secrets) != 1 ||
		len(updated.MigrationCommand) != 1 {
		t.Fatalf("deployment changed application settings: %+v %v", updated, err)
	}
	var spec []byte
	if err := store.db.QueryRowContext(ctx, `SELECT spec FROM job_runs WHERE kind='migration' AND app_id=? AND app_version=?`,
		app.ID, updated.ConfigVersion).Scan(&spec); err != nil {
		t.Fatal(err)
	}
	var migration models.JobSpec
	if err := json.Unmarshal(spec, &migration); err != nil || !migration.PullImage || migration.Image != app.Image {
		t.Fatalf("migration does not use refreshed image: %+v %v", migration, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/deployments?app_id="+app.ID, nil)
	req.Header.Set("Authorization", "Bearer api-token")
	history := httptest.NewRecorder()
	server.Router().ServeHTTP(history, req)
	if history.Code != http.StatusOK || !strings.Contains(history.Body.String(), response.ID) ||
		!strings.Contains(history.Body.String(), `"build":false`) {
		t.Fatalf("deployment missing from history: %d %s", history.Code, history.Body.String())
	}
}

func TestManualDeploymentRequiresCompatibleAgentAndPreservesReplicas(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	now := time.Now()
	handshake := &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1", Arch: "amd64"}
	if err := store.Handshake(ctx, handshake, now); err != nil {
		t.Fatal(err)
	}
	replicas := []models.Placement{{ID: "replica", NodeID: "node-1"}}
	input := scheduledAppInput()
	input.Autoscaling = nil
	input.Replicas = &replicas
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	call := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"app_id":"`+app.ID+`"}`))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		return rec
	}
	if got := call().Code; got != http.StatusConflict {
		t.Fatalf("legacy agent accepted: %d", got)
	}
	handshake.ImagePull = true
	if err := store.Handshake(ctx, handshake, now); err != nil {
		t.Fatal(err)
	}
	if got := call().Code; got != http.StatusAccepted {
		t.Fatalf("compatible agent rejected: %d", got)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := server.apps.Get(ctx, app.ID)
	if err != nil || len(updated.Replicas) != 1 || updated.Replicas[0].ID != "replica" || !updated.PullImage {
		t.Fatalf("manual replicas changed: %+v %v", updated, err)
	}
	snapshot, err := store.Snapshot(ctx, "node-1", nil, false)
	if err != nil || len(snapshot.Update.Placements) != 1 || !snapshot.Update.Placements[0].Spec.PullImage {
		t.Fatalf("agent did not receive pull requirement: %+v %v", snapshot, err)
	}
}

func TestForcedDeploymentReconcilesUpdatedFixedReplicaCount(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{
		NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1", Arch: "amd64", SelfFencing: true, ImagePull: true,
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{
		Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000},
	}, now); err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d: %s", method, path, rec.Code, rec.Body.String())
		}
		return rec
	}
	base := `"slug":"fixed","image":"nginx:alpine","internal_port":80,"cpu_millicores":100,"memory_bytes":67108864`
	rec := call(http.MethodPost, "/api/v1/apps", `{`+base+`}`, http.StatusCreated)
	var app models.App
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 1 {
		t.Fatalf("expected one initial replica: %+v", placements)
	}
	initial := placements[0]
	reportScheduled(t, ctx, store, initial, now, 10, true, false)

	call(http.MethodPut, "/api/v1/apps/"+app.ID, `{`+base+`,"replica_count":2}`, http.StatusOK)
	call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`"}`, http.StatusAccepted)
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 {
		t.Fatalf("expected one additional replica: %+v", placements)
	}
	var added scheduledReplica
	for _, p := range placements {
		if p.id != initial.id {
			added = p
		}
	}
	if added.id == "" || added.version != 3 {
		t.Fatalf("new replica should use deployed revision: %+v", placements)
	}
	reportScheduled(t, ctx, store, added, now.Add(2*time.Second), 10, true, false)
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	for _, p := range placements {
		if p.version != 3 {
			t.Fatalf("expected both replicas on deployed revision: %+v", placements)
		}
	}
	snapshot, err := store.Snapshot(ctx, "node-1", nil, false)
	if err != nil || len(snapshot.Update.Placements) != 2 {
		t.Fatalf("expected agent to receive both replicas: %+v %v", snapshot, err)
	}
}

func TestForcedDeploymentCreatesAndRollsTwoReplicasWithoutNodeToken(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{
		NodeId: "unlisted-node", Hostname: "worker", WgIp: "127.0.0.1", Arch: "amd64", SelfFencing: true, ImagePull: true,
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "unlisted-node", &pb.Heartbeat{
		Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000},
	}, now); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(`{
		"slug":"two-replicas","image":"nginx:alpine","internal_port":80,"health_path":"/",
		"cpu_millicores":100,"memory_bytes":67108864,"target_arch":"amd64","replica_count":2
	}`))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", rec.Code, rec.Body.String())
	}
	var app models.App
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatal(err)
	}

	scheduler := NewScheduler(store, secrets)
	scheduler.AllowUnfencedNodes(true)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	placements := scheduledPlacements(t, ctx, store, app.ID)
	if len(placements) != 2 {
		t.Fatalf("expected 2 placements, got %d", len(placements))
	}

	// One replica is healthy at v1, the other is still unhealthy/pending at v1.
	reportScheduled(t, ctx, store, placements[0], now, 10, true, false)

	deployReq := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"app_id":"`+app.ID+`"}`))
	deployReq.Header.Set("Authorization", "Bearer api-token")
	deployRec := httptest.NewRecorder()
	server.Router().ServeHTTP(deployRec, deployReq)
	if deployRec.Code != http.StatusAccepted {
		t.Fatalf("create deployment: %d %s", deployRec.Code, deployRec.Body.String())
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}

	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	var v2Count int
	for _, p := range placements {
		if p.version == 2 {
			v2Count++
			reportScheduled(t, ctx, store, p, now.Add(2*time.Second), 10, true, false)
		}
	}
	if v2Count != 1 {
		t.Fatalf("expected unhealthy replica to roll to v2 first, got %+v", placements)
	}

	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	placements = scheduledPlacements(t, ctx, store, app.ID)
	for _, p := range placements {
		if p.version != 2 {
			t.Fatalf("expected both replicas on v2, got %+v", placements)
		}
	}
}
