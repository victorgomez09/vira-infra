//go:build linux

package gluster

import (
	"net/netip"
	"strings"
	"testing"
)

func TestValidateReplicaSet(t *testing.T) {
	const valid = `<cliOutput><opRet>0</opRet><volInfo><volumes><volume>
<name>data</name><typeStr>Replicate</typeStr><brickCount>3</brickCount><replicaCount>3</replicaCount><arbiterCount>0</arbiterCount>
<bricks><brick><name>10.245.0.1:/data</name><hostUuid>one</hostUuid></brick>
<brick><name>10.245.0.2:/data</name><hostUuid>two</hostUuid></brick>
<brick><name>10.245.0.3:/data</name><hostUuid>three</hostUuid></brick></bricks>
</volume></volumes></volInfo></cliOutput>`
	pool := netip.MustParsePrefix("10.245.0.0/16")
	if err := validateReplicaSet("data", pool, []byte(valid)); err != nil {
		t.Fatal(err)
	}
	for _, invalid := range []string{
		strings.Replace(valid, "<replicaCount>3", "<replicaCount>2", 1),
		strings.Replace(valid, "10.245.0.3", "192.0.2.3", 1),
		strings.Replace(valid, "<hostUuid>three", "<hostUuid>two", 1),
		strings.Replace(valid, "10.245.0.3", "10.245.0.2", 1),
		strings.Replace(valid, "10.245.0.3:/data", "10.245.0.3:/data/../bad", 1),
	} {
		if err := validateReplicaSet("data", pool, []byte(invalid)); err == nil {
			t.Errorf("accepted unsafe replica configuration: %s", invalid)
		}
	}
}
