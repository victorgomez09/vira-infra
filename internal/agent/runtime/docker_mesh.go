package runtime

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/victorgomez09/vira-infra/internal/agent/mesh"
)

func (d *DockerRuntime) ConfigureMesh(ctx context.Context, subnet, nodeIP string) error {
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 24 || prefix != prefix.Masked() {
		return errors.New("invalid managed Docker subnet")
	}
	ip, err := netip.ParseAddr(nodeIP)
	if err != nil || !ip.Is4() {
		return errors.New("invalid managed Docker host IP")
	}
	info, err := d.cli.NetworkInspect(ctx, meshNetworkName, client.NetworkInspectOptions{})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("inspect managed Docker network: %w", err)
	}
	if errdefs.IsNotFound(err) {
		interfaces, err := net.Interfaces()
		if err != nil {
			return fmt.Errorf("list host interfaces: %w", err)
		}
		for _, iface := range interfaces {
			if iface.Name == mesh.Bridge {
				return fmt.Errorf("interface %s exists without the managed Docker network", mesh.Bridge)
			}
		}
		_, err = d.cli.NetworkCreate(ctx, meshNetworkName, client.NetworkCreateOptions{
			Driver: "bridge",
			IPAM:   &network.IPAM{Config: []network.IPAMConfig{{Subnet: prefix}}},
			Options: map[string]string{
				"com.docker.network.bridge.name":                 mesh.Bridge,
				"com.docker.network.bridge.enable_ip_masquerade": "false",
				"com.docker.network.driver.mtu":                  "1420",
			},
			Labels: map[string]string{"vira-infra.managed": "true"},
		})
		if err != nil {
			return fmt.Errorf("create managed Docker network: %w", err)
		}
		info, err = d.cli.NetworkInspect(ctx, meshNetworkName, client.NetworkInspectOptions{})
		if err != nil {
			return fmt.Errorf("inspect created Docker network: %w", err)
		}
	}
	n := info.Network
	if n.Driver != "bridge" || n.EnableIPv6 || n.Labels["vira-infra.managed"] != "true" ||
		n.Options["com.docker.network.bridge.name"] != mesh.Bridge ||
		n.Options["com.docker.network.bridge.enable_ip_masquerade"] != "false" ||
		n.Options["com.docker.network.driver.mtu"] != "1420" ||
		len(n.IPAM.Config) != 1 || n.IPAM.Config[0].Subnet != prefix {
		return errors.New("existing Docker mesh network has unexpected configuration")
	}
	d.meshIP = ip
	d.meshGateway = n.IPAM.Config[0].Gateway
	return nil
}

func (d *DockerRuntime) EnableInternalDNS() (netip.Addr, error) {
	if !d.meshGateway.Is4() {
		return netip.Addr{}, errors.New("managed Docker network has no IPv4 gateway")
	}
	d.internalDNS = d.meshGateway
	return d.internalDNS, nil
}
