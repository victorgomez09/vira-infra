package discovery

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/miekg/dns"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type Resolver struct {
	mu       sync.RWMutex
	services map[string][]netip.Addr
	subnet   netip.Prefix
	pool     netip.Prefix
	upstream []string
	udp      *dns.Server
	tcp      *dns.Server
	counter  atomic.Uint64
}

func Start(address string, subnet, pool netip.Prefix, upstream []string) (*Resolver, error) {
	if !subnet.IsValid() || !pool.IsValid() || !pool.Contains(subnet.Addr()) || len(upstream) == 0 {
		return nil, errors.New("DNS requires a valid mesh subnet and upstream resolver")
	}
	udp, err := net.ListenPacket("udp", address)
	if err != nil {
		return nil, fmt.Errorf("listen for UDP DNS: %w", err)
	}
	tcp, err := net.Listen("tcp", address)
	if err != nil {
		udp.Close()
		return nil, fmt.Errorf("listen for TCP DNS: %w", err)
	}
	r := &Resolver{subnet: subnet, pool: pool, upstream: upstream}
	r.udp = &dns.Server{PacketConn: udp, Handler: r}
	r.tcp = &dns.Server{Listener: tcp, Handler: r}
	for _, server := range []*dns.Server{r.udp, r.tcp} {
		go func() {
			if err := server.ActivateAndServe(); err != nil {
				log.Printf("internal DNS stopped: %v", err)
			}
		}()
	}
	return r, nil
}

func (r *Resolver) Close() error {
	return errors.Join(r.udp.Shutdown(), r.tcp.Shutdown())
}

func (r *Resolver) Update(services []*pb.InternalService) error {
	next := make(map[string][]netip.Addr, len(services))
	for _, service := range services {
		if service == nil || service.Name == "" || strings.ContainsAny(service.Name, ". \t\r\n") {
			return errors.New("invalid internal service name")
		}
		name := strings.ToLower(service.Name) + ".internal."
		if _, exists := next[name]; exists {
			return errors.New("duplicate internal service")
		}
		seen := make(map[netip.Addr]bool)
		for _, raw := range service.Addresses {
			ip, err := netip.ParseAddr(raw)
			if err != nil || !ip.Is4() || !r.pool.Contains(ip) {
				return fmt.Errorf("invalid internal address %q", raw)
			}
			if !seen[ip] {
				next[name] = append(next[name], ip)
				seen[ip] = true
			}
		}
		if _, ok := next[name]; !ok {
			next[name] = nil
		}
		sort.Slice(next[name], func(i, j int) bool { return next[name][i].Less(next[name][j]) })
	}
	r.mu.Lock()
	r.services = next
	r.mu.Unlock()
	return nil
}

func (r *Resolver) ServeDNS(w dns.ResponseWriter, req *dns.Msg) {
	host, _, err := net.SplitHostPort(w.RemoteAddr().String())
	ip, parseErr := netip.ParseAddr(host)
	if err != nil || parseErr != nil || !r.subnet.Contains(ip.Unmap()) {
		msg := new(dns.Msg)
		msg.SetRcode(req, dns.RcodeRefused)
		_ = w.WriteMsg(msg)
		return
	}
	if len(req.Question) != 1 {
		msg := new(dns.Msg)
		msg.SetRcode(req, dns.RcodeFormatError)
		_ = w.WriteMsg(msg)
		return
	}
	q := req.Question[0]
	name := strings.ToLower(q.Name)
	if name == "internal." || strings.HasSuffix(name, ".internal.") {
		reply := new(dns.Msg)
		reply.SetReply(req)
		reply.Authoritative = true
		r.mu.RLock()
		addresses, found := r.services[name]
		ready := r.services != nil
		if !ready {
			reply.Rcode = dns.RcodeServerFailure
		} else if !found {
			reply.Rcode = dns.RcodeNameError
		} else if q.Qclass == dns.ClassINET && q.Qtype == dns.TypeA && len(addresses) > 0 {
			start := int(r.counter.Add(1)-1) % len(addresses)
			for i := range addresses {
				ip := addresses[(start+i)%len(addresses)].As4()
				reply.Answer = append(reply.Answer, &dns.A{Hdr: dns.RR_Header{Name: q.Name, Rrtype: dns.TypeA, Class: dns.ClassINET, Ttl: 5}, A: net.IP(ip[:])})
			}
		}
		r.mu.RUnlock()
		if _, ok := w.RemoteAddr().(*net.UDPAddr); ok {
			size := 512
			if opt := req.IsEdns0(); opt != nil {
				size = int(opt.UDPSize())
			}
			reply.Truncate(size)
		}
		_ = w.WriteMsg(reply)
		return
	}
	protocol := "udp"
	if _, ok := w.RemoteAddr().(*net.TCPAddr); ok {
		protocol = "tcp"
	}
	for _, upstream := range r.upstream {
		client := &dns.Client{Net: protocol, Timeout: 2 * time.Second}
		reply, _, err := client.Exchange(req, upstream)
		if err == nil && reply != nil {
			_ = w.WriteMsg(reply)
			return
		}
	}
	log.Printf("internal DNS: external lookup %q failed for all upstreams", name)
	reply := new(dns.Msg)
	reply.SetRcode(req, dns.RcodeServerFailure)
	_ = w.WriteMsg(reply)
}
