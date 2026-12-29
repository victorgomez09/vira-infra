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

func TestSourceAppWaitsForFirstBuildAndMigration(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	if err := server.SetBuildRegistry("registry.example.com"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
		Arch: "amd64", Jobs: true, SelfFencing: true, ImagePull: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: &pb.NodeMetrics{
		CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048,
	}}, now); err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec
	}
	body := `{"slug":"source","internal_port":80,"cpu_millicores":100,"memory_bytes":67108864,
		"target_arch":"amd64","build":{"repository":"https://example.com/repo","branch":"main","path":"backend"},
		"migration_command":["migrate"],"autoscaling":{"min_replicas":1,"max_replicas":1,"target_cpu_percent":70,"target_memory_percent":80}}`
	rec := call(http.MethodPost, "/api/v1/apps", body, http.StatusCreated)
	var app models.App
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatal(err)
	}
	if app.Image != "" || app.Build == nil || !strings.HasPrefix(app.Build.Image, "registry.example.com/vira/") {
		t.Fatalf("incorrect source app: %+v", app)
	}
	generated := app.Build.Image
	rec = call(http.MethodPut, "/api/v1/apps/"+app.ID, body, http.StatusOK)
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil || app.Build == nil || app.Build.Image != generated || app.Image != "" {
		t.Fatalf("source update changed generated destination: %s %v", rec.Body.String(), err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("scheduled without an image: %+v", got)
	}
	var migrations int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM job_runs WHERE app_id=?`, app.ID).Scan(&migrations); err != nil || migrations != 0 {
		t.Fatalf("migration queued before image existed: %d, %v", migrations, err)
	}
	rec = call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`"}`, http.StatusAccepted)
	var deployment struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &deployment); err != nil || deployment.Status != "queued" {
		t.Fatalf("first deployment did not queue a build: %s %v", rec.Body.String(), err)
	}
	builder := &pb.BuildAgent{NodeId: "node-1", Token: strings.Repeat("a", 32),
		Arch: "amd64", Registry: "registry.example.com", SourceSelection: true}
	job, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: builder})
	if err != nil || job.Id != deployment.ID || job.Branch != "main" || job.Path != "backend" ||
		!strings.HasPrefix(job.Image, app.Build.Image+":vira-") {
		t.Fatalf("wrong build assignment: %+v %v", job, err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{
		Agent: builder, Id: job.Id, Lease: job.Lease,
	}, Error: "build failed"}); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("failed build started replicas: %+v", got)
	}
	call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`"}`, http.StatusAccepted)
	job, err = server.PollBuild(ctx, &pb.PollBuildRequest{Agent: builder})
	if err != nil || job.Id == "" || job.Id == deployment.ID {
		t.Fatalf("failed build was not retried on request: %+v %v", job, err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{
		Agent: builder, Id: job.Id, Lease: job.Lease,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	app, err = server.apps.Get(ctx, app.ID)
	if err != nil || app.Image != job.Image {
		t.Fatalf("build did not update app: %+v %v", app, err)
	}
	if err := scheduler.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("scheduled before migration: %+v", got)
	}
	agent := &pb.JobAgent{NodeId: "node-1", Token: strings.Repeat("a", 32)}
	migration, err := server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || migration.Id == "" || migration.Image != job.Image {
		t.Fatalf("migration did not use built image: %+v %v", migration, err)
	}
	if _, err := server.ReportJob(ctx, &pb.ReportJobRequest{Agent: agent, Id: migration.Id, State: "finished"}); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 1 {
		t.Fatalf("migration did not unblock replicas: %+v", got)
	}
	rec = call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`"}`, http.StatusAccepted)
	if err := json.Unmarshal(rec.Body.Bytes(), &deployment); err != nil || deployment.Status != "published" {
		t.Fatalf("later deployment should reuse image: %s %v", rec.Body.String(), err)
	}
}

func TestSourceAppManualReplicasWaitForImage(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	server.RequireNodeTokens()
	if err := server.SetBuildRegistry("registry.example.com"); err != nil {
		t.Fatal(err)
	}
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
		Arch: "amd64", SelfFencing: true, ImagePull: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body.String())
		}
		return rec
	}
	body := `{"slug":"source","internal_port":80,"cpu_millicores":100,"memory_bytes":67108864,
		"target_arch":"amd64","build":{"repository":"https://example.com/repo"},
		"replicas":[{"placement_id":"replica-1","node_id":"node-1"}]}`
	rec := call(http.MethodPost, "/api/v1/apps", body, http.StatusCreated)
	var app models.App
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil || len(app.Replicas) != 1 {
		t.Fatalf("pending replica was not retained: %s %v", rec.Body.String(), err)
	}
	conflict := strings.Replace(body, `"slug":"source"`, `"slug":"other"`, 1)
	call(http.MethodPost, "/api/v1/apps", conflict, http.StatusConflict)
	snapshot, err := store.Snapshot(ctx, "node-1", nil, false)
	if err != nil || len(snapshot.Update.Placements) != 0 {
		t.Fatalf("agent received placement before build: %+v %v", snapshot, err)
	}

	call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`"}`, http.StatusAccepted)
	builder := &pb.BuildAgent{NodeId: "node-1", Token: strings.Repeat("a", 32),
		Arch: "amd64", Registry: "registry.example.com", SourceSelection: true}
	job, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: builder})
	if err != nil || job.Id == "" {
		t.Fatalf("build not assigned: %+v %v", job, err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{
		Agent: builder, Id: job.Id, Lease: job.Lease,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.Snapshot(ctx, "node-1", nil, false)
	if err != nil || len(snapshot.Update.Placements) != 1 || snapshot.Update.Placements[0].Spec.Image != job.Image {
		t.Fatalf("pending replica did not receive built image: %+v %v", snapshot, err)
	}
}

func TestAppSourceInputValidation(t *testing.T) {
	server := NewServer(testSchedulerStore(t), "api-token", "join-token", schedulerSecrets(t))
	router := server.Router()
	call := func(body string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("got %d, want %d: %s", rec.Code, want, rec.Body.String())
		}
	}
	base := `"slug":"web","internal_port":80,"cpu_millicores":100,"memory_bytes":67108864,
		"autoscaling":{"min_replicas":1,"max_replicas":1,"target_cpu_percent":70,"target_memory_percent":80}`
	build := `"build":{"repository":"https://example.com/repo"}`
	call(`{`+base+`}`, http.StatusBadRequest)
	call(`{`+base+`,"image":"registry.example.com/app"}`, http.StatusBadRequest)
	call(`{`+base+`,"image":"nginx:alpine",`+build+`}`, http.StatusBadRequest)
	call(`{`+base+`,"build":{"repository":"https://example.com/repo","image":"registry.example.com/app"}}`, http.StatusBadRequest)
	call(`{`+base+`,`+build+`}`, http.StatusServiceUnavailable)
	call(`{`+base+`,"image":"nginx:alpine"}`, http.StatusCreated)
	if err := server.SetBuildRegistry("https://registry.example.com/path"); err == nil {
		t.Fatal("invalid registry accepted")
	}
}
