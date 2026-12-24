package runtime

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestConfigureMeshAndRunContainer(t *testing.T) {
	var created struct {
		HostConfig struct {
			NetworkMode  string `json:"NetworkMode"`
			PortBindings map[string][]struct {
				HostIP string `json:"HostIp"`
			} `json:"PortBindings"`
		} `json:"HostConfig"`
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks/vira-mesh"):
			_ = json.NewEncoder(w).Encode(network.Inspect{Network: network.Network{
				Driver: "bridge",
				Labels: map[string]string{"vira-infra.managed": "true"},
				Options: map[string]string{
					"com.docker.network.bridge.name":                 "vira-br0",
					"com.docker.network.bridge.enable_ip_masquerade": "false",
					"com.docker.network.driver.mtu":                  "1420",
				},
				IPAM: network.IPAM{Config: []network.IPAMConfig{{Subnet: netip.MustParsePrefix("10.246.0.0/24")}}},
			}})
		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/containers/paas-"):
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"message":"not found"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/create"):
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"test-container"}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/test-container/start"):
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/test-container/json"):
			_, _ = w.Write([]byte(`{"Id":"test-container","State":{"Status":"running","Running":true},"NetworkSettings":{"Ports":{"80/tcp":[{"HostIp":"10.245.0.1","HostPort":"40000"}]}}}`))
		default:
			t.Errorf("unexpected Docker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	server := httptest.NewServer(handler)
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if err := rt.ConfigureMesh(t.Context(), "10.246.0.0/24", "10.245.0.1"); err != nil {
		t.Fatal(err)
	}
	_, port, err := rt.RunContainer(context.Background(), &pb.Placement{
		AppId: "app", PlacementId: "placement", Spec: &pb.PlacementSpec{Image: "image:test", InternalPort: 80, ConfigVersion: 1},
	}, nil)
	if err != nil || port != 40000 {
		t.Fatalf("run container: port=%d, error=%v", port, err)
	}
	bindings := created.HostConfig.PortBindings["80/tcp"]
	if created.HostConfig.NetworkMode != meshNetworkName || len(bindings) != 1 || bindings[0].HostIP != "10.245.0.1" {
		t.Fatalf("container not restricted to mesh: %+v", created.HostConfig)
	}
}

func TestConfigureMeshCreatesManagedBridge(t *testing.T) {
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, iface := range interfaces {
		if iface.Name == "vira-br0" {
			t.Skip("test requires no pre-existing bridge with the managed name")
		}
	}
	created := false
	var options client.NetworkCreateOptions
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/networks/vira-mesh"):
			if !created {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"message":"network not found"}`))
				return
			}
			_ = json.NewEncoder(w).Encode(network.Inspect{Network: network.Network{
				Driver: options.Driver, Labels: options.Labels, Options: options.Options, IPAM: *options.IPAM,
			}})
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/networks/create"):
			if err := json.NewDecoder(r.Body).Decode(&options); err != nil {
				t.Error(err)
			}
			created = true
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"Id":"network-id"}`))
		default:
			t.Errorf("unexpected Docker request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if err := rt.ConfigureMesh(t.Context(), "10.246.1.0/24", "10.245.0.2"); err != nil {
		t.Fatal(err)
	}
	if !created || options.Driver != "bridge" || options.Labels["vira-infra.managed"] != "true" ||
		options.Options["com.docker.network.bridge.name"] != "vira-br0" ||
		options.Options["com.docker.network.bridge.enable_ip_masquerade"] != "false" ||
		len(options.IPAM.Config) != 1 || options.IPAM.Config[0].Subnet.String() != "10.246.1.0/24" {
		t.Fatalf("unexpected Docker bridge configuration: %+v", options)
	}
}
