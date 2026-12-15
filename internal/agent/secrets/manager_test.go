package secrets

import (
	"testing"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestManager(t *testing.T) {
	dir := t.TempDir()
	manager, err := NewManager(dir)
	if err != nil {
		t.Fatalf("failed to create manager: %v", err)
	}

	placementId := "test-placement"
	version := uint32(1)
	files := []*pb.SecretFile{
		{
			Filename:  "secret.txt",
			Content:   []byte("secret-content"),
			MountPath: "/mnt/secret.txt",
		},
	}

	volumes, err := manager.Prepare(placementId, version, files)
	if err != nil {
		t.Fatalf("failed to prepare secrets: %v", err)
	}
	if len(volumes) != 1 {
		t.Fatalf("expected 1 volume, got %d", len(volumes))
	}

	err = manager.CleanupOldVersions(placementId, version)
	if err != nil {
		t.Fatalf("failed to cleanup old versions: %v", err)
	}

	err = manager.CleanupAll(placementId)
	if err != nil {
		t.Fatalf("failed to cleanup all: %v", err)
	}
}
