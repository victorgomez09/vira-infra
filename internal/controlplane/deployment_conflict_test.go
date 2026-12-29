package controlplane

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDeploymentDoesNotOverwriteConcurrentApplicationChanges(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	input := scheduledAppInput()
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	call := func() int {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"app_id":"`+app.ID+`"}`))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		return rec.Code
	}
	if got := call(); got != http.StatusAccepted {
		t.Fatalf("initial deployment: %d", got)
	}
	input.Slug = "renamed"
	input.EnvVars = map[string]string{"CHANGED": "yes"}
	if _, err := server.apps.Update(ctx, app.ID, input); err != nil {
		t.Fatal(err)
	}
	if got := call(); got != http.StatusConflict {
		t.Fatalf("accepted concurrent deployment after rename: %d", got)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	current, err := server.apps.Get(ctx, app.ID)
	if err != nil || current.Slug != "renamed" || current.EnvVars["CHANGED"] != "yes" {
		t.Fatalf("deployment overwrote changes: %+v %v", current, err)
	}
	var state string
	if err := store.db.QueryRowContext(ctx, `SELECT status FROM builds WHERE app_id=?`, app.ID).Scan(&state); err != nil || state != "failed" {
		t.Fatalf("conflicting deployment was not marked failed: %s %v", state, err)
	}
}
