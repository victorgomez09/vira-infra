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
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestJobAPIThroughSchedulerAndAgentProtocol(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{
		NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1", Arch: "amd64", Jobs: true,
	}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: &pb.NodeMetrics{
		CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048,
	}}, now); err != nil {
		t.Fatal(err)
	}
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	body := `{"image":"alpine:3","command":["echo","hello"],"cpu_millicores":100,"memory_bytes":67108864,
		"secrets":[{"filename":"key","mount_path":"/run/key","content_base64":"c2VjcmV0"}]}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/job-runs", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create job: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.RunID == "" {
		t.Fatalf("missing run ID: %v %s", err, rec.Body.String())
	}
	if err := NewScheduler(store, secrets).reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	agent := &pb.JobAgent{NodeId: "node-1", Token: strings.Repeat("a", 32)}
	assignment, err := server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || assignment.Id != result.RunID || len(assignment.SecretFiles) != 1 ||
		string(assignment.SecretFiles[0].Content) != "secret" {
		t.Fatalf("poll assignment: %+v %v", assignment, err)
	}
	for _, report := range []*pb.ReportJobRequest{
		{Agent: agent, Id: result.RunID, State: "running"},
		{Agent: agent, Id: result.RunID, State: "finished", ExitCode: 0},
		{Agent: agent, Id: result.RunID, State: "finished", ExitCode: 0},
	} {
		if _, err := server.ReportJob(ctx, report); err != nil {
			t.Fatalf("report %s: %v", report.State, err)
		}
	}
	run, err := store.GetJob(ctx, result.RunID)
	if err != nil || run.Status != "succeeded" {
		t.Fatalf("unexpected stored result: %+v %v", run, err)
	}
	assignment, err = server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || assignment.Id != result.RunID || assignment.State != "succeeded" || len(assignment.SecretFiles) != 0 {
		t.Fatalf("finished job was not offered for cleanup: %+v %v", assignment, err)
	}
	if _, err := server.ReportJob(ctx, &pb.ReportJobRequest{Agent: agent, Id: result.RunID, State: "cleaned"}); err != nil {
		t.Fatal(err)
	}
	assignment, err = server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || assignment.Id != "" {
		t.Fatalf("cleaned job was redelivered: %+v %v", assignment, err)
	}
	_, err = server.PollJob(ctx, &pb.PollJobRequest{Agent: &pb.JobAgent{NodeId: "node-1", Token: "wrong"}})
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("invalid token accepted: %v", err)
	}
}

func TestJobSchedulerDoesNotAssignOldAgent(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	registerSchedulerNode(t, ctx, store, "node-1", now)
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/job-runs",
		strings.NewReader(`{"image":"alpine","command":["true"],"cpu_millicores":100,"memory_bytes":1024}`))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create job: %d %s", rec.Code, rec.Body.String())
	}

	var response struct {
		ID string `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if err := NewScheduler(store, secrets).reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	run, err := store.GetJob(ctx, response.ID)
	if err != nil || run.Status != "queued" {
		t.Fatalf("old agent received a job: %+v %v", run, err)
	}
}

func TestJobAndCronRejectConflictingSecretMounts(t *testing.T) {
	server := NewServer(testSchedulerStore(t), "api-token", "join-token", schedulerSecrets(t))
	server.RequireNodeTokens()
	for _, endpoint := range []string{"/api/v1/job-runs", "/api/v1/cron-jobs"} {
		t.Run(endpoint, func(t *testing.T) {
			schedule := ""
			if strings.Contains(endpoint, "cron") {
				schedule = `"schedule":"* * * * *",`
			}
			body := `{` + schedule + `"image":"alpine","command":["true"],"cpu_millicores":100,"memory_bytes":1024,
				"volumes":[{"name":"data","container_path":"/data"}],
				"secrets":[{"filename":"key","mount_path":"/data","content_base64":"c2VjcmV0"}]}`
			req := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer api-token")
			rec := httptest.NewRecorder()
			server.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("conflicting mounts accepted: %d %s", rec.Code, rec.Body.String())
			}
			body = strings.Replace(body, `"mount_path":"/data"`, `"mount_path":"/data/key"`, 1)
			req = httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
			req.Header.Set("Authorization", "Bearer api-token")
			rec = httptest.NewRecorder()
			server.Router().ServeHTTP(rec, req)
			if rec.Code != http.StatusAccepted && rec.Code != http.StatusCreated {
				t.Fatalf("nested secret mount rejected: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func TestJobDowngradeAndLateReportRemainUncertain(t *testing.T) {
	for _, downgrade := range []bool{false, true} {
		t.Run(map[bool]string{false: "lost-heartbeat", true: "agent-downgrade"}[downgrade], func(t *testing.T) {
			ctx := t.Context()
			store := testSchedulerStore(t)
			now := time.Now()
			handshake := &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
				Arch: "amd64", Jobs: true}
			lastSeen := now.Add(-failoverAfter - time.Second)
			if downgrade {
				lastSeen = now
			}
			if err := store.Handshake(ctx, handshake, lastSeen); err != nil {
				t.Fatal(err)
			}
			run := models.JobRun{ID: "run", Kind: "job", SecretOwner: "job:run",
				Spec: models.JobSpec{Image: "image", Command: []string{"true"}}}
			if err := store.EnqueueJob(ctx, run, nil, now); err != nil {
				t.Fatal(err)
			}
			if err := store.AssignJob(ctx, run.ID, "node-1", now); err != nil {
				t.Fatal(err)
			}
			if downgrade {
				handshake.Jobs = false
				if err := store.Handshake(ctx, handshake, now); err != nil {
					t.Fatal(err)
				}
			}
			server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
			server.RequireNodeTokens()
			_, err := server.ReportJob(ctx, &pb.ReportJobRequest{
				Agent: &pb.JobAgent{NodeId: "node-1", Token: strings.Repeat("a", 32)},
				Id:    run.ID, State: "finished",
			})
			if status.Code(err) != codes.FailedPrecondition {
				t.Fatalf("late report accepted: %v", err)
			}
			got, err := store.GetJob(ctx, run.ID)
			if err != nil || got.Status != "uncertain" {
				t.Fatalf("job did not remain uncertain: %+v %v", got, err)
			}
		})
	}
}
