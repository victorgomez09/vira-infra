//go:build linux

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	"github.com/victorgomez09/vira-infra/internal/controlplane"
	"github.com/victorgomez09/vira-infra/internal/controlplane/tlsidentity"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

type dropFinishAck struct {
	jobClient
	dropped bool
}

func (c *dropFinishAck) ReportJob(ctx context.Context, req *pb.ReportJobRequest, opts ...grpc.CallOption) (*pb.JobAck, error) {
	ack, err := c.jobClient.ReportJob(ctx, req, opts...)
	if err == nil && req.State == "finished" && !c.dropped {
		c.dropped = true
		return nil, status.Error(codes.Unavailable, "simulated lost acknowledgement")
	}
	return ack, err
}

func TestJobFlowOverTLSWithLostCompletionAck(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	dir := t.TempDir()
	store, err := controlplane.Open(ctx, filepath.Join(dir, "control.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token := strings.Repeat("a", 32)
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", 32)))
	secretService, err := controlplane.NewSecretService(key, `{"node-1":"`+token+`"}`, "api-token", "join-token")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
		Arch: "amd64", Jobs: true, SelfFencing: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: &pb.NodeMetrics{
		CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048,
	}}, now); err != nil {
		t.Fatal(err)
	}
	server := controlplane.NewServer(store, "api-token", "join-token", secretService)
	server.RequireNodeTokens()
	certDir := filepath.Join(dir, "tls")
	cert, err := tlsidentity.LoadOrCreate(certDir, "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	listener := bufconn.Listen(1 << 20)
	grpcServer := grpc.NewServer(grpc.Creds(credentials.NewServerTLSFromCert(&cert)))
	pb.RegisterClusterControlServer(grpcServer, server)
	go grpcServer.Serve(listener)
	defer grpcServer.Stop()
	transport, err := credentials.NewClientTLSFromFile(filepath.Join(certDir, "ca.crt"), "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
		grpc.WithTransportCredentials(transport))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	client := &dropFinishAck{jobClient: pb.NewClusterControlClient(conn)}
	schedulerCtx, stopScheduler := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		controlplane.NewScheduler(store, secretService).Run(schedulerCtx)
	}()
	defer func() { stopScheduler(); <-done }()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/job-runs", strings.NewReader(
		`{"image":"alpine","command":["true"],"cpu_millicores":100,"memory_bytes":1024,
		"secrets":[{"filename":"key","mount_path":"/run/key","content_base64":"c2VjcmV0"}]}`))
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	server.Router().ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("create job: %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	agent := &pb.JobAgent{NodeId: "node-1", Token: token}
	var job *pb.JobAssignment
	for {
		job, err = client.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
		if err != nil {
			t.Fatal(err)
		}
		if job.Id != "" {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("job was not assigned")
		case <-time.After(10 * time.Millisecond):
		}
	}
	if job.Id != response.RunID || len(job.SecretFiles) != 1 || string(job.SecretFiles[0].Content) != "secret" {
		t.Fatalf("unexpected TLS assignment: %+v", job)
	}
	manager, err := secrets.NewManager(filepath.Join(dir, "secrets"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeJobRuntime{}
	if err := handleJob(ctx, client, rt, manager, dir, agent, job); err != nil {
		t.Fatal(err)
	}
	rt.container.State = "exited"
	job, err = client.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil {
		t.Fatal(err)
	}
	if err := handleJob(ctx, client, rt, manager, dir, agent, job); status.Code(err) != codes.Unavailable {
		t.Fatalf("finish acknowledgement was not dropped: %v", err)
	}
	job, err = client.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || job.State != "succeeded" || len(job.SecretFiles) != 0 {
		t.Fatalf("completion not recovered: %+v %v", job, err)
	}
	if err := handleJob(ctx, client, rt, manager, dir, agent, job); err != nil {
		t.Fatal(err)
	}
	if rt.starts != 1 || rt.container != nil {
		t.Fatalf("job relaunched or cleanup failed: %+v", rt)
	}
	job, err = client.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || job.Id != "" {
		t.Fatalf("cleaned job was redelivered: %+v %v", job, err)
	}
}
