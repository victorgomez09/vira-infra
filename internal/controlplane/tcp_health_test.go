package controlplane

import (
	"errors"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestTCPHealthRequiresCapableAgent(t *testing.T) {
	now := time.Now()
	scheduler := NewScheduler(testSchedulerStore(t), schedulerSecrets(t))
	app := models.App{AppConfig: models.AppConfig{HealthProtocol: "tcp", CPUMillicores: 100, MemoryBytes: 64 << 20}}
	node := &schedulerNode{id: "node-1", fencing: true, hasMetrics: true, lastSeen: now,
		metrics: pb.NodeMetrics{CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048}}
	nodes := map[string]*schedulerNode{node.id: node}
	if scheduler.selectNode(app, nodes, nil, now) != nil {
		t.Fatal("selected an agent that cannot probe TCP")
	}
	node.tcpHealth = true
	if scheduler.selectNode(app, nodes, nil, now) != node {
		t.Fatal("did not select TCP-capable agent")
	}
	node.fencing = false
	if scheduler.selectNode(app, nodes, nil, now) != nil {
		t.Fatal("selected unfenced node by default")
	}
	scheduler.AllowUnfencedNodes(true)
	if scheduler.selectNode(app, nodes, nil, now) != node {
		t.Fatal("availability mode did not allow unfenced node")
	}
	app.Domain = "example.com"
	node.routeSupport = true
	if scheduler.selectNode(app, nodes, nil, now) != nil {
		t.Fatal("public routes must still require self-fencing")
	}
}

func TestRejectInvalidTCPHealthConfiguration(t *testing.T) {
	store := testSchedulerStore(t)
	input := scheduledAppInput()
	input.HealthProtocol = "tcp"
	input.HealthPath = "/health"
	_, err := services.NewApps(store, schedulerSecrets(t)).Create(t.Context(), input)
	if !errors.Is(err, models.ErrInvalidApp) {
		t.Fatalf("TCP probe accepted an HTTP path: %v", err)
	}
}
