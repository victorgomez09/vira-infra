package health

import (
	"net"
	"testing"
)

func TestTCPProbeDetectsHealthyAndClosedPort(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	port := listener.Addr().(*net.TCPAddr).Port
	p := NewProber()
	target := Target{PlacementId: "db", HostPort: uint32(port), HealthProtocol: "tcp"}
	p.Register(target)
	rec := p.records[targetKey{target.PlacementId, target.HostPort}]
	p.probe(rec)
	if p.GetStatus(target) != StatusStarting {
		t.Fatal("a single successful probe must not mark the service healthy")
	}
	p.probe(rec)
	if p.GetStatus(target) != StatusHealthy {
		t.Fatal("two successful TCP connections must mark the service healthy")
	}
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	p.probe(rec)
	p.probe(rec)
	if p.GetStatus(target) != StatusUnhealthy {
		t.Fatal("a closed port must become unhealthy")
	}
}

func TestProbeUsesSeparateHealthEndpoint(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	p := NewProber()
	target := Target{PlacementId: "udp", HostPort: 1, HealthProtocol: "tcp",
		ProbeHost: "127.0.0.1", ProbePort: uint32(listener.Addr().(*net.TCPAddr).Port)}
	p.Register(target)
	rec := p.records[targetKey{target.PlacementId, target.HostPort}]
	p.probe(rec)
	p.probe(rec)
	if p.GetStatus(target) != StatusHealthy {
		t.Fatal("separate TCP health endpoint was not checked")
	}
	target.ProbeHost = ""
	p.Register(target)
	rec = p.records[targetKey{target.PlacementId, target.HostPort}]
	p.probe(rec)
	p.probe(rec)
	if p.GetStatus(target) != StatusUnhealthy {
		t.Fatal("missing container IP must not fall back to the service port")
	}
}
