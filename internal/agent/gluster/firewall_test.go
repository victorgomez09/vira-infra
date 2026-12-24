//go:build linux

package gluster

import (
	"context"
	"strings"
	"testing"
)

func TestProtectRejectsInvalidPools(t *testing.T) {
	for _, pool := range []string{"", "0.0.0.0/16", "10.1.1.0/16", "10.1.0.0/24", "fd00::/16"} {
		if err := Protect(context.Background(), pool); err == nil {
			t.Errorf("accepted invalid node pool %q", pool)
		}
	}
}

func TestValidateChainRejectsUnexpectedRules(t *testing.T) {
	rules := [][]string{{"-i", "lo", "-j", "RETURN"}, {"-p", "tcp", "-j", "DROP"}, {"-j", "RETURN"}}
	valid := "-N VIRA_GLUSTER_IN\n-A VIRA_GLUSTER_IN -i lo -j RETURN\n-A VIRA_GLUSTER_IN -p tcp -j DROP\n-A VIRA_GLUSTER_IN -j RETURN\n"
	if err := validateChain(inChain, rules, valid); err != nil {
		t.Fatal(err)
	}
	for _, output := range []string{
		strings.Replace(valid, "-p tcp -j DROP", "-p tcp -j ACCEPT", 1),
		strings.Replace(valid, "-A VIRA_GLUSTER_IN -p tcp -j DROP\n", "", 1),
		strings.Replace(valid, "-A VIRA_GLUSTER_IN -p tcp -j DROP\n", "-A VIRA_GLUSTER_IN -j RETURN\n-A VIRA_GLUSTER_IN -p tcp -j DROP\n", 1),
	} {
		if err := validateChain(inChain, rules, output); err == nil {
			t.Errorf("accepted unexpected rules: %s", output)
		}
	}
}
