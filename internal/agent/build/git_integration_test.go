package build

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestRealGitBranchSelection(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("git unavailable")
	}
	dir := t.TempDir()
	repo := filepath.Join(dir, "repository")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	gitRun := func(args ...string) {
		t.Helper()
		cmd := exec.Command(git, args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, output)
		}
	}
	gitRun("init", "-b", "stable", repo)
	gitRun("-C", repo, "config", "user.email", "test@example.invalid")
	gitRun("-C", repo, "config", "user.name", "Test")
	if err := os.Mkdir(filepath.Join(repo, "backend"), 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(repo, "backend", "marker")
	if err := os.WriteFile(marker, []byte("stable"), 0600); err != nil {
		t.Fatal(err)
	}
	gitRun("-C", repo, "add", ".")
	gitRun("-C", repo, "commit", "-m", "stable")
	gitRun("-C", repo, "checkout", "-b", "feature/api")
	if err := os.WriteFile(marker, []byte("feature"), 0600); err != nil {
		t.Fatal(err)
	}
	gitRun("-C", repo, "commit", "-am", "feature")
	gitRun("-C", repo, "checkout", "stable")
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	scripts := map[string]string{
		"git":      "#!/bin/sh\nif [ \"$1\" = clone ]; then for last do :; done; GIT_ALLOW_PROTOCOL=file exec " + git + " clone --no-checkout --no-recurse-submodules -- \"$HOME/repository\" \"$last\"; fi\nexec " + git + " \"$@\"\n",
		"nixpacks": "#!/bin/sh\n/bin/cat \"$2/marker\" > \"$HOME/result\"\n",
		"docker":   "#!/bin/sh\nexit 0\n",
	}
	for name, script := range scripts {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", dir)
	for _, tc := range []struct{ branch, want string }{{"", "stable"}, {"feature/api", "feature"}} {
		job := &pb.BuildAssignment{Repository: "https://example.com/repo", Branch: tc.branch, Path: "backend", Image: "example.com/app:test"}
		if err := Run(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(dir, "result"))
		if err != nil || strings.TrimSpace(string(data)) != tc.want {
			t.Fatalf("branch %q: got %q, %v", tc.branch, data, err)
		}
	}
	if err := Run(t.Context(), &pb.BuildAssignment{Repository: "https://example.com/repo", Branch: "missing", Path: "backend"}); err == nil {
		t.Fatal("missing branch succeeded")
	}
}
