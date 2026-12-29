package controlplane

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

func TestScheduledAppIsPushedWithoutAnotherHeartbeat(t *testing.T) {
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	server := NewServer(store, "api-token", "join-token", secrets)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	schedulerCtx, stopScheduler := context.WithCancel(ctx)
	schedulerDone := make(chan struct{})
	store.notifyScheduler()
	go func() {
		defer close(schedulerDone)
		NewScheduler(store, secrets).Run(schedulerCtx)
	}()
	defer func() { stopScheduler(); <-schedulerDone }()
	deadline := time.Now().Add(time.Second)
	for len(store.reconcileCh) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if len(store.reconcileCh) != 0 {
		t.Fatal("scheduler did not start")
	}
	grpcServer := grpc.NewServer()
	pb.RegisterClusterControlServer(grpcServer, server)
	listener := bufconn.Listen(1 << 20)
	go func() { _ = grpcServer.Serve(listener) }()
	defer grpcServer.Stop()
	conn, err := grpc.NewClient("passthrough:///test",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	stream, err := pb.NewClusterControlClient(conn).StreamSync(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: &pb.Handshake{
		NodeId: "node-1", Hostname: "worker", WgIp: "10.0.0.1", Arch: "amd64", SelfFencing: true,
		JoinToken: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}}}); err != nil {
		t.Fatal(err)
	}
	receiveDesired(t, stream)
	sendHeartbeat(t, stream, &pb.Heartbeat{Metrics: &pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 3000}})
	if msg, err := stream.Recv(); err != nil || msg.GetHeartbeatAck() == nil {
		t.Fatalf("heartbeat acknowledgment: %v, %v", msg, err)
	}
	input := scheduledAppInput()
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}
	app, err := services.NewApps(store, secrets).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	update := receiveDesired(t, stream)
	if len(update.Placements) != 1 || update.Placements[0].AppId != app.ID {
		t.Fatalf("app was not pushed reactively: %v", update)
	}
}
