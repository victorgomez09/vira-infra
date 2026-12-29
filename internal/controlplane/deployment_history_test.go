package controlplane

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

func TestDeploymentUsesLatestPublishedBuildForCurrentDestination(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	input := scheduledAppInput()
	input.Build = &models.AppBuild{Repository: "https://example.com/repo", Image: "registry.example.com/app"}
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		id, destination, artifact, status string
		published                         any
	}{
		{"old", "registry.example.com/app", "registry.example.com/app:old", "succeeded", 100},
		{"latest", "registry.example.com/app", "registry.example.com/app:new", "failed", 200},
		{"other", "registry.example.com/other", "registry.example.com/other:new", "succeeded", 300},
		{"unpublished", "registry.example.com/app", "registry.example.com/app:not-pushed", "failed", nil},
	} {
		_, err := store.db.ExecContext(ctx, `INSERT INTO builds
			(build_id,slug,manifest,repository,revision,image,registry,arch,status,app_id,expected_version,created_at,artifact,build_requested,published_at)
			VALUES (?,?,'{}','','',?,'registry.example.com','amd64',?,?,1,0,?,1,?)`,
			row.id, app.Slug, row.destination, row.status, app.ID, row.artifact, row.published)
		if err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"app_id":"`+app.ID+`"}`))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("redeploy: %d %s", rec.Code, rec.Body.String())
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	updated, err := server.apps.Get(ctx, app.ID)
	if err != nil || updated.Image != "registry.example.com/app:new" {
		t.Fatalf("wrong published image selected: %q %v", updated.Image, err)
	}
}
