//go:build linux

package gluster

import (
	"errors"
	"strings"
)

func VerifyDaemonVersion(output string) error {
	line, _, _ := strings.Cut(output, "\n")
	fields := strings.Fields(line)
	if len(fields) != 2 || fields[0] != "glusterfs" {
		return errors.New("unrecognized Gluster version")
	}
	major, minor, ok := strings.Cut(fields[1], ".")
	if !ok || major != "10" || minor == "" {
		return errors.New("only GlusterFS 10 is supported by this firewall")
	}
	for _, c := range minor {
		if c < '0' || c > '9' {
			return errors.New("unrecognized Gluster version")
		}
	}
	return nil
}
