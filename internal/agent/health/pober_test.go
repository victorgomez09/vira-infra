package health

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestProber(t *testing.T) {
	prober := NewProber()

	target := Target{
		PlacementId: "test",
		HostPort:    8080,
		HealthPath:  "/health",
	}

	prober.Register(target)

	status := prober.GetStatus(target)
	if status != StatusStarting {
		t.Errorf("expected status %s, got %s", StatusStarting, status)
	}
}

func TestProbeFromReplacedContainerDoesNotMarkNewContainerHealthy(t *testing.T) {
	p := NewProber()
	old := Target{PlacementId: "test", HostPort: 8080, HealthPath: "/health"}
	next := Target{PlacementId: "test", HostPort: 8081, HealthPath: "/health"}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	p.client.Transport = probeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Port() == "8080" {
			close(entered)
			<-release
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	p.Register(old)
	oldRecord := p.records[targetKey{old.PlacementId, old.HostPort}]
	go func() {
		defer close(done)
		p.probe(oldRecord)
	}()
	<-entered
	p.Register(next)
	close(release)
	<-done

	p.probe(p.records[targetKey{next.PlacementId, next.HostPort}])
	if got := p.GetStatus(next); got != StatusStarting {
		t.Fatalf("new container became %q without two successful probes of its own", got)
	}
	p.probe(p.records[targetKey{next.PlacementId, next.HostPort}])
	if got := p.GetStatus(next); got != StatusHealthy {
		t.Fatalf("new container did not become healthy after two successful probes: %q", got)
	}
	if got := p.GetStatus(old); got != StatusStarting {
		t.Fatalf("old port incorrectly inherited new container's status: %q", got)
	}
}

type probeTransport func(*http.Request) (*http.Response, error)

func (tr probeTransport) RoundTrip(r *http.Request) (*http.Response, error) { return tr(r) }

func TestProbeUsesConfiguredNodeIP(t *testing.T) {
	p := NewProber()
	p.SetHost("10.245.0.1")
	target := Target{PlacementId: "test", HostPort: 8080, HealthPath: "/health"}
	p.client.Transport = probeTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Host != "10.245.0.1:8080" {
			t.Errorf("unexpected health target %s", r.URL.Host)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	p.Register(target)
	p.probe(p.records[targetKey{target.PlacementId, target.HostPort}])
}
