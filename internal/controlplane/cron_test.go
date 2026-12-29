package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestCronQueuesWithoutOverlapAndBlocksOnUncertainty(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	now := base.Add(3*time.Minute + 5*time.Second)
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
		Arch: "amd64", Jobs: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: &pb.NodeMetrics{
		CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048,
	}}, now); err != nil {
		t.Fatal(err)
	}
	sealed, err := secrets.Seal("cron:cron-1", []models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "token", MountPath: "/run/token"}, Content: []byte("cron-secret"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	job := models.CronJob{ID: "cron-1", Schedule: "* * * * *", CreatedAt: base, NextAt: base.Add(time.Minute),
		Spec: models.JobSpec{Image: "image", Command: []string{"run"}, CPUMillicores: 100, MemoryBytes: 1024}}
	if err := store.CreateCron(ctx, job, sealed); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListJobRuns(ctx, job.ID, 10, 0)
	if err != nil || len(runs) != 3 {
		t.Fatalf("expected three queued slots: %+v %v", runs, err)
	}
	var assigned models.JobRun
	for _, run := range runs {
		if run.Status == "assigned" {
			if assigned.ID != "" {
				t.Fatal("overlapping cron jobs were assigned")
			}
			assigned = run
		}
	}
	if assigned.ID == "" || assigned.ScheduledAt == nil || *assigned.ScheduledAt != base.Add(time.Minute).UnixMilli() {
		t.Fatalf("earliest slot not assigned: %+v", assigned)
	}
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	agent := &pb.JobAgent{NodeId: "node-1", Token: strings.Repeat("a", 32)}
	got, err := server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || got.Id != assigned.ID || len(got.SecretFiles) != 1 || string(got.SecretFiles[0].Content) != "cron-secret" {
		t.Fatalf("cron secret snapshot missing: %+v %v", got, err)
	}
	if _, err := server.ReportJob(ctx, &pb.ReportJobRequest{Agent: agent, Id: assigned.ID, State: "finished"}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.ReportJob(ctx, &pb.ReportJobRequest{Agent: agent, Id: assigned.ID, State: "cleaned"}); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	got, err = server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || got.Id == "" || got.Id == assigned.ID {
		t.Fatalf("second slot did not run: %+v %v", got, err)
	}
	if err := store.MarkJobUncertain(ctx, got.Id, agent.NodeId, now); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	runs, err = store.ListJobRuns(ctx, job.ID, 10, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, run := range runs {
		if run.Status == "assigned" || run.Status == "running" {
			t.Fatalf("uncertain run did not block next slot: %+v", run)
		}
	}
}

func TestCronStartupSkipsMissedSlotsButKeepsQueue(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	base := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	job := models.CronJob{ID: "cron-1", Schedule: "* * * * *", CreatedAt: base, NextAt: base.Add(time.Minute),
		Spec: models.JobSpec{Image: "image", Command: []string{"run"}, CPUMillicores: 100, MemoryBytes: 1024}}
	if err := store.CreateCron(ctx, job, nil); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, SecretService{})
	if err := scheduler.reconcile(ctx, base.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.resetCronCursors(ctx, base.Add(10*time.Minute+30*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, base.Add(10*time.Minute+30*time.Second)); err != nil {
		t.Fatal(err)
	}
	runs, err := store.ListJobRuns(ctx, job.ID, 10, 0)
	if err != nil || len(runs) != 1 {
		t.Fatalf("restart discarded queue or enqueued missed slots: %+v %v", runs, err)
	}
	if err := scheduler.reconcile(ctx, base.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	runs, err = store.ListJobRuns(ctx, job.ID, 10, 0)
	if err != nil || len(runs) != 2 || runs[0].ScheduledAt == nil || *runs[0].ScheduledAt != base.Add(11*time.Minute).UnixMilli() {
		t.Fatalf("next slot not scheduled after restart: %+v %v", runs, err)
	}
}

func TestCronHTTPCreateInspectAndDelete(t *testing.T) {
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	server.RequireNodeTokens()
	router := server.Router()
	call := func(method, path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, bytes.NewBufferString(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	body := `{"schedule":"* * * * *","image":"alpine","command":["true"],"cpu_millicores":100,"memory_bytes":1024,
		"secrets":[{"filename":"key","mount_path":"/run/key","content_base64":"c2VjcmV0"}]}`
	created := call(http.MethodPost, "/api/v1/cron-jobs", body)
	if created.Code != http.StatusCreated || strings.Contains(created.Body.String(), "c2VjcmV0") {
		t.Fatalf("create cron: %d %s", created.Code, created.Body.String())
	}
	var cron models.CronJob
	if err := json.Unmarshal(created.Body.Bytes(), &cron); err != nil || cron.ID == "" || len(cron.Secrets) != 1 {
		t.Fatalf("invalid cron response: %+v %v", cron, err)
	}
	if err := store.CheckSecrets(t.Context(), SecretService{}); err == nil {
		t.Fatal("key check ignored cron secrets")
	}
	if got := call(http.MethodGet, "/api/v1/cron-jobs/"+cron.ID, "").Code; got != http.StatusOK {
		t.Fatalf("get cron: %d", got)
	}
	if got := call(http.MethodDelete, "/api/v1/cron-jobs/"+cron.ID, "").Code; got != http.StatusNoContent {
		t.Fatalf("delete cron: %d", got)
	}
	if got := call(http.MethodPost, "/api/v1/cron-jobs", strings.Replace(body, "* * * * *", "@every 1m", 1)).Code; got != http.StatusBadRequest {
		t.Fatalf("accepted nonstandard schedule: %d", got)
	}
}
