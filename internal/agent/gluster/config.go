//go:build linux

package gluster

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strings"
)

// VerifyDaemonConfig requires the daemon's configured ports to match the firewall.
func VerifyDaemonConfig(input io.Reader) error {
	required := map[string]string{
		"transport-type":               "socket",
		"transport.socket.listen-port": "24007",
		"transport.address-family":     "inet",
		"base-port":                    "49152",
		"max-port":                     "49215",
	}

	seen := make(map[string]bool)
	inVolume, sawVolume, sawType := false, false, false
	scanner := bufio.NewScanner(input)
	for scanner.Scan() {
		line, _, _ := strings.Cut(scanner.Text(), "#")
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		switch fields[0] {
		case "volume":
			if inVolume || sawVolume || len(fields) != 2 {
				return errors.New("invalid Gluster management volume")
			}
			inVolume, sawVolume = true, true
		case "end-volume":
			if !inVolume || len(fields) != 1 {
				return errors.New("invalid end of Gluster management volume")
			}
			inVolume = false
		case "type":
			if !inVolume || sawType || len(fields) != 2 || fields[1] != "mgmt/glusterd" {
				return errors.New("invalid Gluster management type")
			}
			sawType = true
		case "option":
			if !inVolume || len(fields) != 3 {
				return errors.New("invalid Gluster management option")
			}
			name, value := fields[1], fields[2]
			if strings.HasPrefix(name, "transport.rdma.") {
				return errors.New("Gluster RDMA transport is not supported")
			}
			if expected, ok := required[name]; ok {
				if seen[name] || value != expected {
					return fmt.Errorf("Gluster option %s must be set exactly once to %s", name, expected)
				}
				seen[name] = true
			}
		default:
			return fmt.Errorf("unsupported Gluster configuration directive %q", fields[0])
		}
	}
	if err := scanner.Err(); err != nil {
		return err
	}
	if !sawVolume || inVolume || !sawType {
		return errors.New("incomplete Gluster management configuration")
	}
	for name := range required {
		if !seen[name] {
			return fmt.Errorf("required Gluster option %s is missing", name)
		}
	}
	return nil
}
