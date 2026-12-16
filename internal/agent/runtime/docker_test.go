package runtime

import (
	"context"
	"math"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestCPUUsagePercentUsesIntervalDeltas(t *testing.T) {
	previous := container.CPUStats{
		CPUUsage:    container.CPUUsage{TotalUsage: 1_000},
		SystemUsage: 10_000,
	}
	current := container.CPUStats{
		CPUUsage:    container.CPUUsage{TotalUsage: 1_250},
		SystemUsage: 11_000,
		OnlineCPUs:  4,
	}
	got, err := cpuUsagePercent(previous, current)
	if err != nil || math.Abs(got-100) > 0.001 {
		t.Fatalf("want 100%% of one core, got %v, %v", got, err)
	}
	current.OnlineCPUs = 0
	current.CPUUsage.PercpuUsage = []uint64{1, 1, 1, 1}
	got, err = cpuUsagePercent(previous, current)
	if err != nil || math.Abs(got-100) > 0.001 {
		t.Fatalf("per-CPU fallback: want 100%%, got %v, %v", got, err)
	}
}

func TestCPUUsagePercentRejectsInvalidSamples(t *testing.T) {
	previous := container.CPUStats{CPUUsage: container.CPUUsage{TotalUsage: 100}, SystemUsage: 1_000}
	tests := []container.CPUStats{
		{CPUUsage: container.CPUUsage{TotalUsage: 101}, SystemUsage: 1_000, OnlineCPUs: 2},
		{CPUUsage: container.CPUUsage{TotalUsage: 99}, SystemUsage: 1_100, OnlineCPUs: 2},
		{CPUUsage: container.CPUUsage{TotalUsage: 101}, SystemUsage: 1_100},
	}
	for _, current := range tests {
		if _, err := cpuUsagePercent(previous, current); err == nil {
			t.Fatalf("invalid CPU sample accepted: %+v", current)
		}
	}
}

func TestNewDockerRuntime(t *testing.T) {
	rt, err := NewDockerRuntime()
	if err != nil {
		t.Fatalf("failed to create Docker runtime: %v", err)
	}
	if rt == nil {
		t.Fatalf("expected non-nil Docker runtime")
	}

	if err := rt.EnsureImage(context.Background(), "nginx:alpine"); err != nil {
		t.Fatalf("failed to ensure image: %v", err)
	}

	placement := &pb.Placement{
		AppId:       "test-app",
		PlacementId: "test-placement",
		Spec: &pb.PlacementSpec{
			ConfigVersion: 1,
			Image:         "nginx:alpine",
			InternalPort:  80,
			CpuMillicores: 100,
			MemoryBytes:   64 * 1024 * 1024,
		},
	}
	var secretsMount []secrets.VolumeBinding
	containerID, containerPort, err := rt.RunContainer(context.Background(), placement, secretsMount)
	if err != nil {
		t.Fatalf("failed to run container: %v", err)
	}
	t.Cleanup(func() { _ = rt.StopAndRemoveContainer(context.Background(), containerID) })
	if containerPort == 0 {
		t.Fatalf("expected a published host port")
	}
	t.Logf("Started container ID: %s on port: %d", containerID, containerPort)

	var containers []ManagedContainer
	if containers, err = rt.ListManaged(context.Background()); err != nil {
		t.Fatalf("failed to list managed containers: %v", err)
	}
	if len(containers) == 0 {
		t.Fatalf("expected at least one managed container")
	}

	for _, container := range containers {
		t.Logf("Managed container ID: %s", container.ContainerID)
	}
}
