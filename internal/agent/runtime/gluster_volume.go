package runtime

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/victorgomez09/vira-infra/internal/agent/gluster"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

var sharedVolumeIdentifier = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)

func (d *DockerRuntime) prepareGlusterVolume(appID string, volume *pb.VolumeMount) (string, error) {
	if d.allowLocalStorage {
		return prepareGlusterVolumeWithMode(d.sharedStorageRoot, appID, volume, "", true)
	}
	mountInfo, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return "", fmt.Errorf("read mount table: %w", err)
	}
	return prepareGlusterVolumeWithMode(d.sharedStorageRoot, appID, volume, string(mountInfo), false)
}

func prepareGlusterVolume(root, appID string, volume *pb.VolumeMount, mountInfo string) (string, error) {
	return prepareGlusterVolumeWithMode(root, appID, volume, mountInfo, false)
}

func prepareGlusterVolumeWithMode(root, appID string, volume *pb.VolumeMount, mountInfo string, allowLocal bool) (string, error) {
	if volume == nil || !sharedVolumeIdentifier.MatchString(appID) ||
		!sharedVolumeIdentifier.MatchString(volume.VolumeName) || !validContainerMountPath(volume.ContainerPath) {
		return "", fmt.Errorf("invalid Gluster volume mount")
	}
	if !filepath.IsAbs(root) {
		return "", fmt.Errorf("shared storage root %q must be an absolute path", root)
	}
	root, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve shared storage root: %w", err)
	}
	if allowLocal {
		if err := os.MkdirAll(root, 0755); err != nil {
			return "", fmt.Errorf("create shared storage root %q: %w", root, err)
		}
	}
	info, err := os.Lstat(root)
	if err != nil {
		return "", fmt.Errorf("inspect shared storage root %q: %w", root, err)
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("shared storage root %q must be a non-symlink directory", root)
	}
	if !allowLocal && !gluster.IsMounted(mountInfo, root) {
		return "", fmt.Errorf("shared storage root %q is not a mounted GlusterFS filesystem", root)
	}

	appDir := filepath.Join(root, appID)
	if err := ensureSharedDirectory(appDir); err != nil {
		return "", fmt.Errorf("prepare shared storage for app %q: %w", appID, err)
	}
	volumeDir := filepath.Join(appDir, volume.VolumeName)
	if err := ensureSharedDirectory(volumeDir); err != nil {
		return "", fmt.Errorf("prepare Gluster volume %q for app %q: %w", volume.VolumeName, appID, err)
	}
	return volumeDir, nil
}

func validContainerMountPath(value string) bool {
	return strings.HasPrefix(value, "/") && value != "/" && path.Clean(value) == value &&
		!strings.ContainsAny(value, ":\x00\r\n")
}

func ensureSharedDirectory(path string) error {
	if err := os.Mkdir(path, 0755); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%q must be a non-symlink directory", path)
	}
	return nil
}
