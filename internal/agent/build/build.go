package build

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/victorgomez09/vira-infra/internal/buildsource"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func Run(ctx context.Context, job *pb.BuildAssignment) error {
	if err := buildsource.Validate(job.Revision, job.Branch, job.Path); err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "vira-build-")
	if err != nil {
		return fmt.Errorf("create build directory: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			fmt.Fprintf(os.Stderr, "remove build directory %s: %v\n", dir, err)
		}
	}()
	source := filepath.Join(dir, "source")
	if err := runCommand(ctx, "git", "clone", "--no-checkout", "--no-recurse-submodules", "--", job.Repository, source); err != nil {
		return err
	}
	revision := job.Revision
	if job.Branch != "" {
		revision = "refs/remotes/origin/" + job.Branch
	} else if revision == "" {
		revision = "HEAD"
	}
	if err := runCommand(ctx, "git", "-C", source, "checkout", "--detach", revision); err != nil {
		return err
	}
	buildDir, err := buildDirectory(source, job.Path)
	if err != nil {
		return err
	}
	if err := runCommand(ctx, "nixpacks", "build", buildDir, "--name", job.Image); err != nil {
		return err
	}
	return runCommand(ctx, "docker", "push", job.Image)
}

func buildDirectory(source, dir string) (string, error) {
	root, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", fmt.Errorf("resolve repository: %w", err)
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root, dir))
	if err != nil {
		return "", fmt.Errorf("resolve build path: %w", err)
	}
	relative, err := filepath.Rel(root, target)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
		relative == ".git" || strings.HasPrefix(relative, ".git"+string(filepath.Separator)) {
		return "", errors.New("build path must be a directory inside the repository")
	}
	info, err := os.Stat(target)
	if err != nil {
		return "", fmt.Errorf("inspect build path: %w", err)
	}
	if !info.IsDir() {
		return "", errors.New("build path is not a directory")
	}
	return target, nil
}

func runCommand(ctx context.Context, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = buildEnv()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		return nil
	}
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", name, err)
	}
	return nil
}

func buildEnv() []string {
	env := []string{"GIT_TERMINAL_PROMPT=0", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_ALLOW_PROTOCOL=https", "GIT_LFS_SKIP_SMUDGE=1"}
	for _, key := range []string{"PATH", "HOME", "TMPDIR", "DOCKER_CONFIG", "DOCKER_HOST", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH"} {
		if value, ok := os.LookupEnv(key); ok {
			env = append(env, key+"="+value)
		}
	}
	return env
}
