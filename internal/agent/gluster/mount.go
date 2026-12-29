package gluster

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var validGlusterSource = regexp.MustCompile(`^[A-Za-z0-9._-]+:/[A-Za-z0-9._-]+$`)
var validBackupServers = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

type mountDeps struct {
	readMountInfo func() (string, error)
	runMount      func(ctx context.Context, args ...string) error
}

var defaultMountDeps = mountDeps{
	readMountInfo: func() (string, error) {
		data, err := os.ReadFile("/proc/self/mountinfo")
		if err != nil {
			return "", fmt.Errorf("read mount table: %w", err)
		}
		return string(data), nil
	},
	runMount: func(ctx context.Context, args ...string) error {
		cmd := exec.CommandContext(ctx, "mount", args...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			msg := strings.TrimSpace(string(out))
			if msg != "" {
				return fmt.Errorf("%w: %s", err, msg)
			}
			return err
		}
		return nil
	},
}

// EnsureMount mounts a GlusterFS volume at root on agent startup if source is configured
// and root is not already mounted with fuse.glusterfs or glusterfs.
func EnsureMount(ctx context.Context, source, root, backupServers string) error {
	return ensureMount(ctx, source, root, backupServers, defaultMountDeps)
}

func ensureMount(ctx context.Context, source, root, backupServers string, deps mountDeps) error {
	source = strings.TrimSpace(source)
	if source == "" {
		return nil
	}
	if !validGlusterSource.MatchString(source) || strings.HasPrefix(source, "-") {
		return fmt.Errorf("invalid GLUSTER_SOURCE %q: expected <host>:/<volume>", source)
	}
	backupServers = strings.TrimSpace(backupServers)
	if backupServers != "" && (!validBackupServers.MatchString(backupServers) || strings.HasPrefix(backupServers, "-")) {
		return fmt.Errorf("invalid GLUSTER_BACKUP_SERVERS %q", backupServers)
	}
	if !filepath.IsAbs(root) {
		return fmt.Errorf("shared storage root %q must be an absolute path", root)
	}
	root = filepath.Clean(root)

	mountInfo, err := deps.readMountInfo()
	if err != nil {
		return err
	}
	if IsMounted(mountInfo, root) {
		return nil
	}

	if err := os.MkdirAll(root, 0755); err != nil {
		return fmt.Errorf("create shared storage root %q: %w", root, err)
	}
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("inspect shared storage root %q: %w", root, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("shared storage root %q must be a non-symlink directory", root)
	}

	args := []string{"-t", "glusterfs"}
	if backupServers != "" {
		args = append(args, "-o", "backup-volfile-servers="+backupServers)
	}
	args = append(args, source, root)
	if err := deps.runMount(ctx, args...); err != nil {
		return fmt.Errorf("mount glusterfs: %w", err)
	}

	mountInfo, err = deps.readMountInfo()
	if err != nil {
		return err
	}
	if !IsMounted(mountInfo, root) {
		return fmt.Errorf("mount completed but %q is not reported as GlusterFS", root)
	}
	return nil
}

// IsMounted reports whether root appears in /proc/self/mountinfo as fuse.glusterfs or glusterfs.
func IsMounted(mountInfo, root string) bool {
	for _, line := range strings.Split(mountInfo, "\n") {
		fields := strings.Fields(line)
		separator := -1
		for i, field := range fields {
			if field == "-" {
				separator = i
				break
			}
		}
		if len(fields) < 6 || separator < 0 || separator+1 >= len(fields) {
			continue
		}
		mountpoint := unescapeMountInfoPath(fields[4])
		filesystem := fields[separator+1]
		if mountpoint == root && (filesystem == "fuse.glusterfs" || filesystem == "glusterfs") {
			return true
		}
	}
	return false
}

func unescapeMountInfoPath(value string) string {
	return strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`).Replace(value)
}
