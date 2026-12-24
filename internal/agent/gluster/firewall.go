//go:build linux

package gluster

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
)

const (
	inChain  = "VIRA_GLUSTER_IN"
	outChain = "VIRA_GLUSTER_OUT"
	ports    = "2049,24007:24008,49152:49215"
)

type commandRunner func(context.Context, string, ...string) ([]byte, error)

// Protect restricts the reserved Gluster ports without changing unrelated rules.
// Gluster must not be started unless this function succeeds.
func Protect(ctx context.Context, nodePool string) error {
	prefix, err := netip.ParsePrefix(nodePool)
	if err != nil || !prefix.Addr().Is4() || !prefix.Addr().IsPrivate() ||
		prefix.Bits() != 16 || prefix != prefix.Masked() {
		return errors.New("Gluster node pool must be a canonical private IPv4 /16")
	}
	return protect(ctx, prefix, run)
}

func run(ctx context.Context, program string, args ...string) ([]byte, error) {
	output, err := exec.CommandContext(ctx, program, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", program, strings.Join(args, " "), err, strings.TrimSpace(string(output)))
	}
	return output, nil
}

func protect(ctx context.Context, pool netip.Prefix, runner commandRunner) error {
	for _, family := range []struct {
		program string
		ipv6    bool
	}{{"iptables", false}, {"ip6tables", true}} {
		for _, direction := range []struct {
			chain, builtin, iface, address string
		}{
			{inChain, "INPUT", "-i", "-s"},
			{outChain, "OUTPUT", "-o", "-d"},
		} {
			rules := [][]string{{direction.iface, "lo", "-j", "RETURN"}}
			if !family.ipv6 {
				rules = append(rules, []string{direction.address, pool.String(), direction.iface, "vira-wg0", "-j", "RETURN"})
			}
			for _, protocol := range []string{"tcp", "udp"} {
				for _, match := range []string{"--dports", "--sports"} {
					rules = append(rules, []string{"-p", protocol, "-m", protocol, "-m", "multiport", match, ports, "-j", "DROP"})
				}
			}
			rules = append(rules, []string{"-j", "RETURN"})
			if err := ensureChain(ctx, runner, family.program, direction.chain, direction.builtin, rules); err != nil {
				return err
			}
		}
	}
	return nil
}

func ensureChain(ctx context.Context, runner commandRunner, program, chain, builtin string, rules [][]string) error {
	args := []string{"-w", "5", "-t", "filter"}
	output, err := runner(ctx, program, append(args, "-S", chain)...)
	if err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 1 {
			return fmt.Errorf("inspect Gluster firewall chain: %w", err)
		}
		if _, err := runner(ctx, program, append(args, "-N", chain)...); err != nil {
			return err
		}
		for _, rule := range rules {
			command := append(append([]string{}, args...), "-A", chain)
			if _, err := runner(ctx, program, append(command, rule...)...); err != nil {
				return err
			}
		}
		output, err = runner(ctx, program, append(args, "-S", chain)...)
		if err != nil {
			return err
		}
	}
	if err := validateChain(chain, rules, string(output)); err != nil {
		return fmt.Errorf("%s %s: %w", program, chain, err)
	}
	output, err = runner(ctx, program, append(args, "-S", builtin)...)
	if err != nil {
		return err
	}
	jump := "-A " + builtin + " -j " + chain
	first, count := "", 0
	for line := range strings.SplitSeq(strings.TrimSpace(string(output)), "\n") {
		if !strings.HasPrefix(line, "-A "+builtin+" ") {
			continue
		}
		if first == "" {
			first = line
		}
		if line == jump {
			count++
		}
	}
	if count > 1 || (count == 1 && first != jump) {
		return fmt.Errorf("%s jump in %s is duplicated or not first", chain, builtin)
	}
	if count == 0 {
		_, err = runner(ctx, program, append(args, "-I", builtin, "1", "-j", chain)...)
	}
	return err
}

func validateChain(chain string, rules [][]string, output string) error {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) != len(rules)+1 || lines[0] != "-N "+chain {
		return errors.New("unexpected firewall chain contents")
	}
	for i, rule := range rules {
		expected := "-A " + chain + " " + strings.Join(rule, " ")
		if lines[i+1] != expected {
			return fmt.Errorf("unexpected firewall rule %d", i+1)
		}
	}
	return nil
}
