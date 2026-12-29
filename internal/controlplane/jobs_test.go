package controlplane

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func TestSchedulerMarksLostJobsUncertainWithoutReassignment(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now.Add(-failoverAfter-time.Second))
	run := models.JobRun{
		ID: "job-run", Kind: "job", SecretOwner: "job:job-run",
		Spec: models.JobSpec{Image: "image", Command: []string{"run"}},
	}
	if err := store.EnqueueJob(ctx, run, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, run.ID, "node-1", now); err != nil {
		t.Fatal(err)
	}
	if err := NewScheduler(store, SecretService{}).reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	persisted, err := store.GetJob(ctx, run.ID)
	if err != nil || persisted.Status != "uncertain" || persisted.NodeID == nil || *persisted.NodeID != "node-1" {
		t.Fatalf("lost execution was not preserved: %+v, %v", persisted, err)
	}
	if err := store.FinishJob(ctx, run.ID, "node-1", 0, now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("late report changed uncertain execution: %v", err)
	}
}

func TestMigrationBlocksInitialPlacementUntilSuccess(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Now()
	secrets := schedulerSecrets(t)
	registerSchedulerNode(t, ctx, store, "node-1", now)
	app := createScheduledApp(t, ctx, store, secrets, nil)
	if err := store.EnqueueMigration(ctx, "migration-initial", app.ID, app.ConfigVersion, []string{"migrate"}, now); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("created placements before migration: %+v", got)
	}
	if err := store.AssignJob(ctx, "migration-initial", "node-1", now); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishJob(ctx, "migration-initial", "node-1", 0, now); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 2 {
		t.Fatalf("successful migration did not unblock placement: %+v", got)
	}
}

func TestMigrationBlocksNewRevisionAfterFailure(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Now()
	secrets := schedulerSecrets(t)
	scheduler := NewScheduler(store, secrets)
	registerSchedulerNode(t, ctx, store, "node-1", now)
	app := createScheduledApp(t, ctx, store, secrets, nil)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, p := range scheduledPlacements(t, ctx, store, app.ID) {
		reportScheduled(t, ctx, store, p, now, 0, true, false)
	}
	input := scheduledAppInput()
	input.Image = "nginx:2"
	updated, err := services.NewApps(store, secrets).Update(ctx, app.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueMigration(ctx, "migration-update", app.ID, updated.ConfigVersion, []string{"migrate"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, "migration-update", "node-1", now); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishJob(ctx, "migration-update", "node-1", 1, now); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, p := range scheduledPlacements(t, ctx, store, app.ID) {
		if p.version != app.ConfigVersion {
			t.Fatalf("failed migration advanced rollout: %+v", p)
		}
	}
	input.Image = "nginx:3"
	next, err := services.NewApps(store, secrets).Update(ctx, app.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	for _, p := range scheduledPlacements(t, ctx, store, app.ID) {
		if p.version != app.ConfigVersion {
			t.Fatalf("new revision bypassed a failed migration: %+v", p)
		}
	}
	if err := store.EnqueueMigration(ctx, "migration-later", app.ID, next.ConfigVersion, []string{"migrate"}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, "migration-later", "node-1", now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("later migration bypassed failure: %v", err)
	}
	if err := store.ResolveJob(ctx, "migration-update", 0, "verified manually", now); err != nil {
		t.Fatal(err)
	}
	resolved, err := store.GetJob(ctx, "migration-update")
	if err != nil || resolved.Resolution == nil || !strings.Contains(*resolved.Resolution, "previous exit code 1") {
		t.Fatalf("failed result was not preserved in resolution: %+v %v", resolved, err)
	}
	if err := store.AssignJob(ctx, "migration-later", "node-1", now); err != nil {
		t.Fatalf("manually confirmed migration did not unblock later migration: %v", err)
	}
}

func TestJobResolutionHTTPRequiresExplicitDecision(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now)
	run := models.JobRun{ID: "run", Kind: "job", SecretOwner: "job:run",
		Spec: models.JobSpec{Image: "image", Command: []string{"run"}}}
	if err := store.EnqueueJob(ctx, run, nil, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, run.ID, "node-1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkNodeJobsUncertain(ctx, "node-1", now); err != nil {
		t.Fatal(err)
	}
	router := NewServer(store, "api-token", "join-token", SecretService{}).Router()
	call := func(method, path, body, token string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	path := "/api/v1/job-runs/run/resolve"
	if got := call(http.MethodPost, path, `{}`, "").Code; got != http.StatusUnauthorized {
		t.Fatalf("unauthenticated resolution status %d", got)
	}
	for _, body := range []string{
		`{"exit_code":0,"explanation":"checked"}`,
		`{"confirmed":true,"explanation":"checked"}`,
		`{"confirmed":true,"exit_code":0,"explanation":" "}`,
	} {
		if got := call(http.MethodPost, path, body, "api-token").Code; got != http.StatusBadRequest {
			t.Fatalf("resolution accepted %s: %d", body, got)
		}
	}
	body := `{"confirmed":true,"exit_code":0,"explanation":"checked old node"}`
	rec := call(http.MethodPost, path, body, "api-token")
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"status":"succeeded"`) {
		t.Fatalf("resolution failed: %d %s", rec.Code, rec.Body.String())
	}
	if got := call(http.MethodPost, path, body, "api-token").Code; got != http.StatusConflict {
		t.Fatalf("duplicate resolution status %d", got)
	}
	if got := call(http.MethodGet, "/api/v1/job-runs/missing", "", "api-token").Code; got != http.StatusNotFound {
		t.Fatalf("missing run status %d", got)
	}
}
