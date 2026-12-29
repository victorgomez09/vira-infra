package build

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestRunBuildStepsAndFailure(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	t.Setenv("TMPDIR", dir)
	t.Setenv("JOIN_TOKEN", "should-not-reach-child")
	for _, name := range []string{"git", "nixpacks", "docker"} {
		script := "#!/bin/sh\nprintf '%s %s\\n' '" + name + "' \"$*\" >> \"$HOME/commands\"\n" +
			"if [ -n \"$JOIN_TOKEN\" ]; then exit 9; fi\n"
		if name == "git" {
			script += "if [ \"$1\" = clone ]; then for last do :; done; /bin/mkdir -p \"$last/backend\"; fi\n"
		}
		if err := os.WriteFile(filepath.Join(dir, name), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}

	}
	job := &pb.BuildAssignment{Repository: "https://example.com/repo", Revision: "0123456789012345678901234567890123456789", Image: "registry.example.com/app:build"}
	if err := Run(context.Background(), job); err != nil {
		t.Fatal(err)
	}

	commands, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(commands)), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "git clone ") || !strings.Contains(lines[1], "checkout --detach "+job.Revision) ||
		!strings.Contains(lines[2], "nixpacks build ") || lines[3] != "docker push "+job.Image {
		t.Fatalf("unexpected commands: %q", commands)
	}
	if err := os.WriteFile(filepath.Join(dir, "nixpacks"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "commands"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := Run(context.Background(), job); err == nil {
		t.Fatal("expected build failure")
	}
	commands, err = os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(commands), "docker push") {
		t.Fatalf("pushed after build failure: %s", commands)
	}
}

func TestCancelledBuildStopsSubprocess(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	t.Setenv("HOME", dir)
	script := "#!/bin/sh\nwhile :; do :; done\n"
	if err := os.WriteFile(filepath.Join(dir, "git"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	started := time.Now()
	if err := Run(ctx, &pb.BuildAssignment{Repository: "https://example.com/repo"}); err == nil {
		t.Fatal("expected cancelled build to fail")
	}
	if time.Since(started) > 3*time.Second {
		t.Fatal("cancelled subprocess did not stop promptly")
	}
}

func TestNixpacksRegistryIntegration(t *testing.T) {
	if os.Getenv("VIRA_TEST_BUILD_IMAGE") == "" {
		t.Skip("set VIRA_TEST_BUILD_IMAGE to run the real Nixpacks integration")
	}
	repository := os.Getenv("VIRA_TEST_BUILD_REPOSITORY")
	revision := os.Getenv("VIRA_TEST_BUILD_REVISION")
	if repository == "" || revision == "" {
		t.Fatal("VIRA_TEST_BUILD_REPOSITORY and VIRA_TEST_BUILD_REVISION are required")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	if err := Run(ctx, &pb.BuildAssignment{
		Repository: repository, Revision: revision, Image: os.Getenv("VIRA_TEST_BUILD_IMAGE"),
	}); err != nil {
		t.Fatal(err)
	}
}
