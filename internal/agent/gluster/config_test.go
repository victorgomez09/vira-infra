//go:build linux

package gluster

import (
	"strings"
	"testing"
)

func TestVerifyDaemonConfig(t *testing.T) {
	const valid = `volume management
    type mgmt/glusterd
    option working-directory /var/lib/glusterd
    option transport-type socket
    option transport.socket.listen-port 24007
    option transport.address-family inet
    option base-port 49152
    option max-port 49215
end-volume`
	if err := VerifyDaemonConfig(strings.NewReader(valid)); err != nil {
		t.Fatal(err)
	}

	for _, invalid := range []string{
		strings.Replace(valid, "option max-port 49215", "option max-port 60999", 1),
		strings.Replace(valid, "option base-port 49152", "# option base-port 49152", 1),
		strings.Replace(valid, "option transport.address-family inet", "option transport.address-family inet6", 1),
		strings.Replace(valid, "end-volume", "option transport.rdma.listen-port 24008\nend-volume", 1),
		valid + "\ninclude /tmp/other.vol",
	} {
		if err := VerifyDaemonConfig(strings.NewReader(invalid)); err == nil {
			t.Errorf("accepted unsafe config: %s", invalid)
		}
	}
}
