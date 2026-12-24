package health

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestMeshHealthProbeDoesNotUseHTTPProxy(t *testing.T) {
	t.Setenv("HTTP_PROXY", "http://192.0.2.10:3128")
	t.Setenv("NO_PROXY", "")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	p := NewProber()
	p.SetHost("10.245.0.1")
	transport := p.client.Transport.(*http.Transport)
	targetAddress := ""
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		targetAddress = address
		return (&net.Dialer{}).DialContext(ctx, network, server.Listener.Addr().String())
	}
	target := Target{PlacementId: "test", HostPort: 8080, HealthPath: "/health"}
	p.Register(target)
	p.probe(p.records[targetKey{target.PlacementId, target.HostPort}])
	if targetAddress != "10.245.0.1:8080" {
		t.Fatalf("health probe dialed %q instead of the mesh IP", targetAddress)
	}
}
