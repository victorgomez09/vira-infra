package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/agent/gluster"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestPrepareGlusterVolumeRequiresMountedGlusterAndIsolatesByApp(t *testing.T) {
	root := t.TempDir()
	mountInfo := glusterMountInfo(root, "fuse.glusterfs")
	mount := &pb.VolumeMount{VolumeName: "uploads", ContainerPath: "/srv/uploads"}

	got, err := prepareGlusterVolume(root, "app-1", mount, mountInfo)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "app-1", "uploads")
	if got != want {
		t.Fatalf("volume path = %q, want %q", got, want)
	}
	if _, err := os.Stat(got); err != nil {
		t.Fatalf("volume directory was not prepared: %v", err)
	}
	if other, err := prepareGlusterVolume(root, "app-2", mount, mountInfo); err != nil || other == got {
		t.Fatalf("different apps must receive isolated paths: %q, %v", other, err)
	}
}

func TestPrepareGlusterVolumeRejectsInvalidOrUnsafeMounts(t *testing.T) {
	root := t.TempDir()
	mount := &pb.VolumeMount{VolumeName: "uploads", ContainerPath: "/srv/uploads"}
	for _, tc := range []struct {
		name      string
		appID     string
		volume    *pb.VolumeMount
		mountInfo string
	}{
		{name: "not mounted", appID: "app-1", volume: mount, mountInfo: glusterMountInfo(root, "ext4")},
		{name: "app traversal", appID: "../app", volume: mount, mountInfo: glusterMountInfo(root, "fuse.glusterfs")},
		{name: "volume traversal", appID: "app-1", volume: &pb.VolumeMount{VolumeName: "../data"}, mountInfo: glusterMountInfo(root, "fuse.glusterfs")},
		{name: "invalid container path", appID: "app-1", volume: &pb.VolumeMount{VolumeName: "uploads", ContainerPath: "/srv/../data"}, mountInfo: glusterMountInfo(root, "fuse.glusterfs")},
		{name: "nil mount", appID: "app-1", mountInfo: glusterMountInfo(root, "fuse.glusterfs")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := prepareGlusterVolume(root, tc.appID, tc.volume, tc.mountInfo); err == nil {
				t.Fatal("expected invalid volume mount to be rejected")
			}
		})
	}
}

func TestPrepareGlusterVolumeRejectsSymlinkedAppDirectory(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(root, "app-1")); err != nil {
		t.Fatal(err)
	}
	_, err := prepareGlusterVolume(root, "app-1", &pb.VolumeMount{
		VolumeName: "uploads", ContainerPath: "/srv/uploads",
	}, glusterMountInfo(root, "fuse.glusterfs"))
	if err == nil || !strings.Contains(err.Error(), "non-symlink directory") {
		t.Fatalf("expected symlinked app directory to be rejected, got %v", err)
	}
}

func TestIsGlusterMountUnescapesMountPoint(t *testing.T) {
	mountInfo := "36 25 0:32 / /srv/shared\\040data rw,relatime - fuse.glusterfs server:/vol rw"
	if !gluster.IsMounted(mountInfo, "/srv/shared data") {
		t.Fatal("escaped GlusterFS mountpoint was not recognized")
	}
}

func TestPrepareLocalSharedStorageCreatesDirectories(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shared")
	dir, err := prepareGlusterVolumeWithMode(root, "app-1", &pb.VolumeMount{
		VolumeName: "demo-data", ContainerPath: "/data",
	}, "", true)
	if err != nil {
		t.Fatalf("local shared storage failed: %v", err)
	}
	if dir != filepath.Join(root, "app-1", "demo-data") {
		t.Fatalf("unexpected volume dir: %s", dir)
	}
}

func glusterMountInfo(root, filesystem string) string {
	return "36 25 0:32 / " + root + " rw,relatime - " + filesystem + " server:/vol rw"
}
