package gluster

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
)

func TestEnsureMountNoOpWhenEmpty(t *testing.T) {
	called := false
	err := ensureMount(t.Context(), "", "/var/lib/paas/shared-storage", "", mountDeps{
		readMountInfo: func() (string, error) { called = true; return "", nil },
		runMount:      func(context.Context, ...string) error { called = true; return nil },
	})
	if err != nil || called {
		t.Fatalf("expected no-op for empty source, got err=%v called=%t", err, called)
	}
}

func TestEnsureMountSkipsWhenAlreadyMounted(t *testing.T) {
	root := t.TempDir()
	mountCalled := false
	err := ensureMount(t.Context(), "10.0.0.1:/gv0", root, "", mountDeps{
		readMountInfo: func() (string, error) {
			return "12 1 0:42 / " + root + " rw - fuse.glusterfs 10.0.0.1:/gv0 rw\n", nil
		},
		runMount: func(context.Context, ...string) error { mountCalled = true; return nil },
	})
	if err != nil || mountCalled {
		t.Fatalf("expected existing mount to be reused, got err=%v mountCalled=%t", err, mountCalled)
	}
}

func TestEnsureMountCreatesDirAndMounts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "shared")
	mounted := false
	var gotArgs []string
	err := ensureMount(t.Context(), "10.0.0.1:/gv0", root, "10.0.0.2:10.0.0.3", mountDeps{
		readMountInfo: func() (string, error) {
			if !mounted {
				return "", nil
			}
			return "12 1 0:42 / " + root + " rw - fuse.glusterfs 10.0.0.1:/gv0 rw\n", nil
		},
		runMount: func(_ context.Context, args ...string) error {
			gotArgs = args
			mounted = true
			return nil
		},
	})
	if err != nil {
		t.Fatalf("ensureMount failed: %v", err)
	}
	want := []string{"-t", "glusterfs", "-o", "backup-volfile-servers=10.0.0.2:10.0.0.3", "10.0.0.1:/gv0", root}
	if !slices.Equal(gotArgs, want) {
		t.Fatalf("mount args=%v, want %v", gotArgs, want)
	}
}

func TestEnsureMountRejectsInvalidSource(t *testing.T) {
	for _, src := range []string{"invalid", "-o:/gv0", "10.0.0.1:/gv0;rm", "/local/path"} {
		if err := ensureMount(t.Context(), src, t.TempDir(), "", defaultMountDeps); err == nil {
			t.Fatalf("expected error for invalid source %q", src)
		}
	}
}
