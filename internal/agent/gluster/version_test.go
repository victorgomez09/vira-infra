//go:build linux

package gluster

import "testing"

func TestVerifyDaemonVersion(t *testing.T) {
	if err := VerifyDaemonVersion("glusterfs 10.3\ncopyright\n"); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"glusterfs 9.6", "glusterfs 11.0", "glusterfs 10", "unknown 10.3", "glusterfs 10.3x"} {
		if err := VerifyDaemonVersion(version); err == nil {
			t.Errorf("accepted unsupported version %q", version)
		}
	}
}
