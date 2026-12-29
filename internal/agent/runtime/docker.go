package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/distribution/reference"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/network"
	"github.com/moby/moby/client"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// ErrCPUSamplePending indicates that a container has only one CPU stats sample so far.
var ErrCPUSamplePending = errors.New("CPU usage requires a previous sample")

const portWaitTimeout = 15 * time.Second

type ManagedContainer struct {
	ContainerID   string
	PlacementID   string
	AppID         string
	ConfigVersion uint32
	State         string
	HostPort      uint32
	ContainerIP   string
}

type DockerRuntime struct {
	cli               *client.Client
	cpuMu             sync.Mutex
	cpuSamples        map[string]container.CPUStats
	meshIP            netip.Addr
	meshGateway       netip.Addr
	internalDNS       netip.Addr
	sharedStorageRoot string
	allowLocalStorage bool
}

const meshNetworkName = "vira-mesh"

func NewDockerRuntime() (*DockerRuntime, error) {
	cli, err := client.New(client.FromEnv)
	if err != nil {
		return nil, err
	}

	_, err = cli.Ping(context.Background(), client.PingOptions{})
	if err != nil {
		return nil, err
	}

	sharedStorageRoot := os.Getenv("SHARED_STORAGE_ROOT")
	if sharedStorageRoot == "" {
		sharedStorageRoot = "/var/lib/paas/shared-storage"
	}
	allowLocalStorage := false
	if raw := os.Getenv("ALLOW_LOCAL_SHARED_STORAGE"); raw != "" {
		var err error
		allowLocalStorage, err = strconv.ParseBool(raw)
		if err != nil {
			return nil, fmt.Errorf("invalid ALLOW_LOCAL_SHARED_STORAGE: %w", err)
		}
	}
	return &DockerRuntime{cli: cli, sharedStorageRoot: sharedStorageRoot, allowLocalStorage: allowLocalStorage}, nil
}

func (d *DockerRuntime) EnsureImage(ctx context.Context, imageRef string) error {
	if _, err := d.cli.ImageInspect(ctx, imageRef); err == nil {
		return nil
	}
	return d.PullImage(ctx, imageRef)
}

func (d *DockerRuntime) PullImage(ctx context.Context, imageRef string) error {
	if registry := os.Getenv("PRIVATE_REGISTRY"); registry != "" {
		named, err := reference.ParseNormalizedNamed(imageRef)
		if err != nil {
			return fmt.Errorf("parse image reference: %w", err)
		}
		if reference.Domain(named) == registry {
			cmd := exec.CommandContext(ctx, "docker", "pull", imageRef)
			cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
			if err := cmd.Run(); err != nil {
				return fmt.Errorf("pull private image: %w", err)
			}
			return nil
		}
	}
	reader, err := d.cli.ImagePull(ctx, imageRef, client.ImagePullOptions{})
	if err != nil {
		return err
	}
	defer reader.Close()

	// Print pull progress, consuming the stream until the pull finishes
	var lastID string
	for msg, err := range reader.JSONMessages(ctx) {
		if err != nil {
			return err
		}
		if msg.Error != nil {
			return fmt.Errorf("pulling %s: %s", imageRef, msg.Error.Message)
		}
		line := msg.Status
		if msg.ID != "" {
			line = msg.ID + ": " + line
		}
		if msg.Progress != nil && msg.Progress.Total > 0 {
			line += fmt.Sprintf(" %d/%d", msg.Progress.Current, msg.Progress.Total)
		}
		if line != lastID {
			fmt.Println(line)
			lastID = line
		}
	}

	return nil
}

func (d *DockerRuntime) ListManaged(ctx context.Context) ([]ManagedContainer, error) {
	var filters = client.Filters{}
	filters.Add("label", "paas.managed=true")
	containerList, err := d.cli.ContainerList(ctx, client.ContainerListOptions{All: true, Filters: filters})
	if err != nil {
		fmt.Printf("err: %v\n", err)
		return nil, err
	}

	var managed []ManagedContainer
	for _, c := range containerList.Items {
		if c.Labels["paas.managed"] == "true" {
			hostPort := uint32(0)
			if raw := c.Labels["paas.service.port"]; raw != "" {
				port, err := strconv.ParseUint(raw, 10, 16)
				protocol := c.Labels["paas.service.protocol"]
				if err != nil || port == 0 || (protocol != "tcp" && protocol != "udp") {
					return nil, fmt.Errorf("container %s has invalid service port labels", c.ID)
				}
				for _, binding := range c.Ports {
					if uint64(binding.PrivatePort) == port && binding.Type == protocol && binding.PublicPort != 0 {
						hostPort = uint32(binding.PublicPort)
						break
					}
				}
			} else if len(c.Ports) > 0 {
				hostPort = uint32(c.Ports[0].PublicPort)
			}
			configVersion, _ := strconv.Atoi(c.Labels["paas.config.version"])
			containerIP := ""
			if c.NetworkSettings != nil {
				if endpoint := c.NetworkSettings.Networks[meshNetworkName]; endpoint != nil && endpoint.IPAddress.IsValid() {
					containerIP = endpoint.IPAddress.String()
				}
			}
			managed = append(managed, ManagedContainer{
				ContainerID:   c.ID,
				PlacementID:   c.Labels["paas.placement.id"],
				AppID:         c.Labels["paas.app.id"],
				ConfigVersion: uint32(configVersion),
				State:         string(c.State), // "running", "exited", ... (c.Status is a human-readable string)
				HostPort:      hostPort,
				ContainerIP:   containerIP,
			})
		}
	}
	d.cpuMu.Lock()
	active := make(map[string]bool, len(managed))
	for _, c := range managed {
		active[c.ContainerID] = true
	}
	for id := range d.cpuSamples {
		if !active[id] {
			delete(d.cpuSamples, id)
		}
	}
	d.cpuMu.Unlock()
	return managed, nil
}

func (d *DockerRuntime) RunContainer(ctx context.Context, placement *pb.Placement, secretMounts []secrets.VolumeBinding) (containerID string, hostPort uint32, err error) {
	containerName := fmt.Sprintf("paas-%s-%s-v%d", placement.AppId, placement.PlacementId, placement.Spec.ConfigVersion)
	containerJSON, err := d.cli.ContainerInspect(ctx, containerName, client.ContainerInspectOptions{})
	if err == nil && containerJSON.Container.State != nil && containerJSON.Container.State.Status == "exited" {
		_, err = d.cli.ContainerRemove(ctx, containerName, client.ContainerRemoveOptions{Force: true})
		if err != nil {
			return "", 0, err
		}
	}

	var labels = map[string]string{
		"paas.managed":        "true",
		"paas.placement.id":   placement.PlacementId,
		"paas.app.id":         placement.AppId,
		"paas.config.version": strconv.Itoa(int(placement.Spec.ConfigVersion)),
	}

	protocol := placement.Spec.TransportProtocol
	if protocol == "" {
		protocol = "tcp"
	}
	if protocol != "tcp" && protocol != "udp" {
		return "", 0, fmt.Errorf("unsupported transport protocol %q", protocol)
	}
	if (protocol == "udp" || placement.Spec.HealthPort != 0 || (placement.Spec.RouteManaged && placement.Spec.TransportProtocol != "")) && !d.meshIP.IsValid() {
		return "", 0, errors.New("L4 services require a managed mesh")
	}
	labels["paas.service.port"] = strconv.FormatUint(uint64(placement.Spec.InternalPort), 10)
	labels["paas.service.protocol"] = protocol
	containerPort, err := network.ParsePort(strconv.Itoa(int(placement.Spec.InternalPort)) + "/" + protocol)
	if err != nil {
		return "", 0, err
	}

	var secrests []string
	for _, mount := range secretMounts {
		secrests = append(secrests, fmt.Sprintf("%s:%s:ro", mount.HostPath, mount.ContainerPath))
	}
	var volumes []string
	for _, mount := range placement.Spec.Volumes {
		if mount == nil {
			return "", 0, fmt.Errorf("nil volume mount")
		}
		source := mount.HostPath
		if mount.VolumeName != "" {
			if mount.HostPath != "" {
				return "", 0, fmt.Errorf("volume %q has both a Gluster name and host path", mount.VolumeName)
			}
			source, err = d.prepareGlusterVolume(placement.AppId, mount)
			if err != nil {
				return "", 0, err
			}
		}
		if source == "" {
			return "", 0, fmt.Errorf("volume mount for %q has no source", mount.ContainerPath)
		}
		isReadOnly := ""
		if mount.ReadOnly {
			isReadOnly = ":ro"
		}
		volumes = append(volumes, fmt.Sprintf("%s:%s%s", source, mount.ContainerPath, isReadOnly))
	}

	containerConfig := &container.HostConfig{
		PortBindings: network.PortMap{
			containerPort: []network.PortBinding{
				{
					HostIP:   netip.MustParseAddr("127.0.0.1"),
					HostPort: "0",
				},
			},
		},
		NanoCPUs:   int64(placement.Spec.CpuMillicores) * 1_000_000,
		Memory:     int64(placement.Spec.MemoryBytes),
		MemorySwap: int64(placement.Spec.MemoryBytes), // Al igualarlo desactiva el swap para evitar que se congele por trashing en dispositivos con poca memoria
		Binds:      append(secrests, volumes...),
		LogConfig: container.LogConfig{
			Type: "json-file",
			Config: map[string]string{
				"max-size": "10m",
				"max-file": "3",
			},
		},
	}
	if !d.meshIP.IsValid() && placement.Spec.RouteManaged {
		containerConfig.PortBindings[containerPort][0].HostIP = netip.IPv4Unspecified()
	}
	if d.meshIP.IsValid() {
		containerConfig.NetworkMode = container.NetworkMode(meshNetworkName)
		containerConfig.PortBindings[containerPort][0].HostIP = d.meshIP
		if d.internalDNS.IsValid() {
			containerConfig.DNS = []netip.Addr{d.internalDNS}
		}
	}

	env := make([]string, 0, len(placement.Spec.EnvVars))
	for _, key := range slices.Sorted(maps.Keys(placement.Spec.EnvVars)) {
		env = append(env, key+"="+placement.Spec.EnvVars[key])
	}
	ctn, err := d.cli.ContainerCreate(ctx, client.ContainerCreateOptions{
		Name: containerName,
		Config: &container.Config{
			Image:        placement.Spec.Image,
			Env:          env,
			Labels:       labels,
			ExposedPorts: network.PortSet{containerPort: struct{}{}},
		},
		HostConfig: containerConfig,
	})
	if err != nil {
		return "", 0, err
	}

	_, err = d.cli.ContainerStart(ctx, ctn.ID, client.ContainerStartOptions{})
	if err != nil {
		return "", 0, err
	}

	deployedPort, err := d.waitForHostPort(ctx, ctn.ID, containerPort, portWaitTimeout)
	if err != nil {
		return "", 0, fmt.Errorf("container %s: %w", containerName, err)
	}

	return ctn.ID, deployedPort, nil
}

// waitForHostPort polls the container until Docker reports its published host port.
// It fails early if the container stops running, and after timeout otherwise.
func (d *DockerRuntime) waitForHostPort(ctx context.Context, containerID string, port network.Port, timeout time.Duration) (uint32, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()

	for {
		res, err := d.cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
		if err != nil {
			return 0, err
		}

		state := res.Container.State
		if state != nil && !state.Running && state.Status != "created" {
			return 0, fmt.Errorf("stopped before publishing port %s (state: %s, exit code: %d)", port, state.Status, state.ExitCode)
		}

		if ns := res.Container.NetworkSettings; ns != nil {
			if bindings := ns.Ports[port]; len(bindings) > 0 && bindings[0].HostPort != "" {
				hp, err := strconv.ParseUint(bindings[0].HostPort, 10, 32)
				if err != nil {
					return 0, err
				}
				return uint32(hp), nil
			}
		}

		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("timed out waiting for host port of %s: %w", port, ctx.Err())
		case <-ticker.C:
		}
	}
}

func (d *DockerRuntime) StopContainer(ctx context.Context, containerID string) error {
	_, err := d.cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		return err
	}

	_, err = d.cli.ContainerStop(ctx, containerID, client.ContainerStopOptions{})
	return err
}

func (d *DockerRuntime) StopAndRemoveContainer(ctx context.Context, containerID string) error {
	if err := d.StopContainer(ctx, containerID); err != nil {
		return err
	}
	d.cpuMu.Lock()
	delete(d.cpuSamples, containerID)
	d.cpuMu.Unlock()
	_, err := d.cli.ContainerRemove(ctx, containerID, client.ContainerRemoveOptions{})
	return err
}

func (d *DockerRuntime) GetContainerStats(ctx context.Context, containerID string) (cpuPercent float64, memoryUsage uint64, memoryLimit uint64, err error) {
	stats, err := d.cli.ContainerStats(ctx, containerID, client.ContainerStatsOptions{Stream: false})
	if err != nil {
		return 0, 0, 0, err
	}
	defer stats.Body.Close()

	var raw json.RawMessage
	if err := json.NewDecoder(stats.Body).Decode(&raw); err != nil {
		return 0, 0, 0, err
	}
	var v container.StatsResponse
	if err := json.Unmarshal(raw, &v); err != nil {
		return 0, 0, 0, err
	}
	var fields struct {
		Memory struct {
			Usage *uint64 `json:"usage"`
		} `json:"memory_stats"`
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		return 0, 0, 0, err
	}
	if fields.Memory.Usage == nil {
		return 0, 0, 0, errors.New("Docker memory sample is missing usage")
	}

	d.cpuMu.Lock()
	defer d.cpuMu.Unlock()
	if d.cpuSamples == nil {
		d.cpuSamples = make(map[string]container.CPUStats)
	}
	previous, found := d.cpuSamples[containerID]
	d.cpuSamples[containerID] = v.CPUStats
	memoryUsage = memoryWorkingSet(v.MemoryStats)
	if !found {
		return 0, memoryUsage, v.MemoryStats.Limit, ErrCPUSamplePending
	}
	cpuPercent, err = cpuUsagePercent(previous, v.CPUStats)
	return cpuPercent, memoryUsage, v.MemoryStats.Limit, err
}

func memoryWorkingSet(stats container.MemoryStats) uint64 {
	inactive, ok := stats.Stats["total_inactive_file"]
	if !ok {
		inactive = stats.Stats["inactive_file"]
	}
	if inactive >= stats.Usage {
		return 0
	}
	return stats.Usage - inactive
}

func cpuUsagePercent(previous, current container.CPUStats) (float64, error) {
	cpus := current.OnlineCPUs
	if cpus == 0 {
		cpus = uint32(len(current.CPUUsage.PercpuUsage))
	}
	if cpus == 0 || current.SystemUsage <= previous.SystemUsage ||
		current.CPUUsage.TotalUsage < previous.CPUUsage.TotalUsage {
		return 0, fmt.Errorf("invalid Docker CPU sample")
	}
	used := current.CPUUsage.TotalUsage - previous.CPUUsage.TotalUsage
	total := current.SystemUsage - previous.SystemUsage
	return float64(used) / float64(total) * float64(cpus) * 100, nil
}

func (d *DockerRuntime) StreamContainerLogs(ctx context.Context, containerID string, follow bool) (io.ReadCloser, error) {
	logOptions := client.ContainerLogsOptions{
		ShowStdout: true,
		ShowStderr: true,
		Follow:     follow,
	}
	return d.cli.ContainerLogs(ctx, containerID, logOptions)
}

// StreamLogs follows the container logs and sends every line to out as a LogChunk,
// until ctx is cancelled, the container stops or the log stream breaks.
func (d *DockerRuntime) StreamLogs(ctx context.Context, placementID, containerID string, out chan<- *pb.LogChunk) error {
	logs, err := d.StreamContainerLogs(ctx, containerID, true)
	if err != nil {
		return err
	}
	defer logs.Close()

	// Docker multiplexes stdout and stderr in a single stream
	stdoutR, stdoutW := io.Pipe()
	stderrR, stderrW := io.Pipe()
	go func() {
		_, err := stdcopy.StdCopy(stdoutW, stderrW, logs)
		stdoutW.CloseWithError(err)
		stderrW.CloseWithError(err)
	}()

	var wg sync.WaitGroup
	scannerErrCh := make(chan error, 2)
	forward := func(r io.Reader, streamType string) {
		defer wg.Done()
		scanner := bufio.NewScanner(r)
		scanner.Buffer(make([]byte, 64*1024), 1024*1024)
		for scanner.Scan() {
			chunk := &pb.LogChunk{PlacementId: placementID, StreamType: streamType, Line: scanner.Text()}
			select {
			case out <- chunk:
			case <-ctx.Done():
				return
			}
		}
		if err := scanner.Err(); err != nil {
			scannerErrCh <- err
		}
	}
	wg.Add(2)
	go forward(stdoutR, "stdout")
	go forward(stderrR, "stderr")
	wg.Wait()
	close(scannerErrCh)

	if err := ctx.Err(); err != nil {
		return err
	}
	for err := range scannerErrCh {
		return err
	}
	return nil
}
