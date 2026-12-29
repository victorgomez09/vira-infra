package build

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestRunBranchAndBuildPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	for _, name := range []string{"git", "nixpacks", "docker"} {
		script := "#!/bin/sh\nprintf '%s %s\\n' '" + name + "' \"$*\" >> \"$HOME/commands\"\n"
		if name == "git" {
			script += "if [ \"$1\" = clone ]; then for last do :; done; /bin/mkdir -p \"$last/backend\"; fi\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name, branch, path, checkout, buildPath string
	}{
		{"default branch and root", "", "", "HEAD", "/source"},
		{"named branch and subdirectory", "feature/api", "backend", "refs/remotes/origin/feature/api", "/source/backend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(filepath.Join(dir, "commands"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			job := &pb.BuildAssignment{Repository: "https://example.com/repo", Branch: tc.branch, Path: tc.path, Image: "registry.example.com/app:build"}
			if err := Run(t.Context(), job); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 4 || !strings.HasSuffix(lines[1], "checkout --detach "+tc.checkout) ||
				!strings.Contains(lines[2], tc.buildPath+" --name "+job.Image) {
				t.Fatalf("unexpected commands: %s", data)
			}
		})
	}
}

func TestBuildDirectoryRejectsEscapingSymlink(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "external")); err != nil {
		t.Fatal(err)
	}
	if _, err := buildDirectory(root, "external"); err == nil {
		t.Fatal("accepted directory outside the repository")
	}
	if _, err := buildDirectory(root, "missing"); err == nil {
		t.Fatal("accepted nonexistent directory")
	}
	if err := os.WriteFile(filepath.Join(root, "file"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := buildDirectory(root, "file"); err == nil {
		t.Fatal("accepted file as build directory")
	}
}
