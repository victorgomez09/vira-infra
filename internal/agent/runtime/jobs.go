package runtime

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	"github.com/containerd/errdefs"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/client"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

var (
	ErrJobContainerNotFound = errors.New("job container not found")
	jobRunID                = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

type JobContainer struct {
	ID       string
	State    string
	ExitCode int
}

func (d *DockerRuntime) InspectJob(ctx context.Context, runID string) (JobContainer, error) {
	if !jobRunID.MatchString(runID) {
		return JobContainer{}, errors.New("invalid job run ID")
	}
	res, err := d.cli.ContainerInspect(ctx, "vira-job-"+runID, client.ContainerInspectOptions{})
	if errdefs.IsNotFound(err) {
		return JobContainer{}, ErrJobContainerNotFound
	}
	if err != nil {
		return JobContainer{}, fmt.Errorf("inspect job container: %w", err)
	}
	c := res.Container
	if c.Config == nil || c.Config.Labels["vira.job.run_id"] != runID || c.State == nil {
		return JobContainer{}, errors.New("job container has invalid ownership or state")
	}
	return JobContainer{ID: c.ID, State: string(c.State.Status), ExitCode: c.State.ExitCode}, nil
}

func (d *DockerRuntime) RemoveJob(ctx context.Context, containerID string) error {
	_, err := d.cli.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{})
	if err != nil && !errdefs.IsNotFound(err) {
		return fmt.Errorf("remove finished job container: %w", err)
	}
	return nil
}

// CreateJob retains the container after it exits so its result survives agent
// restarts and can be acknowledged by the control plane.
func (d *DockerRuntime) CreateJob(ctx context.Context, job *pb.JobAssignment, secretMounts []secrets.VolumeBinding) error {
	if job == nil || !jobRunID.MatchString(job.Id) || strings.TrimSpace(job.Image) == "" ||
		len(job.Command) == 0 || strings.TrimSpace(job.Command[0]) == "" ||
		job.CpuMillicores == 0 || job.CpuMillicores > math.MaxInt64/1_000_000 ||
		job.MemoryBytes == 0 || job.MemoryBytes > math.MaxInt64 {
		return errors.New("invalid job assignment")
	}
	for _, arg := range job.Command {
		if strings.ContainsRune(arg, 0) {
			return errors.New("invalid job command")
		}
	}
	binds := make([]string, 0, len(secretMounts)+len(job.Volumes))
	for _, mount := range secretMounts {
		if mount.HostPath == "" || strings.ContainsAny(mount.HostPath, ":\x00\r\n") || !validContainerMountPath(mount.ContainerPath) {
			return errors.New("invalid job secret mount")
		}
		binds = append(binds, mount.HostPath+":"+mount.ContainerPath+":ro")
	}
	for _, mount := range job.Volumes {
		if mount == nil || mount.HostPath != "" || mount.VolumeName == "" {
			return errors.New("invalid job volume")
		}
		source, err := d.prepareGlusterVolume(job.StorageOwner, mount)
		if err != nil {
			return err
		}
		bind := source + ":" + mount.ContainerPath
		if mount.ReadOnly {
			bind += ":ro"
		}
		binds = append(binds, bind)
	}
	env := make([]string, 0, len(job.EnvVars))
	for _, key := range slices.Sorted(maps.Keys(job.EnvVars)) {
		if key == "" || strings.ContainsAny(key, "=\x00") || strings.ContainsRune(job.EnvVars[key], 0) {
			return errors.New("invalid job environment")
		}
		env = append(env, key+"="+job.EnvVars[key])
	}
	host := &container.HostConfig{
		NanoCPUs: int64(job.CpuMillicores) * 1_000_000, Memory: int64(job.MemoryBytes),
		MemorySwap: int64(job.MemoryBytes), Binds: binds,
		LogConfig: container.LogConfig{Type: "json-file", Config: map[string]string{"max-size": "10m", "max-file": "3"}},
	}
	if d.meshIP.IsValid() {
		host.NetworkMode = container.NetworkMode(meshNetworkName)
		if d.internalDNS.IsValid() {
			host.DNS = append(host.DNS, d.internalDNS)
		}
	}
	created, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: "vira-job-" + job.Id,
		Config: &container.Config{
			Image: job.Image, Entrypoint: job.Command, Cmd: []string{}, Env: env,
			Labels: map[string]string{"vira.job.run_id": job.Id},
		},
		HostConfig: host,
	})
	if err != nil {
		return fmt.Errorf("create job container: %w", err)
	}
	if _, err := d.cli.ContainerStart(ctx, created.ID, client.ContainerStartOptions{}); err != nil {
		return fmt.Errorf("start job container %s: %w", created.ID, err)
	}
	return nil
}
