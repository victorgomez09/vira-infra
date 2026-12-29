package runtime

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/moby/moby/client"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestDockerJobRunsWithoutPublishedPortAndRetainsExit(t *testing.T) {
	var created struct {
		Image      string
		Entrypoint []string
		Labels     map[string]string
		HostConfig struct {
			PortBindings map[string]any
			AutoRemove   bool
			Binds        []string
		}
	}
	started := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/create"):
			if err := json.NewDecoder(r.Body).Decode(&created); err != nil {
				t.Error(err)
			}
			_, _ = w.Write([]byte(`{"Id":"container-id","Warnings":[]}`))
		case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/containers/container-id/start"):
			started = true
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/containers/vira-job-run-1/json"):
			_, _ = w.Write([]byte(`{"Id":"container-id","State":{"Status":"exited","ExitCode":7},"Config":{"Labels":{"vira.job.run_id":"run-1"}}}`))
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	job := &pb.JobAssignment{Id: "run-1", Image: "image:v1", Command: []string{"sh", "-c", "exit 7"},
		CpuMillicores: 100, MemoryBytes: 67108864}
	mounts := []secrets.VolumeBinding{{HostPath: "/tmp/secret", ContainerPath: "/run/secret"}}
	if err := rt.CreateJob(t.Context(), job, mounts); err != nil {
		t.Fatal(err)
	}
	if !started || created.Image != job.Image || len(created.Entrypoint) != 3 ||
		created.Labels["vira.job.run_id"] != job.Id || created.Labels["paas.managed"] != "" ||
		len(created.HostConfig.PortBindings) != 0 || created.HostConfig.AutoRemove ||
		len(created.HostConfig.Binds) != 1 || created.HostConfig.Binds[0] != "/tmp/secret:/run/secret:ro" {
		t.Fatalf("unexpected Docker job configuration: %+v", created)
	}
	result, err := rt.InspectJob(t.Context(), job.Id)
	if err != nil || result.ID != "container-id" || result.State != "exited" || result.ExitCode != 7 {
		t.Fatalf("unexpected retained result: %+v %v", result, err)
	}
}

func TestDockerJobMissingContainerIsIdempotent(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"message":"No such container"}`))
	}))
	defer server.Close()
	cli, err := client.New(client.WithHost(strings.Replace(server.URL, "http://", "tcp://", 1)), client.WithAPIVersion("1.47"))
	if err != nil {
		t.Fatal(err)
	}
	rt := &DockerRuntime{cli: cli}
	if _, err := rt.InspectJob(t.Context(), "run-1"); !errors.Is(err, ErrJobContainerNotFound) {
		t.Fatalf("missing job container: %v", err)
	}
	if err := rt.RemoveJob(t.Context(), "container-id"); err != nil {
		t.Fatalf("remove missing container: %v", err)
	}
}

func TestNewDockerRuntimeUsesConfiguredDockerHost(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/_ping") {
			t.Errorf("unexpected Docker request: %s", r.URL.Path)
		}
		w.Header().Set("API-Version", "1.47")
		_, _ = w.Write([]byte("OK"))
	}))
	defer server.Close()
	t.Setenv("DOCKER_HOST", strings.Replace(server.URL, "http://", "tcp://", 1))
	t.Setenv("DOCKER_API_VERSION", "")
	t.Setenv("DOCKER_CERT_PATH", "")
	t.Setenv("DOCKER_TLS_VERIFY", "")
	if _, err := NewDockerRuntime(); err != nil {
		t.Fatalf("configured Docker host was not used: %v", err)
	}
}
