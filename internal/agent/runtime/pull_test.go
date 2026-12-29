package runtime

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"
)

func TestPullImageAlwaysContactsRegistry(t *testing.T) {
	t.Setenv("PRIVATE_REGISTRY", "")
	pulls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/images/create") {
			t.Errorf("unexpected Docker request %s %s", r.Method, r.URL.Path)
		}
		pulls++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte("{\"status\":\"downloaded\"}\n"))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	for range 2 {
		if err := rt.PullImage(t.Context(), "example:latest"); err != nil {
			t.Fatal(err)
		}
	}
	if pulls != 2 {
		t.Fatalf("expected two registry pulls, got %d", pulls)
	}
}
