//go:build linux

package mesh

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"

	"golang.org/x/sys/unix"
)

func AcquireLock() (*os.File, error) {
	const path = "/run/lock/vira-infra-mesh.lock"
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open mesh lock: %w", err)
	}
	file := os.NewFile(uintptr(fd), path)
	var info unix.Stat_t
	if err := unix.Fstat(fd, &info); err != nil {
		file.Close()
		return nil, fmt.Errorf("inspect mesh lock: %w", err)
	}
	if info.Mode&unix.S_IFMT != unix.S_IFREG || info.Mode&0077 != 0 || info.Uid != uint32(os.Geteuid()) {
		file.Close()
		return nil, errors.New("mesh lock must be a private regular file owned by the agent user")
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, fmt.Errorf("another mesh agent may be running: %w", err)
	}
	return file, nil
}

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func checkRoutes(ctx context.Context, state validatedState) error {
	out, err := run(ctx, "ip", "-json", "-4", "route", "show", "table", "main")
	if err != nil {
		return err
	}
	var routes []struct {
		Dst string `json:"dst"`
		Dev string `json:"dev"`
	}
	if err := json.Unmarshal(out, &routes); err != nil {
		return fmt.Errorf("decode host routes: %w", err)
	}
	for _, route := range routes {
		if route.Dst == "" || route.Dst == "default" {
			continue
		}
		prefix, err := netip.ParsePrefix(route.Dst)
		if err != nil {
			ip, ipErr := netip.ParseAddr(route.Dst)
			if ipErr != nil || !ip.Is4() {
				return fmt.Errorf("invalid IPv4 route %q", route.Dst)
			}
			prefix = netip.PrefixFrom(ip, 32)
		}
		if (route.Dev == Interface && (prefix == state.nodePool || prefix == state.containerPool)) ||
			(route.Dev == Bridge && prefix == state.subnet) {
			continue
		}
		if prefix.Overlaps(state.nodePool) || prefix.Overlaps(state.containerPool) {
			return fmt.Errorf("host route %s on %s overlaps mesh pools", prefix, route.Dev)
		}
	}
	return nil
}

func inspectInterface(ctx context.Context) (bool, error) {
	interfaces, err := net.Interfaces()
	if err != nil {
		return false, fmt.Errorf("list interfaces: %w", err)
	}
	found := false
	for _, iface := range interfaces {
		if iface.Name == Interface {
			found = true
			break
		}
	}
	if !found {
		return false, nil
	}
	out, err := run(ctx, "ip", "-json", "-details", "link", "show", "dev", Interface)
	if err != nil {
		return false, err
	}
	var links []struct {
		Alias string `json:"ifalias"`
		Info  struct {
			Kind string `json:"info_kind"`
		} `json:"linkinfo"`
	}
	if err := json.Unmarshal(out, &links); err != nil {
		return false, fmt.Errorf("decode WireGuard interface: %w", err)
	}
	if len(links) != 1 || links[0].Alias != alias || links[0].Info.Kind != "wireguard" {
		return false, fmt.Errorf("interface %s is not owned by vira-infra", Interface)
	}
	return true, nil
}

func ensureInterface(ctx context.Context, ip netip.Addr) error {
	found, err := inspectInterface(ctx)
	if err != nil {
		return err
	}
	if !found {
		if _, err := run(ctx, "ip", "link", "add", "dev", Interface, "type", "wireguard"); err != nil {
			return err
		}
		if _, err := run(ctx, "ip", "link", "set", "dev", Interface, "alias", alias); err != nil {
			return err
		}
	}
	iface, err := net.InterfaceByName(Interface)
	if err != nil {
		return err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return fmt.Errorf("read WireGuard addresses: %w", err)
	}
	assigned := false
	for _, address := range addrs {
		prefix, err := netip.ParsePrefix(address.String())
		if err != nil {
			return fmt.Errorf("parse WireGuard address: %w", err)
		}
		if prefix.Addr().Is4() {
			if prefix.Addr() != ip || prefix.Bits() != 32 {
				return fmt.Errorf("unexpected address %s on %s", prefix, Interface)
			}
			assigned = true
		}
	}
	if !assigned {
		if _, err := run(ctx, "ip", "-4", "address", "add", ip.String()+"/32", "dev", Interface); err != nil {
			return err
		}
	}
	if _, err := run(ctx, "ip", "link", "set", "dev", Interface, "up"); err != nil {
		return err
	}
	return nil
}

func protectTraffic(ctx context.Context, state validatedState) error {
	last := state.subnet.Addr().As4()
	last[3] = 255
	localRange := state.subnet.Addr().String() + "-" + netip.AddrFrom4(last).String()
	nodeRange := state.nodeIP.String() + "-" + state.nodeIP.String()
	rules := []struct {
		table, chain string
		args         []string
	}{
		{"filter", "INPUT", []string{"-d", state.nodeIP.String() + "/32", "!", "-i", Interface, "-j", "DROP"}},
		{"filter", "INPUT", []string{"-d", state.nodeIP.String() + "/32", "-i", "lo", "-j", "ACCEPT"}},
		// Replies from local containers to host connections (health checks, proxy) to published ports.
		{"filter", "INPUT", []string{"-d", state.nodeIP.String() + "/32", "-i", Bridge, "-m", "conntrack", "--ctstate", "ESTABLISHED,RELATED", "-j", "ACCEPT"}},
		{"filter", "OUTPUT", []string{"-d", state.nodePool.String(), "-m", "iprange", "!", "--dst-range", nodeRange, "!", "-o", Interface, "-j", "DROP"}},
		{"filter", "OUTPUT", []string{"-d", state.containerPool.String(), "-m", "iprange", "!", "--dst-range", localRange, "!", "-o", Interface, "-j", "DROP"}},
		{"filter", "FORWARD", []string{"-d", state.nodePool.String(), "!", "-o", Interface, "-j", "DROP"}},
		{"filter", "FORWARD", []string{"-d", state.containerPool.String(), "-m", "iprange", "!", "--dst-range", localRange, "!", "-o", Interface, "-j", "DROP"}},
		{"filter", "FORWARD", []string{"-d", state.subnet.String(), "!", "-s", state.subnet.String(), "!", "-i", Interface, "-m", "conntrack", "--ctstate", "NEW", "-j", "DROP"}},
		{"filter", "FORWARD", []string{"-i", Bridge, "!", "-s", state.subnet.String(), "-j", "DROP"}},
		{"filter", "FORWARD", []string{"-s", state.nodePool.String(), "!", "-i", Interface, "-j", "DROP"}},
		{"nat", "POSTROUTING", []string{"-s", state.subnet.String(), "-d", state.containerPool.String(), "-j", "RETURN"}},
		{"nat", "POSTROUTING", []string{"-s", state.subnet.String(), "-d", state.nodePool.String(), "-j", "RETURN"}},
	}
	for _, rule := range rules {
		if err := ensureRule(ctx, rule.table, rule.chain, true, rule.args...); err != nil {
			return err
		}
	}
	return nil
}

// AllowForwarding is called after Docker has created the managed bridge and DOCKER-USER chain.
func AllowForwarding(ctx context.Context, subnet, nodePool, containerPool string) error {
	rules := [][]string{
		{"-i", Bridge, "-o", Interface, "-s", subnet, "-d", nodePool, "-j", "ACCEPT"},
		{"-i", Bridge, "-o", Interface, "-s", subnet, "-d", containerPool, "-j", "ACCEPT"},
		{"-i", Interface, "-o", Bridge, "-d", subnet, "-j", "ACCEPT"},
	}
	for _, args := range rules {
		if err := ensureRule(ctx, "filter", "DOCKER-USER", true, args...); err != nil {
			return err
		}
	}
	if err := ensureRule(ctx, "nat", "POSTROUTING", false, "-s", subnet, "!", "-o", Interface, "-j", "MASQUERADE"); err != nil {
		return err
	}
	value, err := os.ReadFile("/proc/sys/net/ipv4/ip_forward")
	if err != nil {
		return fmt.Errorf("read IP forwarding: %w", err)
	}
	if strings.TrimSpace(string(value)) != "1" {
		if _, err := run(ctx, "sysctl", "-w", "net.ipv4.ip_forward=1"); err != nil {
			return err
		}
	}
	return nil
}

func ensureRule(ctx context.Context, table, chain string, insert bool, args ...string) error {
	rule := append(append([]string(nil), args...), "-m", "comment", "--comment", "vira-infra-mesh")
	check := append([]string{"-w", "5", "-t", table, "-C", chain}, rule...)
	out, err := exec.CommandContext(ctx, "iptables", check...).CombinedOutput()
	if err == nil {
		return nil
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return fmt.Errorf("inspect iptables rule in %s/%s: %w: %s", table, chain, err, strings.TrimSpace(string(out)))
	}
	action := "-A"
	if insert {
		action = "-I"
	}
	_, err = run(ctx, "iptables", append([]string{"-w", "5", "-t", table, action, chain}, rule...)...)
	return err
}
