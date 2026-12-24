package mesh

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"golang.zx2c4.com/wireguard/wgctrl"
	"golang.zx2c4.com/wireguard/wgctrl/wgtypes"
)

func TestKeyPersistsAndRejectsUnsafePermissions(t *testing.T) {
	dir := t.TempDir()
	first, err := New(dir, 51820)
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(dir, 51820)
	if err != nil || first.key != second.key {
		t.Fatalf("WireGuard key changed: %v", err)
	}
	if err := os.Chmod(filepath.Join(dir, "wireguard.key"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(dir, 51820); err == nil {
		t.Fatal("expected insecure key permissions to be rejected")
	}
}

func TestValidateMeshRejectsConflictingPeers(t *testing.T) {
	manager, err := New(t.TempDir(), 51820)
	if err != nil {
		t.Fatal(err)
	}
	key, err := wgtypes.GeneratePrivateKey()
	if err != nil {
		t.Fatal(err)
	}
	state := &pb.MeshState{
		NodeIp: "10.245.0.1", ContainerSubnet: "10.246.0.0/24",
		NodePool: "10.245.0.0/16", ContainerPool: "10.246.0.0/16",
		Peers: []*pb.MeshPeer{{
			NodeId: "other", PublicKey: key.PublicKey().String(), Endpoint: "192.0.2.2:51820",
			NodeIp: "10.245.0.2", ContainerSubnet: "10.246.1.0/24",
		}},
	}
	if _, err := manager.validate(state); err != nil {
		t.Fatal(err)
	}
	state.Peers[0].ContainerSubnet = state.ContainerSubnet
	if _, err := manager.validate(state); err == nil {
		t.Fatal("duplicate container subnet accepted")
	}
	state.Peers[0].ContainerSubnet = "10.246.1.0/24"
	state.Peers[0].Endpoint = "10.245.0.2:51820"
	if _, err := manager.validate(state); err == nil {
		t.Fatal("endpoint inside the tunnel accepted")
	}
}

func TestIsolatedLinuxMesh(t *testing.T) {
	if os.Getenv("VIRA_MESH_NETNS_TEST") != "1" {
		t.Skip("requires an explicitly isolated network namespace")
	}
	current, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}
	host := os.Getenv("VIRA_MESH_HOST_NETNS")
	if host == "" || current == host {
		t.Fatal("test must run in a separate network namespace")
	}
	if _, err := run(context.Background(), "ip", "link", "set", "lo", "up"); err != nil {
		t.Fatal(err)
	}
	manager, err := New(t.TempDir(), 51820)
	if err != nil {
		t.Fatal(err)
	}
	state := &pb.MeshState{NodeIp: "10.245.0.1", ContainerSubnet: "10.246.0.0/24",
		NodePool: "10.245.0.0/16", ContainerPool: "10.246.0.0/16"}
	if _, err := run(context.Background(), "ip", "link", "add", "dev", "foreign-test", "type", "dummy"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), "ip", "link", "set", "dev", "foreign-test", "up"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), "ip", "route", "add", "10.246.2.0/24", "dev", "foreign-test"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Preflight(context.Background(), state); err == nil {
		t.Fatal("overlapping host route was accepted")
	}
	if _, err := run(context.Background(), "ip", "link", "delete", "dev", "foreign-test"); err != nil {
		t.Fatal(err)
	}
	if _, err := run(context.Background(), "ip", "link", "add", "dev", Interface, "type", "dummy"); err != nil {
		t.Fatal(err)
	}
	if err := manager.Preflight(context.Background(), state); err == nil {
		t.Fatal("foreign interface was accepted")
	}
	if _, err := run(context.Background(), "ip", "link", "delete", "dev", Interface); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := manager.Apply(context.Background(), state); err != nil {
			t.Fatal(err)
		}
	}
	client, err := wgctrl.New()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	device, err := client.Device(Interface)
	if err != nil || device.PublicKey != manager.key.PublicKey() || device.ListenPort != 51820 {
		t.Fatalf("unexpected WireGuard device: %+v, %v", device, err)
	}
	listener, err := net.Listen("tcp4", "10.245.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	conn, err := net.DialTimeout("tcp4", listener.Addr().String(), 2*time.Second)
	if err != nil {
		t.Fatalf("local health connection to mesh IP failed: %v", err)
	}
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
}
