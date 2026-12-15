package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadNodeIDPersistsIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "data")
	first, err := loadNodeID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if first == "" {
		t.Fatal("expected a node ID")
	}
	data, err := os.ReadFile(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != first {
		t.Fatalf("stored node ID %q differs from %q", data, first)
	}
	info, err := os.Stat(filepath.Join(dir, "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm()&0077 != 0 {
		t.Fatalf("node ID permissions are too permissive: %o", info.Mode().Perm())
	}
	second, err := loadNodeID(dir)
	if err != nil {
		t.Fatal(err)
	}
	if second != first {
		t.Fatalf("node ID changed from %q to %q", first, second)
	}
}

func TestLoadNodeIDReportsFilesystemErrors(t *testing.T) {
	t.Run("data directory cannot be created", func(t *testing.T) {
		parent := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(parent, nil, 0600); err != nil {
			t.Fatal(err)
		}
		_, err := loadNodeID(filepath.Join(parent, "data"))
		if err == nil || !strings.Contains(err.Error(), "create data directory") {
			t.Fatalf("expected directory creation error, got %v", err)
		}
	})
	t.Run("node identity cannot be read", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, "node_id"), 0700); err != nil {
			t.Fatal(err)
		}
		_, err := loadNodeID(dir)
		if err == nil || !strings.Contains(err.Error(), "read node identity") {
			t.Fatalf("expected node identity read error, got %v", err)
		}
	})
}
