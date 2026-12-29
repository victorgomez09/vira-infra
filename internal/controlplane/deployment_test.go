package controlplane

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

func TestDeploymentBuildAndUpdate(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token := strings.Repeat("a", 32)
	secrets, err := NewSecretService("", `{"node-1":"`+token+`"}`, "api-token", "join-token")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	handshake := &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "10.0.0.1", Arch: "amd64", SelfFencing: true}
	if _, err := server.state.connect(ctx, handshake, true); err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	createInput := appInput{AppConfig: models.AppConfig{Slug: "demo", Image: "registry.example.com/project/app:latest",
		InternalPort: 8080, CPUMillicores: 100, MemoryBytes: 100000000, TargetArch: "amd64",
		Build: &models.AppBuild{Repository: "https://github.com/example/app.git",
			Revision: "0123456789012345678901234567890123456789", Image: "registry.example.com/project/app"}},
		Autoscaling: &models.Autoscaling{MinReplicas: 1, MaxReplicas: 3, TargetCPUPercent: 70, TargetMemoryPercent: 80}}
	created, err := server.apps.Create(ctx, createInput)
	if err != nil {
		t.Fatal(err)
	}
	manifest := `{"app_id":"` + created.ID + `","build":true}`
	submit := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(manifest))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
		}
		var result struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.ID == "" {
			t.Fatalf("invalid response: %s (%v)", rec.Body.String(), err)
		}
		return result.ID
	}
	agent := &pb.BuildAgent{NodeId: "node-1", Token: token, Arch: "amd64", Registry: "registry.example.com"}
	firstID := submit()
	untrusted := proto.Clone(agent).(*pb.BuildAgent)
	untrusted.Token = "join-token"
	if _, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: untrusted}); status.Code(err) != codes.Unauthenticated {
		t.Fatalf("shared token accepted for build: %v", err)
	}
	wrongRegistry := proto.Clone(agent).(*pb.BuildAgent)
	wrongRegistry.Registry = "other.example.com"
	empty, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: wrongRegistry})
	if err != nil || empty.Id != "" {
		t.Fatalf("wrong registry claimed build: %v %v", empty, err)
	}
	job, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || job.Id != firstID || !strings.HasPrefix(job.Image, "registry.example.com/project/app:vira-") {
		t.Fatalf("assignment: %v %v", job, err)
	}
	lease := &pb.BuildLeaseRequest{Agent: agent, Id: job.Id, Lease: job.Lease}
	if _, err := server.RenewBuild(ctx, lease); err != nil {
		t.Fatal(err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: lease}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: lease}); err != nil {
		t.Fatalf("finish retry: %v", err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	apps, err := server.apps.List(ctx)
	if err != nil || len(apps) != 1 || apps[0].Image != job.Image || apps[0].Autoscaling == nil ||
		apps[0].Autoscaling.MinReplicas != 1 || apps[0].Autoscaling.MaxReplicas != 3 || apps[0].Autoscaling.TargetCPUPercent != 70 ||
		apps[0].Build == nil {
		t.Fatalf("deployed app: %+v %v", apps, err)
	}
	initial := apps[0]
	secondID := submit()
	second, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || second.Id != secondID || second.Image == job.Image {
		t.Fatalf("second assignment: %v %v", second, err)
	}
	secondLease := &pb.BuildLeaseRequest{Agent: agent, Id: second.Id, Lease: second.Lease}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: secondLease, Error: "build failed"}); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	app, err := server.apps.Get(ctx, initial.ID)
	if err != nil || app.Image != job.Image || app.ConfigVersion != initial.ConfigVersion {
		t.Fatalf("failed build changed application: %+v %v", app, err)
	}
	thirdID := submit()
	third, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || third.Id != thirdID {
		t.Fatalf("third assignment: %v %v", third, err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{Agent: agent, Id: third.Id, Lease: third.Lease}}); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	app, err = server.apps.Get(ctx, initial.ID)
	if err != nil || app.Image != third.Image || app.ConfigVersion != initial.ConfigVersion+1 {
		t.Fatalf("updated application: %+v %v", app, err)
	}
	fourthID := submit()
	fourth, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || fourth.Id != fourthID {
		t.Fatalf("fourth assignment: %v %v", fourth, err)
	}
	changed := app.AppConfig
	changed.EnvVars = map[string]string{"CHANGED": "yes"}
	if _, err := server.apps.Update(ctx, app.ID, appInput{AppConfig: changed, Autoscaling: &models.Autoscaling{
		MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 80, TargetMemoryPercent: 80,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{Agent: agent, Id: fourth.Id, Lease: fourth.Lease}}); err != nil {
		t.Fatal(err)
	}
	if err := server.applyPublishedDeployment(ctx); err != nil {
		t.Fatal(err)
	}
	app, err = server.apps.Get(ctx, initial.ID)
	if err != nil || app.Image != third.Image || app.EnvVars["CHANGED"] != "yes" {
		t.Fatalf("concurrent update overwritten: %+v %v", app, err)
	}
	var fourthStatus string
	if err := store.db.QueryRowContext(ctx, `SELECT status FROM builds WHERE build_id=?`, fourthID).Scan(&fourthStatus); err != nil || fourthStatus != "failed" {
		t.Fatalf("concurrent deployment status: %q %v", fourthStatus, err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/deployments/"+thirdID, nil)
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte(`"status":"succeeded"`)) {
		t.Fatalf("deployment status: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDeploymentLeaseExpiryAndValidation(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	token := strings.Repeat("b", 32)
	secrets, err := NewSecretService("", fmt.Sprintf(`{"node":"%s"}`, token), "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api", "join", secrets)
	server.RequireNodeTokens()
	if _, err := server.state.connect(ctx, &pb.Handshake{NodeId: "node", Hostname: "worker", WgIp: "10.0.0.2", Arch: "amd64"}, true); err != nil {
		t.Fatal(err)
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO builds(build_id,slug,manifest,repository,revision,image,registry,arch,status,created_at)
		VALUES ('build-1','demo','{}','https://example.com/repo','0123456789012345678901234567890123456789','registry.example.com/app','registry.example.com','amd64','queued',?)`, time.Now().UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	agent := &pb.BuildAgent{NodeId: "node", Token: token, Arch: "amd64", Registry: "registry.example.com"}
	first, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || first.Id == "" {
		t.Fatalf("first lease: %v %v", first, err)
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE builds SET lease_until=0 WHERE build_id=?`, first.Id); err != nil {
		t.Fatal(err)
	}
	second, err := server.PollBuild(ctx, &pb.PollBuildRequest{Agent: agent})
	if err != nil || second.Id != first.Id || second.Image == first.Image {
		t.Fatalf("reassignment: %v %v", second, err)
	}
	_, err = server.FinishBuild(ctx, &pb.FinishBuildRequest{Assignment: &pb.BuildLeaseRequest{Agent: agent, Id: first.Id, Lease: first.Lease}})
	if status.Code(err) != codes.FailedPrecondition {
		t.Fatalf("expired worker finished build: %v", err)
	}
	for _, invalid := range []string{
		`{"source":{"repository":"file:///tmp/x","revision":"0123456789012345678901234567890123456789"}}`,
		`{"unexpected":true}`,
	} {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(invalid))
		req.Header.Set("Authorization", "Bearer api")
		rec := httptest.NewRecorder()
		server.Router().ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid manifest: %d %s", rec.Code, rec.Body.String())
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"source":{"repository":"`+strings.Repeat("x", 1<<20)+`"}}`))
	req.Header.Set("Authorization", "Bearer api")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized manifest: %d %s", rec.Code, rec.Body.String())
	}
}
