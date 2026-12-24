package mesh

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

const (
	Interface = "vira-wg0"
	Bridge    = "vira-br0"
	alias     = "vira-infra-managed"
)

type Manager struct {
	key  wgtypes.Key
	port int
}

func New(dataDir string, port int) (*Manager, error) {
	if port < 1 || port > 65535 {
		return nil, errors.New("WireGuard listen port must be between 1 and 65535")
	}
	key, err := loadKey(dataDir)
	if err != nil {
		return nil, err
	}
	return &Manager{key: key, port: port}, nil
}

func (m *Manager) Registration(nodeID, token, endpointIP string) *pb.MeshRegistration {
	return &pb.MeshRegistration{
		NodeId: nodeID, Token: token, PublicKey: m.key.PublicKey().String(),
		EndpointIp: endpointIP, ListenPort: uint32(m.port),
	}
}

func (m *Manager) Preflight(ctx context.Context, state *pb.MeshState) error {
	valid, err := m.validate(state)
	if err != nil {
		return err
	}
	if _, err := inspectInterface(ctx); err != nil {
		return err
	}
	return checkRoutes(ctx, valid)
}

func loadKey(dir string) (wgtypes.Key, error) {
	path := filepath.Join(dir, "wireguard.key")
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		key, genErr := wgtypes.GeneratePrivateKey()
		if genErr != nil {
			return wgtypes.Key{}, fmt.Errorf("generate WireGuard key: %w", genErr)
		}
		file, createErr := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if createErr == nil {
			_, writeErr := file.WriteString(key.String() + "\n")
			if writeErr == nil {
				writeErr = file.Sync()
			}
			if closeErr := file.Close(); writeErr == nil {
				writeErr = closeErr
			}
			if writeErr != nil {
				return wgtypes.Key{}, fmt.Errorf("persist WireGuard key: %w", writeErr)
			}
			directory, err := os.Open(dir)
			if err != nil {
				return wgtypes.Key{}, fmt.Errorf("open WireGuard key directory: %w", err)
			}
			syncErr := directory.Sync()
			closeErr := directory.Close()
			if err := errors.Join(syncErr, closeErr); err != nil {
				return wgtypes.Key{}, fmt.Errorf("sync WireGuard key directory: %w", err)
			}
		} else if !errors.Is(createErr, os.ErrExist) {
			return wgtypes.Key{}, fmt.Errorf("create WireGuard key: %w", createErr)
		}
		info, err = os.Lstat(path)
	}
	if err != nil {
		return wgtypes.Key{}, fmt.Errorf("inspect WireGuard key: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 {
		return wgtypes.Key{}, errors.New("WireGuard key must be a regular private file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return wgtypes.Key{}, fmt.Errorf("read WireGuard key: %w", err)
	}
	key, err := wgtypes.ParseKey(strings.TrimSpace(string(data)))
	if err != nil || key == (wgtypes.Key{}) {
		return wgtypes.Key{}, errors.New("invalid persisted WireGuard private key")
	}
	return key, nil
}

type validatedState struct {
	nodeIP        netip.Addr
	subnet        netip.Prefix
	nodePool      netip.Prefix
	containerPool netip.Prefix
	peers         []wgtypes.PeerConfig
}

func (m *Manager) validate(state *pb.MeshState) (validatedState, error) {
	var out validatedState
	if state == nil {
		return out, errors.New("missing mesh state")
	}
	var err error
	out.nodePool, err = parsePool(state.GetNodePool())
	if err != nil {
		return out, fmt.Errorf("invalid node pool: %w", err)
	}
	out.containerPool, err = parsePool(state.GetContainerPool())
	if err != nil || out.nodePool.Overlaps(out.containerPool) {
		return out, errors.New("invalid or overlapping container pool")
	}
	out.nodeIP, err = netip.ParseAddr(state.GetNodeIp())
	if err != nil || !out.nodePool.Contains(out.nodeIP) || out.nodeIP == out.nodePool.Addr() {
		return out, errors.New("invalid assigned node IP")
	}
	out.subnet, err = parseSubnet(state.GetContainerSubnet(), out.containerPool)
	if err != nil {
		return out, err
	}
	seenIPs := map[netip.Addr]bool{out.nodeIP: true}
	seenSubnets := map[netip.Prefix]bool{out.subnet: true}
	seenKeys := map[wgtypes.Key]bool{m.key.PublicKey(): true}
	for _, peer := range state.GetPeers() {
		key, err := wgtypes.ParseKey(peer.GetPublicKey())
		if err != nil || key == (wgtypes.Key{}) || seenKeys[key] {
			return out, errors.New("invalid or duplicate WireGuard peer key")
		}
		ip, err := netip.ParseAddr(peer.GetNodeIp())
		if err != nil || !out.nodePool.Contains(ip) || ip == out.nodePool.Addr() || seenIPs[ip] {
			return out, errors.New("invalid or duplicate peer node IP")
		}
		subnet, err := parseSubnet(peer.GetContainerSubnet(), out.containerPool)
		if err != nil || seenSubnets[subnet] {
			return out, errors.New("invalid or duplicate peer subnet")
		}
		endpoint, err := netip.ParseAddrPort(peer.GetEndpoint())
		if err != nil || !endpoint.Addr().Is4() || endpoint.Addr().IsLoopback() || endpoint.Addr().IsUnspecified() ||
			endpoint.Addr().IsMulticast() || endpoint.Port() == 0 ||
			out.nodePool.Contains(endpoint.Addr()) || out.containerPool.Contains(endpoint.Addr()) {
			return out, errors.New("invalid WireGuard peer endpoint")
		}
		seenIPs[ip], seenSubnets[subnet], seenKeys[key] = true, true, true
		keepalive := 25 * time.Second
		out.peers = append(out.peers, wgtypes.PeerConfig{
			PublicKey: key, Endpoint: net.UDPAddrFromAddrPort(endpoint),
			PersistentKeepaliveInterval: &keepalive, ReplaceAllowedIPs: true,
			AllowedIPs: []net.IPNet{ipNet(netip.PrefixFrom(ip, 32)), ipNet(subnet)},
		})
	}
	return out, nil
}

func parsePool(value string) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(value)
	if err != nil || !p.Addr().Is4() || p.Bits() != 16 || p != p.Masked() || !p.Addr().IsPrivate() {
		return netip.Prefix{}, errors.New("expected a canonical private IPv4 /16")
	}
	return p, nil
}

func parseSubnet(value string, pool netip.Prefix) (netip.Prefix, error) {
	p, err := netip.ParsePrefix(value)
	if err != nil || !p.Addr().Is4() || p.Bits() != 24 || p != p.Masked() || !pool.Contains(p.Addr()) {
		return netip.Prefix{}, errors.New("expected a /24 inside the container pool")
	}
	return p, nil
}

func ipNet(p netip.Prefix) net.IPNet {
	return net.IPNet{IP: net.IP(p.Addr().AsSlice()), Mask: net.CIDRMask(p.Bits(), 32)}
}

func ParsePort(value string) (int, error) {
	if value == "" {
		return 51820, nil
	}
	port, err := strconv.Atoi(value)
	if err != nil || port < 1 || port > 65535 {
		return 0, errors.New("WG_PORT must be between 1 and 65535")
	}
	return port, nil
}

func (m *Manager) Apply(ctx context.Context, state *pb.MeshState) (result error) {
	valid, err := m.validate(state)
	if err != nil {
		return err
	}
	if err := checkRoutes(ctx, valid); err != nil {
		return err
	}
	if err := ensureInterface(ctx, valid.nodeIP); err != nil {
		return err
	}
	if err := protectTraffic(ctx, valid); err != nil {
		return err
	}
	client, err := wgctrl.New()
	if err != nil {
		return fmt.Errorf("open WireGuard control: %w", err)
	}
	defer func() {
		if err := client.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close WireGuard control: %w", err))
		}
	}()
	device, err := client.Device(Interface)
	if err != nil {
		return fmt.Errorf("inspect WireGuard device: %w", err)
	}
	if !matchesDevice(device, m.key.PublicKey(), m.port, valid.peers) {
		if err := client.ConfigureDevice(Interface, wgtypes.Config{
			PrivateKey: &m.key, ListenPort: &m.port, ReplacePeers: true, Peers: valid.peers,
		}); err != nil {
			return fmt.Errorf("configure WireGuard peers: %w", err)
		}
	}
	for _, args := range [][]string{
		{"-p", "udp", "--dport", strconv.Itoa(m.port), "-j", "ACCEPT"},
		{"-i", Interface, "-s", valid.nodePool.String(), "-j", "ACCEPT"},
		{"-i", Interface, "-s", valid.containerPool.String(), "-j", "ACCEPT"},
	} {
		if err := ensureRule(ctx, "filter", "INPUT", true, args...); err != nil {
			return err
		}
	}
	for _, pool := range []netip.Prefix{valid.nodePool, valid.containerPool} {
		if _, err := run(ctx, "ip", "-4", "route", "replace", pool.String(), "dev", Interface); err != nil {
			return err
		}
	}
	return nil
}

func matchesDevice(device *wgtypes.Device, publicKey wgtypes.Key, port int, expected []wgtypes.PeerConfig) bool {
	if device.PublicKey != publicKey || device.ListenPort != port || len(device.Peers) != len(expected) {
		return false
	}
	actual := make(map[wgtypes.Key]wgtypes.Peer, len(device.Peers))
	for _, peer := range device.Peers {
		actual[peer.PublicKey] = peer
	}
	for _, peer := range expected {
		current, ok := actual[peer.PublicKey]
		if !ok || current.PresharedKey != (wgtypes.Key{}) || current.Endpoint == nil ||
			current.Endpoint.String() != peer.Endpoint.String() ||
			current.PersistentKeepaliveInterval != *peer.PersistentKeepaliveInterval || len(current.AllowedIPs) != len(peer.AllowedIPs) {
			return false
		}
		allowed := make(map[string]bool, len(current.AllowedIPs))
		for _, prefix := range current.AllowedIPs {
			allowed[prefix.String()] = true
		}
		for _, prefix := range peer.AllowedIPs {
			if !allowed[prefix.String()] {
				return false
			}
		}
	}
	return true
}
