//go:build linux

package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"golang.zx2c4.com/wireguard/wgctrl"
)

func TestIsolatedContainerTraffic(t *testing.T) {
	if os.Getenv("VIRA_MESH_NETNS_TEST") != "1" {
		t.Skip("requires isolated mount, user and network namespaces")
	}
	current, err := os.Readlink("/proc/self/ns/net")
	if err != nil || os.Getenv("VIRA_MESH_HOST_NETNS") == "" || current == os.Getenv("VIRA_MESH_HOST_NETNS") {
		t.Fatal("test must run in a separate network namespace")
	}
	cmd := func(args ...string) {
		t.Helper()
		out, err := exec.Command(args[0], args[1:]...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
	}
	for _, ns := range []string{"vira-a", "vira-b", "vira-ca", "vira-cb"} {
		cmd("ip", "netns", "add", ns)
		t.Cleanup(func() { _ = exec.Command("ip", "netns", "delete", ns).Run() })
		cmd("ip", "-n", ns, "link", "set", "lo", "up")
	}
	cmd("ip", "link", "add", "under-a", "type", "veth", "peer", "name", "under-b")
	cmd("ip", "link", "set", "under-a", "netns", "vira-a")
	cmd("ip", "link", "set", "under-b", "netns", "vira-b")
	for _, node := range []struct{ ns, device, ip string }{
		{"vira-a", "under-a", "192.0.2.1/24"}, {"vira-b", "under-b", "192.0.2.2/24"},
	} {
		cmd("ip", "-n", node.ns, "address", "add", node.ip, "dev", node.device)
		cmd("ip", "-n", node.ns, "link", "set", node.device, "up")
	}
	for i, node := range []struct{ ns, container, hostEnd, containerEnd string }{
		{"vira-a", "vira-ca", "host-a", "cont-a"}, {"vira-b", "vira-cb", "host-b", "cont-b"},
	} {
		cmd("ip", "-n", node.ns, "link", "add", Bridge, "type", "bridge")
		cmd("ip", "-n", node.ns, "address", "add", fmt.Sprintf("10.246.%d.1/24", i), "dev", Bridge)
		cmd("ip", "-n", node.ns, "link", "set", Bridge, "up")
		cmd("ip", "link", "add", node.hostEnd, "type", "veth", "peer", "name", node.containerEnd)
		cmd("ip", "link", "set", node.hostEnd, "netns", node.ns)
		cmd("ip", "link", "set", node.containerEnd, "netns", node.container)
		cmd("ip", "-n", node.ns, "link", "set", node.hostEnd, "master", Bridge)
		cmd("ip", "-n", node.ns, "link", "set", node.hostEnd, "up")
		cmd("ip", "-n", node.container, "address", "add", fmt.Sprintf("10.246.%d.2/24", i), "dev", node.containerEnd)
		cmd("ip", "-n", node.container, "link", "set", node.containerEnd, "up")
		cmd("ip", "-n", node.container, "route", "add", "default", "via", fmt.Sprintf("10.246.%d.1", i))
		cmd("ip", "netns", "exec", node.ns, "iptables", "-N", "DOCKER-USER")
		cmd("ip", "netns", "exec", node.ns, "iptables", "-I", "FORWARD", "-j", "DOCKER-USER")
		cmd("ip", "netns", "exec", node.ns, "iptables", "-A", "FORWARD", "-i", Bridge, "-j", "ACCEPT")
		cmd("ip", "netns", "exec", node.ns, "iptables", "-A", "FORWARD", "-o", Bridge,
			"-m", "conntrack", "--ctstate", "RELATED,ESTABLISHED", "-j", "ACCEPT")
		cmd("ip", "netns", "exec", node.ns, "iptables", "-P", "FORWARD", "DROP")
	}
	dirA, dirB := filepath.Join(t.TempDir(), "a"), filepath.Join(t.TempDir(), "b")
	for _, dir := range []string{dirA, dirB} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	a, err := New(dirA, 51820)
	if err != nil {
		t.Fatal(err)
	}
	b, err := New(dirB, 51820)
	if err != nil {
		t.Fatal(err)
	}
	states := []*pb.MeshState{
		{NodeIp: "10.245.0.1", ContainerSubnet: "10.246.0.0/24", NodePool: "10.245.0.0/16", ContainerPool: "10.246.0.0/16",
			Peers: []*pb.MeshPeer{{NodeId: "b", PublicKey: b.key.PublicKey().String(), Endpoint: "192.0.2.2:51820", NodeIp: "10.245.0.2", ContainerSubnet: "10.246.1.0/24"}}},
		{NodeIp: "10.245.0.2", ContainerSubnet: "10.246.1.0/24", NodePool: "10.245.0.0/16", ContainerPool: "10.246.0.0/16",
			Peers: []*pb.MeshPeer{{NodeId: "a", PublicKey: a.key.PublicKey().String(), Endpoint: "192.0.2.1:51820", NodeIp: "10.245.0.1", ContainerSubnet: "10.246.0.0/24"}}},
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for i, node := range []struct{ ns, dir string }{{"vira-a", dirA}, {"vira-b", dirB}} {
		data, err := json.Marshal(states[i])
		if err != nil {
			t.Fatal(err)
		}
		stateFile := filepath.Join(node.dir, "state.json")
		if err := os.WriteFile(stateFile, data, 0600); err != nil {
			t.Fatal(err)
		}
		child := exec.Command("ip", "netns", "exec", node.ns, executable, "-test.run=^TestMeshNodeHelper$")
		child.Env = append(os.Environ(), "VIRA_TEST_NODE_DIR="+node.dir, "VIRA_TEST_NODE_STATE="+stateFile)
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("configure %s: %v: %s", node.ns, err, out)
		}
	}
	startServer := func(namespace, address string) {
		t.Helper()
		ready := filepath.Join(t.TempDir(), "server-ready")
		ctx, cancel := context.WithCancel(context.Background())
		server := exec.CommandContext(ctx, "ip", "netns", "exec", namespace, executable, "-test.run=^TestMeshUDPServerHelper$")
		server.Env = append(os.Environ(), "VIRA_TEST_UDP_READY="+ready, "VIRA_TEST_UDP_ADDR="+address)
		if err := server.Start(); err != nil {
			cancel()
			t.Fatal(err)
		}
		t.Cleanup(func() { cancel(); _ = server.Wait() })
		deadline := time.Now().Add(5 * time.Second)
		for {
			if _, err := os.Stat(ready); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("UDP server did not start")
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	startServer("vira-cb", "10.246.1.2:9000")
	runClient := func(address string, expectDrop bool) {
		t.Helper()
		child := exec.Command("ip", "netns", "exec", "vira-ca", executable, "-test.run=^TestMeshUDPClientHelper$")
		child.Env = append(os.Environ(), fmt.Sprintf("VIRA_TEST_UDP_DROP=%t", expectDrop), "VIRA_TEST_UDP_ADDR="+address)
		if out, err := child.CombinedOutput(); err != nil {
			t.Fatalf("container traffic: %v: %s", err, out)
		}
	}
	runClient("10.246.1.2:9000", false)
	child := exec.Command("ip", "netns", "exec", "vira-a", executable, "-test.run=^TestMeshNodeHelper$")
	child.Env = append(os.Environ(), "VIRA_TEST_NODE_DIR="+dirA, "VIRA_TEST_NODE_STATE="+filepath.Join(dirA, "state.json"), "VIRA_TEST_EXPECT_HANDSHAKE=1")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("reconcile active peer: %v: %s", err, out)
	}
	child = exec.Command("ip", "netns", "exec", "vira-a", executable, "-test.run=^TestMeshCountersHelper$")
	child.Env = append(os.Environ(), "VIRA_TEST_COUNTERS=1")
	if out, err := child.CombinedOutput(); err != nil {
		t.Fatalf("WireGuard traffic counters: %v: %s", err, out)
	}
	cmd("ip", "-n", "vira-a", "route", "add", "10.246.1.0/24", "via", "192.0.2.2", "dev", "under-a")
	runClient("10.246.1.2:9000", true)
	cmd("ip", "-n", "vira-b", "address", "add", "198.51.100.1/32", "dev", "lo")
	cmd("ip", "-n", "vira-a", "route", "add", "198.51.100.1/32", "via", "192.0.2.2", "dev", "under-a")
	startServer("vira-b", "198.51.100.1:9001")
	runClient("198.51.100.1:9001", false)
}

func TestMeshNodeHelper(t *testing.T) {
	dir := os.Getenv("VIRA_TEST_NODE_DIR")
	if dir == "" {
		t.Skip("namespace test helper")
	}
	data, err := os.ReadFile(os.Getenv("VIRA_TEST_NODE_STATE"))
	if err != nil {
		t.Fatal(err)
	}
	var state pb.MeshState
	if err := json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	manager, err := New(dir, 51820)
	if err != nil {
		t.Fatal(err)
	}
	var before time.Time
	if os.Getenv("VIRA_TEST_EXPECT_HANDSHAKE") == "1" {
		client, err := wgctrl.New()
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.Device(Interface)
		_ = client.Close()
		if err != nil || len(device.Peers) != 1 || device.Peers[0].LastHandshakeTime.IsZero() {
			t.Fatalf("missing active handshake: %+v, %v", device, err)
		}
		before = device.Peers[0].LastHandshakeTime
	}
	if err := manager.Apply(context.Background(), &state); err != nil {
		t.Fatal(err)
	}
	if !before.IsZero() {
		client, err := wgctrl.New()
		if err != nil {
			t.Fatal(err)
		}
		device, err := client.Device(Interface)
		_ = client.Close()
		if err != nil || len(device.Peers) != 1 || !device.Peers[0].LastHandshakeTime.Equal(before) {
			t.Fatalf("reconciliation reset the active handshake: %+v, %v", device, err)
		}
	}
	if err := AllowForwarding(context.Background(), state.ContainerSubnet, state.NodePool, state.ContainerPool); err != nil {
		t.Fatal(err)
	}
}

func TestMeshUDPServerHelper(t *testing.T) {
	ready := os.Getenv("VIRA_TEST_UDP_READY")
	if ready == "" {
		t.Skip("namespace test helper")
	}
	conn, err := net.ListenPacket("udp4", os.Getenv("VIRA_TEST_UDP_ADDR"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := os.WriteFile(ready, []byte("ready"), 0600); err != nil {
		t.Fatal(err)
	}
	for {
		buf := make([]byte, 128)
		n, addr, err := conn.ReadFrom(buf)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.WriteTo(buf[:n], addr); err != nil {
			t.Fatal(err)
		}
	}
}

func TestMeshUDPClientHelper(t *testing.T) {
	drop := os.Getenv("VIRA_TEST_UDP_DROP")
	if drop == "" {
		t.Skip("namespace test helper")
	}
	conn, err := net.Dial("udp4", os.Getenv("VIRA_TEST_UDP_ADDR"))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("mesh")); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 8)
	n, err := conn.Read(buf)
	if drop == "true" {
		if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
			t.Fatalf("expected packet drop, got %q, %v", buf[:n], err)
		}
	} else if err != nil || string(buf[:n]) != "mesh" {
		t.Fatalf("expected encrypted echo, got %q, %v", buf[:n], err)
	}
}

func TestMeshCountersHelper(t *testing.T) {
	if os.Getenv("VIRA_TEST_COUNTERS") != "1" {
		t.Skip("namespace test helper")
	}
	client, err := wgctrl.New()
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	device, err := client.Device(Interface)
	if err != nil || len(device.Peers) != 1 || device.Peers[0].TransmitBytes == 0 || device.Peers[0].ReceiveBytes == 0 {
		t.Fatalf("expected encrypted peer traffic: %+v, %v", device, err)
	}
}
