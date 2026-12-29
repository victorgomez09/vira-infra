package discovery

import (
	"net"
	"net/netip"
	"testing"
	"time"

	"github.com/miekg/dns"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestResolverInternalAndExternal(t *testing.T) {
	upstreamConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	upstream := &dns.Server{PacketConn: upstreamConn, Handler: dns.HandlerFunc(func(w dns.ResponseWriter, m *dns.Msg) {
		reply := new(dns.Msg)
		reply.SetReply(m)
		reply.Answer = []dns.RR{&dns.A{Hdr: dns.RR_Header{Name: m.Question[0].Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 30}, A: net.ParseIP("192.0.2.1")}}
		_ = w.WriteMsg(reply)
	})}
	go upstream.ActivateAndServe()
	t.Cleanup(func() { _ = upstream.Shutdown() })
	resolver, err := Start("127.0.0.1:0", netip.MustParsePrefix("127.0.0.0/8"), netip.MustParsePrefix("127.0.0.0/8"), []string{upstreamConn.LocalAddr().String()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resolver.Close() })
	query := func(name, network string) *dns.Msg {
		t.Helper()
		msg := new(dns.Msg)
		msg.SetQuestion(dns.Fqdn(name), dns.TypeA)
		addr := resolver.udp.PacketConn.LocalAddr().String()
		if network == "tcp" {
			addr = resolver.tcp.Listener.Addr().String()
		}
		reply, _, err := (&dns.Client{Net: network, Timeout: time.Second}).Exchange(msg, addr)
		if err != nil {
			t.Fatal(err)
		}
		return reply
	}
	if got := query("api.internal", "udp"); got.Rcode != dns.RcodeServerFailure {
		t.Fatalf("uninitialized catalog: %v", got)
	}
	if err := resolver.Update([]*pb.InternalService{{Name: "api", Addresses: []string{"127.0.1.2", "127.0.0.2"}}}); err != nil {
		t.Fatal(err)
	}
	first := query("api.internal", "udp")
	second := query("API.INTERNAL", "tcp")
	if len(first.Answer) != 2 || len(second.Answer) != 2 || first.Answer[0].(*dns.A).A.Equal(second.Answer[0].(*dns.A).A) {
		t.Fatalf("expected rotating healthy addresses: %v %v", first, second)
	}
	if first.Answer[0].Header().Ttl != 5 {
		t.Fatalf("unexpected DNS TTL: %d", first.Answer[0].Header().Ttl)
	}
	if got := query("unknown.internal", "udp"); got.Rcode != dns.RcodeNameError {
		t.Fatalf("unknown internal name: %v", got)
	}
	if got := query("example.test", "udp"); len(got.Answer) != 1 || !got.Answer[0].(*dns.A).A.Equal(net.ParseIP("192.0.2.1")) {
		t.Fatalf("external query was not forwarded: %v", got)
	}
	if err := resolver.Update([]*pb.InternalService{{Name: "api", Addresses: []string{"192.0.2.2"}}}); err == nil {
		t.Fatal("invalid catalog accepted")
	}
	if got := query("api.internal", "udp"); len(got.Answer) != 2 {
		t.Fatalf("last valid snapshot was not retained: %v", got)
	}
	if err := resolver.Update([]*pb.InternalService{{Name: "api"}}); err != nil {
		t.Fatal(err)
	}
	if got := query("api.internal", "udp"); got.Rcode != dns.RcodeSuccess || len(got.Answer) != 0 {
		t.Fatalf("unhealthy service should have no addresses: %v", got)
	}
	if err := resolver.Update(nil); err != nil {
		t.Fatal(err)
	}
	if got := query("api.internal", "udp"); got.Rcode != dns.RcodeNameError {
		t.Fatalf("removed service should no longer resolve: %v", got)
	}
}
