//go:build linux

package discovery

import (
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/miekg/dns"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestDockerContainerResolution(t *testing.T) {
	if os.Getenv("VIRA_DNS_DOCKER_TEST") != "1" {
		t.Skip("requires a local Docker daemon and alpine:latest")
	}
	name := fmt.Sprintf("vira-dns-test-%d", time.Now().UnixNano())
	run := func(args ...string) string {
		t.Helper()
		out, err := exec.Command("docker", args...).CombinedOutput()
		if err != nil {
			t.Fatalf("docker %v: %v: %s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	run("network", "create", name)
	t.Cleanup(func() {
		if out, err := exec.Command("docker", "network", "rm", name).CombinedOutput(); err != nil {
			t.Errorf("remove test network: %v: %s", err, out)
		}
	})
	subnet := netip.MustParsePrefix(run("network", "inspect", "--format", "{{(index .IPAM.Config 0).Subnet}}", name))
	gateway := netip.MustParseAddr(run("network", "inspect", "--format", "{{(index .IPAM.Config 0).Gateway}}", name))
	endpoint := subnet.Addr().Next().Next()
	if endpoint == gateway {
		endpoint = endpoint.Next()
	}

	upstreamConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := &dns.Server{PacketConn: upstreamConn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, m *dns.Msg) {
		reply := new(dns.Msg)
		reply.SetReply(m)
		if m.Question[0].Qtype == dns.TypeA {
			reply.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: net.ParseIP("192.0.2.1")}}
		}
		_ = w.WriteMsg(reply)
	})}
	go upstream.ActivateAndServe()
	t.Cleanup(func() { _ = upstream.Shutdown() })
	resolver, err := Start(net.JoinHostPort(gateway.String(), "53"), subnet, subnet, []string{upstreamConn.LocalAddr().String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resolver.Close() })
	if err := resolver.Update([]*pb.InternalService{{Name: "api", Addresses: []string{endpoint.String()}}}); err != nil {
		t.Fatal(err)
	}
	output := run("run", "--rm", "--pull=never", "--network", name, "--dns", gateway.String(),
		"alpine:latest", "sh", "-c", "nslookup api.internal && nslookup example.test")
	if !strings.Contains(output, endpoint.String()) || !strings.Contains(output, "192.0.2.1") {
		t.Fatalf("unexpected container DNS output: %s", output)
	}
}
