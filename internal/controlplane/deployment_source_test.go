package controlplane

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestDeploymentSourceSelection(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token := strings.Repeat("a", 32)
	secrets, err := NewSecretService("", `{"node":"`+token+`"}`, "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api", "join", secrets)
	server.RequireNodeTokens()
	if _, err := server.state.connect(ctx, &pb.Handshake{NodeId: "node", Hostname: "worker", WgIp: "10.0.0.1", Arch: "amd64"}, true); err != nil {
		t.Fatal(err)
	}
	input := appInput{AppConfig: models.AppConfig{Slug: "demo", Image: "registry.example.com/app:latest",
		InternalPort: 80, CPUMillicores: 100, MemoryBytes: 100000000, TargetArch: "amd64"},
		Autoscaling: &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}}
	for _, invalid := range []models.AppBuild{
		{Repository: "https://example.com/repo", Branch: "-bad", Image: "registry.example.com/app"},
		{Repository: "https://example.com/repo", Branch: "one..two", Image: "registry.example.com/app"},
		{Repository: "https://example.com/repo", Branch: "main", Revision: "0123456789012345678901234567890123456789", Image: "registry.example.com/app"},
		{Repository: "https://example.com/repo", Path: "../outside", Image: "registry.example.com/app"},
		{Repository: "https://example.com/repo", Path: "/etc", Image: "registry.example.com/app"},
		{Repository: "https://example.com/repo", Path: ".git/config", Image: "registry.example.com/app"},
	} {
		input.Build = &invalid
		if _, err := server.apps.Create(ctx, input); err == nil {
			t.Fatalf("invalid source accepted: %+v", invalid)
		}
	}
	input.Build = &models.AppBuild{Repository: "https://example.com/repo", Branch: "feature/api",
		Path: "backend", Image: "registry.example.com/app"}
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	submit := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments",
			strings.NewReader(`{"app_id":"`+app.ID+`","build":true}`))
		req.Header.Set("Authorization", "Bearer api")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
		}
		var response struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		return response.ID
	}
	id := submit()
	agent := &pb.BuildAgent{NodeId: "node", Token: token, Arch: "amd64", Registry: "registry.example.com"}
	legacy, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || legacy.Id != "" {
		t.Fatalf("old agent received incompatible job: %v %v", legacy, err)
	}
	agent.SourceSelection = true
	job, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || job.Id != id || job.Branch != "feature/api" || job.Path != "backend" || job.Revision != "" {
		t.Fatalf("source selection not delivered: %v %v", job, err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{
		Assignment: &pb.BuildLeaseRequest{Agent: agent, Id: job.Id, Lease: job.Lease}, Error: "test complete",
	}); err != nil {
		t.Fatal(err)
	}
	input.Build = &models.AppBuild{Repository: "https://example.com/repo", Image: "registry.example.com/app"}
	if _, err := server.apps.Update(ctx, app.ID, input); err != nil {
		t.Fatal(err)
	}
	submit()
	agent.SourceSelection = false
	legacy, err = server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || legacy.Id != "" {
		t.Fatalf("old agent received default branch job: %v %v", legacy, err)
	}
	agent.SourceSelection = true
	job, err = server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || job.Id == "" || job.Branch != "" || job.Path != "" || job.Revision != "" {
		t.Fatalf("default source not delivered: %v %v", job, err)
	}
}
