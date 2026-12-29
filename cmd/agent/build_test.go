package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestBuildWorkerDeploymentFlow(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	for _, name := range []string{"git", "nixpacks", "docker"} {
		script := "#!/bin/sh\n"
		if name == "git" {
			script += "if [ \"$1\" = clone ]; then for last do :; done; /bin/mkdir -p \"$last/backend\"; fi\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	store, err := controlplane.Open(ctx, filepath.Join(dir, "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	token := strings.Repeat("x", 32)
	secrets, err := controlplane.NewSecretService("", `{"node-1":"`+token+`"}`, "api", "join")
	if err != nil {
		t.Fatal(err)
	}
	control := controlplane.NewServer(store, "api", "join", secrets)
	control.RequireNodeTokens()
	if err := control.SetBuildRegistry("registry.example.com"); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	grpcServer := grpc.NewServer()
	pb.RegisterClusterControlServer(grpcServer, control)
	go grpcServer.Serve(listener)
	defer grpcServer.Stop()
	conn, err := grpc.NewClient(listener.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stream, err := pb.NewClusterControlClient(conn).StreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: &pb.Handshake{
		NodeId: "node-1", JoinToken: token, Hostname: "worker", WgIp: "10.0.0.1", Arch: "amd64", SelfFencing: true, ImagePull: true,
	}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Recv(); err != nil {
		t.Fatal(err)
	}
	desired := make(chan *pb.DesiredStateUpdate, 1)
	streamDone := make(chan struct{})
	go func() {
		defer close(streamDone)
		for {
			msg, err := stream.Recv()
			if err != nil {
				return
			}
			if update := msg.GetDesiredState(); update != nil && len(update.Placements) > 0 {
				select {
				case desired <- update:
				default:
				}
			}
		}
	}()
	heartbeatDone := make(chan struct{})
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Heartbeat{Heartbeat: &pb.Heartbeat{
				Metrics: &pb.NodeMetrics{CpuCores: 2, RamTotalMb: 2048, RamFreeMb: 2048},
			}}}); err != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	}()
	appBody := `{"slug":"demo","internal_port":8080,
		"cpu_millicores":100,"memory_bytes":100000000,"target_arch":"amd64",
		"autoscaling":{"min_replicas":1,"max_replicas":1,"target_cpu_percent":80,"target_memory_percent":80},
		"build":{"repository":"https://github.com/example/app.git","branch":"feature/api","path":"backend"}}`
	req := httptest.NewRequest(http.MethodPost, "/api/v1/apps", strings.NewReader(appBody))
	req.Header.Set("Authorization", "Bearer api")
	rec := httptest.NewRecorder()
	router := control.Router()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("create app: %d %s", rec.Code, rec.Body.String())
	}
	var app struct {
		ID string `json:"app_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &app); err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/api/v1/deployments", strings.NewReader(`{"app_id":"`+app.ID+`"}`))
	req.Header.Set("Authorization", "Bearer api")
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("submit: %d %s", rec.Code, rec.Body.String())
	}
	var response struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	workerDone := make(chan struct{})
	go func() {
		defer close(workerDone)
		runBuildWorker(ctx, listener.Addr().String(), &pb.BuildAgent{
			NodeId: "node-1", Token: token, Arch: "amd64", Registry: "registry.example.com", SourceSelection: true,
		}, insecure.NewCredentials())
	}()
	deployDone := make(chan struct{})
	go func() { defer close(deployDone); control.RunDeployments(ctx) }()
	schedulerDone := make(chan struct{})
	schedulerReady := make(chan struct{})
	go func() {
		defer close(schedulerDone)
		select {
		case <-ctx.Done():
			return
		case <-schedulerReady:
			controlplane.NewScheduler(store, secrets).Run(ctx)
		}
	}()
	defer func() {
		cancel()
		<-workerDone
		<-deployDone
		<-schedulerDone
		<-heartbeatDone
		<-streamDone
	}()

	deadline := time.Now().Add(20 * time.Second)
	succeeded := false
	var deployedImage string
	var placementImage string
	schedulerStarted := false
	for time.Now().Before(deadline) {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/deployments/"+response.ID, nil)
		request.Header.Set("Authorization", "Bearer api")
		result := httptest.NewRecorder()
		router.ServeHTTP(result, request)
		if result.Code != http.StatusOK {
			t.Fatalf("deployment status: %d %s", result.Code, result.Body.String())
		}
		if strings.Contains(result.Body.String(), `"status":"succeeded"`) {
			succeeded = true
			if !schedulerStarted {
				close(schedulerReady)
				schedulerStarted = true
			}
			var deployment struct {
				Image string `json:"image"`
			}
			if err := json.Unmarshal(result.Body.Bytes(), &deployment); err != nil {
				t.Fatal(err)
			}
			deployedImage = deployment.Image
		}
		if strings.Contains(result.Body.String(), `"status":"failed"`) {
			t.Fatalf("deployment failed: %s", result.Body.String())
		}
		select {
		case update := <-desired:
			if len(update.Placements) == 1 {
				placementImage = update.Placements[0].GetSpec().GetImage()
			}
		default:
		}
		if succeeded && deployedImage != "" && placementImage == deployedImage {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatal("deployment did not reach the agent as a desired placement")
}
