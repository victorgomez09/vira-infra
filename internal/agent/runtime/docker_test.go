package runtime

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestEnsureImageUsesDockerCredentialsForPrivateRegistry(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("PRIVATE_REGISTRY", "registry.example.com")
	script := "#!/bin/sh\nprintf '%s' \"$*\" > \"$HOME/pull\"\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"image not found"}`))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if err := rt.EnsureImage(t.Context(), "registry.example.com/project/app:version"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "pull"))
	if err != nil || string(data) != "pull registry.example.com/project/app:version" {
		t.Fatalf("private image pull: %q, %v", data, err)
	}
}

func TestListManagedSelectsServicePortByProtocol(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[{"Id":"test","State":"running","Labels":{"paas.managed":"true","paas.service.port":"53","paas.service.protocol":"udp"},
			"Ports":[{"PrivatePort":8080,"Type":"tcp"},{"PrivatePort":53,"PublicPort":40001,"Type":"udp"}]}]`))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	containers, err := rt.ListManaged(t.Context())
	if err != nil || len(containers) != 1 || containers[0].HostPort != 40001 {
		t.Fatalf("service port selection: %+v, %v", containers, err)
	}
}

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

func TestMemoryWorkingSetExcludesInactiveFileCache(t *testing.T) {
	for _, tc := range []struct {
		stats container.MemoryStats
		want  uint64
	}{
		{container.MemoryStats{Usage: 100, Stats: map[string]uint64{"total_inactive_file": 30}}, 70},
		{container.MemoryStats{Usage: 100, Stats: map[string]uint64{"inactive_file": 40}}, 60},
		{container.MemoryStats{Usage: 100}, 100},
		{container.MemoryStats{Usage: 100, Stats: map[string]uint64{"inactive_file": 120}}, 0},
	} {
		if got := memoryWorkingSet(tc.stats); got != tc.want {
			t.Errorf("working set: got %d, want %d", got, tc.want)
		}
	}
}

func TestContainerStatsRejectsMissingMemorySample(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"cpu_stats":{},"memory_stats":{}}`))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if _, _, _, err := rt.GetContainerStats(t.Context(), "container"); err == nil {
		t.Fatal("missing memory usage was accepted")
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
