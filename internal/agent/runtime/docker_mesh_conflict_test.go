package runtime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func TestConfigureMeshRejectsForeignNetwork(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected network modification: %s %s", r.Method, r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Name":"vira-mesh","Driver":"bridge","Labels":{"owner":"other"}}`))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if err := rt.ConfigureMesh(t.Context(), "10.246.0.0/24", "10.245.0.1"); err == nil {
		t.Fatal("foreign network should not be adopted")
	}
}
