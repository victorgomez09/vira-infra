package controlplane

import (
	"context"
	"crypto/tls"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRealProxyIntegration(t *testing.T) {
	if os.Getenv("VIRA_PROXY_INTEGRATION") != "1" {
		t.Skip("set VIRA_PROXY_INTEGRATION=1 to run isolated Docker proxy tests")
	}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, "backend-ok")
	}))
	defer backend.Close()
	address := strings.TrimPrefix(backend.URL, "http://")
	routes := []applicationRoute{{id: "integration", domain: "app.localhost", backends: []routeBackend{{address: address, approve: true}}}}
	t.Run("caddy", func(t *testing.T) {
		admin, ingress := freeLoopbackPort(t), freeLoopbackPort(t)
		path := filepath.Join(t.TempDir(), "caddy.json")
		config := fmt.Sprintf(`{"admin":{"listen":"127.0.0.1:%s"},"apps":{"http":{"servers":{"ingress":{"@id":"vira-ingress","listen":["127.0.0.1:%s"],"automatic_https":{"disable_redirects":true},"routes":[{"@id":"other","handle":[{"handler":"static_response","status_code":404}]}]}}}}}`, admin, ingress)
		if err := os.WriteFile(path, []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
		id := startProxyContainer(t, "--network", "host", "--mount", "type=bind,src="+path+",dst=/test-config.json,readonly",
			"caddy:2", "caddy", "run", "--config", "/test-config.json")
		api := "http://127.0.0.1:" + admin
		waitProxy(t, id, func() error {
			resp, err := http.Get(api + "/config/")
			if err == nil {
				resp.Body.Close()
			}
			return err
		})
		p, err := NewProxyController(nil, ProxyConfig{Provider: "caddy", APIURL: api, CaddyServerID: "vira-ingress"})
		if err != nil {
			t.Fatal(err)
		}
		if err := p.applyCaddy(t.Context(), routes); err != nil {
			t.Fatal(err)
		}
		waitProxy(t, id, func() error { return proxyHTTPS(ingress, "app.localhost", "backend-ok", true) })
		routesWithoutBackend := []applicationRoute{{id: "integration", domain: "app.localhost"}}
		if err := p.applyCaddy(t.Context(), routesWithoutBackend); err != nil {
			t.Fatal(err)
		}
		waitProxy(t, id, func() error { return proxyHTTPSStatus(ingress, "app.localhost", http.StatusServiceUnavailable) })
	})
	t.Run("traefik", func(t *testing.T) {
		apiPort, ingress := freeLoopbackPort(t), freeLoopbackPort(t)
		token := strings.Repeat("x", 32)
		p, err := NewProxyController(nil, ProxyConfig{Provider: "traefik", APIURL: "http://127.0.0.1:" + apiPort,
			ProviderToken: token, CertificateResolver: "test", EntryPoint: "websecure"})
		if err != nil {
			t.Fatal(err)
		}
		p.traefik, err = p.traefikConfig(routes)
		if err != nil {
			t.Fatal(err)
		}
		provider := httptest.NewServer(http.HandlerFunc(p.TraefikHandler))
		defer provider.Close()
		id := startProxyContainer(t, "--network", "host", "traefik:v3.7",
			"--entrypoints.websecure.address=127.0.0.1:"+ingress,
			"--entrypoints.traefik.address=127.0.0.1:"+apiPort,
			"--api.insecure=true", "--providers.http.endpoint="+provider.URL,
			"--providers.http.pollinterval=1s", "--providers.http.headers.Authorization=Bearer "+token,
			"--certificatesresolvers.test.acme.email=local@example.com",
			"--certificatesresolvers.test.acme.storage=/tmp/acme.json",
			"--certificatesresolvers.test.acme.caserver=http://127.0.0.1:9/directory",
			"--certificatesresolvers.test.acme.httpchallenge.entrypoint=websecure")
		waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), routes) })
		waitProxy(t, id, func() error { return proxyHTTPS(ingress, "app.localhost", "backend-ok", false) })
		draining := []applicationRoute{{id: "integration", domain: "app.localhost", draining: []routeDrain{{placement: "p", node: "n"}}}}
		data, err := p.traefikConfig(draining)
		if err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		p.traefik = data
		p.mu.Unlock()
		waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), draining) })
		deleting := []applicationRoute{{id: "integration", domain: "app.localhost", deleting: true}}
		data, err = p.traefikConfig(deleting)
		if err != nil {
			t.Fatal(err)
		}
		p.mu.Lock()
		p.traefik = data
		p.mu.Unlock()
		waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), deleting) })
	})
}

func TestRealTraefikTCPUDP(t *testing.T) {
	if os.Getenv("VIRA_PROXY_INTEGRATION") != "1" {
		t.Skip("set VIRA_PROXY_INTEGRATION=1 to run isolated Docker proxy tests")
	}
	tcpBackend, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tcpBackend.Close() })
	go func() {
		for {
			conn, err := tcpBackend.Accept()
			if err != nil {
				return
			}
			go func() { defer conn.Close(); _, _ = io.Copy(conn, conn) }()
		}
	}()
	udpBackend, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = udpBackend.Close() })
	go func() {
		data := make([]byte, 1024)
		for {
			n, address, err := udpBackend.ReadFrom(data)
			if err != nil {
				return
			}
			_, _ = udpBackend.WriteTo(data[:n], address)
		}
	}()
	tcpPort := freeLoopbackPort(t)
	udpPort := freeUDPPort(t)
	apiPort := freeLoopbackPort(t)
	var tcpNumber, udpNumber uint32
	if _, err := fmt.Sscan(tcpPort, &tcpNumber); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Sscan(udpPort, &udpNumber); err != nil {
		t.Fatal(err)
	}
	routes := []applicationRoute{
		{id: "tcp", protocol: "tcp", publicPort: tcpNumber, backends: []routeBackend{{address: tcpBackend.Addr().String(), approve: true}}},
		{id: "udp", protocol: "udp", publicPort: udpNumber, backends: []routeBackend{{address: udpBackend.LocalAddr().String(), approve: true}}},
	}
	token := strings.Repeat("x", 32)
	p, err := NewProxyController(nil, ProxyConfig{Provider: "traefik", APIURL: "http://127.0.0.1:" + apiPort,
		ProviderToken: token, CertificateResolver: "test", EntryPoint: "websecure"})
	if err != nil {
		t.Fatal(err)
	}
	p.traefik, err = p.traefikConfig(routes)
	if err != nil {
		t.Fatal(err)
	}
	provider := httptest.NewServer(http.HandlerFunc(p.TraefikHandler))
	defer provider.Close()
	id := startProxyContainer(t, "--network", "host", "traefik:v3.7",
		"--entrypoints."+l4EntryPoint(routes[0])+".address=127.0.0.1:"+tcpPort,
		"--entrypoints."+l4EntryPoint(routes[1])+".address=127.0.0.1:"+udpPort+"/udp",
		"--entrypoints.traefik.address=127.0.0.1:"+apiPort,
		"--api.insecure=true", "--providers.http.endpoint="+provider.URL,
		"--providers.http.pollinterval=1s", "--providers.http.headers.Authorization=Bearer "+token)
	waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), routes) })
	for _, test := range []struct{ network, port string }{{"tcp", tcpPort}, {"udp", udpPort}} {
		conn, err := net.DialTimeout(test.network, net.JoinHostPort("127.0.0.1", test.port), time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write([]byte("vira")); err != nil {
			t.Fatal(err)
		}
		reply := make([]byte, 4)
		if _, err := io.ReadFull(conn, reply); err != nil || string(reply) != "vira" {
			t.Fatalf("%s forwarding: %q, %v", test.network, reply, err)
		}
		_ = conn.Close()
	}
	for i := range routes {
		routes[i].backends = nil
		routes[i].draining = []routeDrain{{placement: "p", node: "n"}}
	}
	data, err := p.traefikConfig(routes)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.traefik = data
	p.mu.Unlock()
	waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), routes) })
	for i := range routes {
		routes[i].deleting = true
	}
	data, err = p.traefikConfig(routes)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	p.traefik = data
	p.mu.Unlock()
	waitProxy(t, id, func() error { return p.verifyTraefik(t.Context(), routes) })
}

func freeUDPPort(t *testing.T) string {
	t.Helper()
	conn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(conn.LocalAddr().(*net.UDPAddr).Port)
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func freeLoopbackPort(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := fmt.Sprint(l.Addr().(*net.TCPAddr).Port)
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func startProxyContainer(t *testing.T, args ...string) string {
	t.Helper()
	all := append([]string{"run", "--rm", "--detach", "--label", "vira.integration-test=true"}, args...)
	out, err := exec.CommandContext(t.Context(), "docker", all...).CombinedOutput()
	if err != nil {
		t.Fatalf("start isolated proxy: %v: %s", err, out)
	}
	id := strings.TrimSpace(string(out))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if out, err := exec.CommandContext(ctx, "docker", "stop", "--time", "2", id).CombinedOutput(); err != nil {
			t.Errorf("stop isolated proxy %s: %v: %s", id, err, out)
		}
	})
	return id
}

func waitProxy(t *testing.T, id string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if err = check(); err == nil {
			return
		}
		time.Sleep(200 * time.Millisecond)
	}
	logs, _ := exec.CommandContext(t.Context(), "docker", "logs", "--tail", "30", id).CombinedOutput()
	t.Fatalf("proxy did not become ready: %v\n%s", err, logs)
}

func proxyHTTPS(port, host, expected string, verifyName bool) error {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		ServerName: host, InsecureSkipVerify: true, // Local test certificates are not globally trusted.
	}}}
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+port, nil)
	if err != nil {
		return err
	}

	req.Host = host
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if verifyName {
		if len(resp.TLS.PeerCertificates) == 0 {
			return fmt.Errorf("proxy returned no certificate")
		}
		if err := resp.TLS.PeerCertificates[0].VerifyHostname(host); err != nil {
			return fmt.Errorf("proxy certificate does not cover %s: %w", host, err)
		}
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK || string(body) != expected {
		return fmt.Errorf("unexpected response %s: %q", resp.Status, body)
	}
	return nil
}

func proxyHTTPSStatus(port, host string, status int) error {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		ServerName: host, InsecureSkipVerify: true, // Local test certificates are not globally trusted.
	}}}
	req, err := http.NewRequest(http.MethodGet, "https://127.0.0.1:"+port, nil)
	if err != nil {
		return err
	}
	req.Host = host
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != status {
		return fmt.Errorf("expected status %d, got %s", status, resp.Status)
	}
	return nil
}
