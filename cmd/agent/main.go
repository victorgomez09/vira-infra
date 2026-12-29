package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/agent/discovery"
	"github.com/victorgomez09/vira-infra/internal/agent/gluster"
	"github.com/victorgomez09/vira-infra/internal/agent/health"
	"github.com/victorgomez09/vira-infra/internal/agent/mesh"
	"github.com/victorgomez09/vira-infra/internal/agent/reconciler"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	"github.com/victorgomez09/vira-infra/internal/agent/telemetry"
	"github.com/victorgomez09/vira-infra/internal/envfile"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/keepalive"
)

const (
	reconnectBackoffMin = 3 * time.Second
	reconnectBackoffMax = 30 * time.Second
	heartbeatInterval   = 5 * time.Second
	handshakeTimeout    = 10 * time.Second
	controlPlaneTimeout = 30 * time.Second
	fenceRetryInterval  = 3 * time.Second
)

func main() {
	values, _, err := envfile.Read("agent.env")
	if err != nil {
		log.Fatal(err)
	}
	if err := configureRuntimeEnv(values); err != nil {
		log.Fatal(err)
	}
	getenv := func(key string) string { return envfile.Value(values, key) }
	addr, token, wgIP := getenv("CONTROL_PLANE_ADDR"), getenv("JOIN_TOKEN"), getenv("WG_IP")
	if addr == "" || token == "" {
		log.Fatal("CONTROL_PLANE_ADDR and JOIN_TOKEN must be set")
	}
	meshEnabled := false
	if value := getenv("MESH_ENABLED"); value != "" {
		var err error
		meshEnabled, err = strconv.ParseBool(value)
		if err != nil {
			log.Fatalf("invalid MESH_ENABLED: %v", err)
		}
	}
	if !meshEnabled {
		if _, err := netip.ParseAddr(wgIP); err != nil {
			log.Fatal("WG_IP must be a valid WireGuard IP address")
		}
	} else if getenv("CONTROL_PLANE_CA") == "" {
		log.Fatal("MESH_ENABLED requires CONTROL_PLANE_CA")
	}
	transport, err := controlCredentials(getenv("CONTROL_PLANE_CA"))
	if err != nil {
		log.Fatalf("configure control plane transport: %v", err)
	}
	selfFencing := false
	if value := getenv("SELF_FENCING"); value != "" {
		var err error
		selfFencing, err = strconv.ParseBool(value)
		if err != nil {
			log.Fatalf("invalid SELF_FENCING: %v", err)
		}
	}
	if meshEnabled {
		available, err := strconv.ParseBool(defaultValue(getenv("MESH_AVAILABILITY_MODE"), "false"))
		if err != nil {
			log.Fatalf("invalid MESH_AVAILABILITY_MODE: %v", err)
		}
		if available && selfFencing {
			log.Fatal("MESH_AVAILABILITY_MODE cannot be combined with SELF_FENCING=true")
		}
		selfFencing = !available
		if available {
			log.Print("WARNING: availability mode can create duplicate replicas and corrupt shared data")
		}
	}

	DATA_DIR := getenv("DATA_DIR")
	if DATA_DIR == "" {
		DATA_DIR = "/var/lib/paas"
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// 2. Persistent node identity, if node restarts, it should retain its identity.
	nodeID, err := loadNodeID(DATA_DIR)
	if err != nil {
		log.Fatalf("failed to initialize node identity: %v", err)
	}
	// get hostname and goarch or the handshake
	hostname, err := os.Hostname()
	if err != nil {
		panic(err)
	}

	// 3. deacouple worker initialization from main logic, prepare for handshake with control plane
	sharedStorageRoot := defaultValue(getenv("SHARED_STORAGE_ROOT"), "/var/lib/paas/shared-storage")
	if glusterSource := getenv("GLUSTER_SOURCE"); glusterSource != "" {
		if err := gluster.EnsureMount(ctx, glusterSource, sharedStorageRoot, getenv("GLUSTER_BACKUP_SERVERS")); err != nil {
			log.Fatalf("mount glusterfs %q at %q: %v", glusterSource, sharedStorageRoot, err)
		}
		log.Printf("glusterfs mounted: source=%s root=%s", glusterSource, sharedStorageRoot)
	}
	sm, err := secrets.NewManager("/dev/shm/paas")
	if err != nil {
		panic(err)
	}
	rt, err := runtime.NewDockerRuntime()
	if err != nil {
		panic(err)
	}
	prober := health.NewProber()
	re := reconciler.NewReconciler(rt, sm, prober)

	var meshSession *managedMesh
	dnsEnabled, err := strconv.ParseBool(defaultValue(getenv("INTERNAL_DNS_ENABLED"), "false"))
	if err != nil {
		log.Fatalf("invalid INTERNAL_DNS_ENABLED: %v", err)
	}
	if dnsEnabled && !meshEnabled {
		log.Fatal("INTERNAL_DNS_ENABLED requires MESH_ENABLED")
	}
	if meshEnabled {
		port, err := mesh.ParsePort(getenv("WG_PORT"))
		if err != nil {
			log.Fatal(err)
		}
		meshSession, err = startManagedMesh(ctx, addr, nodeID, token, getenv("WG_ENDPOINT_IP"), DATA_DIR, port, transport, re, rt)
		if err != nil {
			log.Fatalf("initialize managed mesh: %v", err)
		}
		defer func() {
			if err := meshSession.Close(); err != nil {
				log.Printf("close mesh session: %v", err)
			}
		}()
		wgIP = meshSession.state.NodeIp
		prober.SetHost(wgIP)
		if dnsEnabled {
			if !meshSession.state.ServiceCatalog {
				log.Fatal("control plane does not support internal DNS")
			}
			gateway, err := rt.EnableInternalDNS()
			if err != nil {
				log.Fatal(err)
			}
			subnet, err := netip.ParsePrefix(meshSession.state.ContainerSubnet)
			if err != nil || !subnet.Contains(gateway) {
				log.Fatal("Docker gateway is outside the managed subnet")
			}
			pool, err := netip.ParsePrefix(meshSession.state.ContainerPool)
			if err != nil {
				log.Fatalf("invalid container pool: %v", err)
			}
			upstream, err := dnsUpstreams(getenv("INTERNAL_DNS_UPSTREAM"), gateway.String())
			if err != nil {
				log.Fatal(err)
			}
			resolver, err := discovery.Start(net.JoinHostPort(gateway.String(), "53"), subnet, pool, upstream)
			if err != nil {
				log.Fatal(err)
			}
			if err := resolver.Update(meshSession.state.Services); err != nil {
				log.Fatal(err)
			}
			meshSession.dns = resolver
			defer func() {
				if err := resolver.Close(); err != nil {
					log.Printf("close internal DNS: %v", err)
				}
			}()
		}
		go meshSession.watch(ctx, stop)
	}

	go prober.Start(ctx, 5*time.Second)
	go re.Start(ctx, 3*time.Second)

	// 4. gRPC reconnection loop
	handshake := &pb.Handshake{
		NodeId:            nodeID,
		JoinToken:         token,
		Hostname:          hostname,
		WgIp:              wgIP,
		Arch:              goruntime.GOARCH,
		SelfFencing:       selfFencing,
		RouteCoordination: true,
		TcpHealth:         true,
		L4Services:        meshEnabled,
		Jobs:              getenv("CONTROL_PLANE_CA") != "",
		ImagePull:         true,
	}
	if handshake.Jobs {
		jobDone := make(chan struct{})
		go func() {
			defer close(jobDone)
			runJobWorker(ctx, addr, DATA_DIR, &pb.JobAgent{NodeId: nodeID, Token: token}, transport, rt, sm)
		}()
		defer func() { <-jobDone }()
	}
	if registry := getenv("BUILD_REGISTRY"); registry != "" {
		if getenv("CONTROL_PLANE_CA") == "" {
			log.Fatal("BUILD_REGISTRY requires CONTROL_PLANE_CA")
		}
		for _, name := range []string{"git", "nixpacks", "docker"} {
			if _, err := exec.LookPath(name); err != nil {
				log.Fatalf("build worker requires %s: %v", name, err)
			}
		}
		buildDone := make(chan struct{})
		go func() {
			defer close(buildDone)
			runBuildWorker(ctx, addr, &pb.BuildAgent{
				NodeId: nodeID, Token: token, Arch: goruntime.GOARCH, Registry: registry, SourceSelection: true,
			}, transport)
		}()
		defer func() { <-buildDone }()
	}
	runUplink(ctx, addr, handshake, re, rt, transport)
}

func configureRuntimeEnv(values map[string]string) error {
	for _, key := range []string{
		"SHARED_STORAGE_ROOT", "ALLOW_LOCAL_SHARED_STORAGE", "PRIVATE_REGISTRY", "DOCKER_HOST", "DOCKER_API_VERSION",
		"DOCKER_CONFIG", "DOCKER_TLS_VERIFY", "DOCKER_CERT_PATH",
	} {
		if value := values[key]; value != "" {
			if _, exists := os.LookupEnv(key); !exists {
				if err := os.Setenv(key, value); err != nil {
					return fmt.Errorf("configure %s: %w", key, err)
				}
			}
		}
	}
	return nil
}

func controlCredentials(caFile string) (credentials.TransportCredentials, error) {
	if caFile == "" {
		return insecure.NewCredentials(), nil
	}
	creds, err := credentials.NewClientTLSFromFile(caFile, "")
	if err != nil {
		return nil, fmt.Errorf("load control plane CA %q: %w", caFile, err)
	}
	return creds, nil
}

func loadNodeID(dataDir string) (string, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return "", fmt.Errorf("create data directory %q: %w", dataDir, err)
	}

	nodeIDFile := filepath.Join(dataDir, "node_id")
	data, err := os.ReadFile(nodeIDFile)
	if err == nil {
		return string(data), nil
	}
	if !os.IsNotExist(err) {
		return "", fmt.Errorf("read node identity %q: %w", nodeIDFile, err)
	}

	nodeID := uuid.New().String()
	if err := os.WriteFile(nodeIDFile, []byte(nodeID), 0600); err != nil {
		return "", fmt.Errorf("write node identity %q: %w", nodeIDFile, err)
	}
	return nodeID, nil
}

// runUplink keeps a StreamSync stream open with the control plane until ctx is cancelled,
// reconnecting with exponential backoff (3s -> 6s -> ... max 30s).
func runUplink(ctx context.Context, addr string, handshake *pb.Handshake, re *reconciler.Reconciler, rt *runtime.DockerRuntime, transport credentials.TransportCredentials) {
	backoff := reconnectBackoffMin
	if handshake.SelfFencing {
		defer func() {
			shutdown, cancel := context.WithTimeout(context.Background(), controlPlaneTimeout)
			defer cancel()
			if err := re.Fence(shutdown); err != nil {
				log.Printf("failed to fence managed containers on shutdown: %v", err)
			}
		}()
	}

	for ctx.Err() == nil {
		if handshake.SelfFencing {
			if err := re.Fence(ctx); err != nil {
				log.Printf("failed to fence managed containers: %v; retrying", err)
				select {
				case <-ctx.Done():
					return
				case <-time.After(fenceRetryInterval):
				}
				continue
			}
		}
		handshaken, err := connectOnce(ctx, addr, handshake, re, rt, transport)
		if ctx.Err() != nil {
			return
		}
		if handshaken {
			backoff = reconnectBackoffMin // the connection was healthy, start over
		}
		if handshake.SelfFencing {
			if err := re.Fence(ctx); err != nil {
				log.Printf("failed to fence managed containers: %v; retrying", err)
				continue
			}
		}
		log.Printf("uplink to %s lost: %v; retrying in %s", addr, err, backoff)

		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, reconnectBackoffMax)
	}
}

// connectOnce opens one stream, sends the handshake and serves it until it breaks.
func connectOnce(ctx context.Context, addr string, handshake *pb.Handshake, re *reconciler.Reconciler, rt *runtime.DockerRuntime, transport credentials.TransportCredentials) (handshaken bool, err error) {
	conn, err := grpc.NewClient(addr,
		grpc.WithTransportCredentials(transport),
		grpc.WithKeepaliveParams(keepalive.ClientParameters{Time: 10 * time.Second, Timeout: 5 * time.Second}))
	if err != nil {
		return false, err
	}
	defer conn.Close()

	streamCtx, cancelStream := context.WithCancel(ctx)
	defer cancelStream()
	timer := time.AfterFunc(handshakeTimeout, cancelStream)
	defer timer.Stop()

	stream, err := pb.NewClusterControlClient(conn).StreamSync(streamCtx)
	if err != nil {
		return false, err
	}

	err = stream.Send(&pb.AgentToControl{Payload: &pb.AgentToControl_Handshake{Handshake: handshake}})
	if err != nil && err != io.EOF {
		return false, err
	}
	first, err := stream.Recv()
	if !timer.Stop() && ctx.Err() == nil {
		return false, fmt.Errorf("control plane handshake timed out after %s", handshakeTimeout)
	}
	if err != nil {
		return false, err
	}
	desired := first.GetDesiredState()
	if desired == nil {
		return false, fmt.Errorf("control plane did not send initial desired state")
	}
	logDesiredState("initial", desired)
	re.SetDesiredState(desired)
	var watchdog *time.Timer
	if handshake.SelfFencing {
		watchdog = time.AfterFunc(controlPlaneTimeout, cancelStream)
		defer watchdog.Stop()
	}
	log.Printf("connected to control plane %s", addr)

	// 5. multiplex inside the active session: one goroutine sends, another receives.
	// Whichever ends first cancels streamCtx so the other one ends too.
	logCh := make(chan *pb.LogChunk, 256)
	errCh := make(chan error, 2)
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer cancelStream()
		errCh <- sendLoop(streamCtx, stream, re, logCh)
	}()
	go func() {
		defer wg.Done()
		defer cancelStream()
		errCh <- recvLoop(streamCtx, stream, re, rt, logCh, watchdog)
	}()
	wg.Wait()

	return true, <-errCh
}

type agentStream = grpc.BidiStreamingClient[pb.AgentToControl, pb.ControlToAgent]

// sendLoop is the only goroutine calling stream.Send.
func sendLoop(ctx context.Context, stream agentStream, re *reconciler.Reconciler, logCh <-chan *pb.LogChunk) error {
	heartbeatTicker := time.NewTicker(heartbeatInterval)
	defer heartbeatTicker.Stop()

	for {
		var msg *pb.AgentToControl
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-heartbeatTicker.C:
			metrics, err := telemetry.CollectMetrics(ctx)
			if err != nil {
				log.Printf("failed to collect node metrics: %v", err)
			}
			observed := re.BuildObservedPlacements(ctx)
			logObservedPlacements(observed)
			msg = &pb.AgentToControl{Payload: &pb.AgentToControl_Heartbeat{Heartbeat: &pb.Heartbeat{
				Metrics:    metrics,
				Placements: observed,
			}}}
		case chunk := <-logCh:
			msg = &pb.AgentToControl{Payload: &pb.AgentToControl_LogChunk{LogChunk: chunk}}
		}

		if err := stream.Send(msg); err != nil {
			return err
		}
	}
}

// recvLoop handles the commands of the control plane and owns the active log streams.
func recvLoop(ctx context.Context, stream agentStream, re *reconciler.Reconciler, rt *runtime.DockerRuntime, logCh chan<- *pb.LogChunk, watchdog *time.Timer) error {
	activeLogStreams := make(map[string]context.CancelFunc)
	// do not leave Docker log readers behind when the session ends
	defer func() {
		for _, cancel := range activeLogStreams {
			cancel()
		}
	}()

	for {
		msg, err := stream.Recv()
		if err != nil {
			return err
		}
		if watchdog != nil {
			watchdog.Reset(controlPlaneTimeout)
		}

		switch payload := msg.Payload.(type) {
		case *pb.ControlToAgent_HeartbeatAck:
			log.Printf("[uplink] recv HeartbeatAck")
		case *pb.ControlToAgent_DesiredState:
			logDesiredState("update", payload.DesiredState)
			re.SetDesiredState(payload.DesiredState)

		case *pb.ControlToAgent_LogCommand:
			cmd := payload.LogCommand
			log.Printf("[uplink] recv LogCommand placement=%s active=%t", cmd.PlacementId, cmd.Active)
			cancel, running := activeLogStreams[cmd.PlacementId]

			if !cmd.Active {
				if running {
					cancel()
					delete(activeLogStreams, cmd.PlacementId)
				}
				continue
			}
			if running {
				continue
			}

			containerID, ok := findContainer(ctx, rt, cmd.PlacementId)
			if !ok {
				log.Printf("log stream requested for %s but it has no container", cmd.PlacementId)
				continue
			}
			logCtx, cancel := context.WithCancel(ctx)
			activeLogStreams[cmd.PlacementId] = cancel
			go func() {
				if err := rt.StreamLogs(logCtx, cmd.PlacementId, containerID, logCh); err != nil && logCtx.Err() == nil {
					log.Printf("log stream of %s ended: %v", cmd.PlacementId, err)
				}
			}()
		}
	}
}

// findContainer returns the running container of the placement, or any of them if none is running.
func findContainer(ctx context.Context, rt *runtime.DockerRuntime, placementID string) (string, bool) {
	managed, err := rt.ListManaged(ctx)
	if err != nil {
		log.Printf("failed to list managed containers: %v", err)
		return "", false
	}
	found := ""
	for _, c := range managed {
		if c.PlacementID != placementID {
			continue
		}
		if c.State == "running" {
			return c.ContainerID, true
		}
		found = c.ContainerID
	}
	return found, found != ""
}

func logDesiredState(kind string, update *pb.DesiredStateUpdate) {
	if update == nil {
		return
	}
	log.Printf("[uplink] recv DesiredStateUpdate (%s) revision=%d placements=%d", kind, update.Revision, len(update.Placements))
	for _, p := range update.Placements {
		spec := p.GetSpec()
		if spec == nil {
			log.Printf("[uplink]   placement=%s app=%s (nil spec)", p.PlacementId, p.AppId)
			continue
		}
		log.Printf("[uplink]   placement=%s app=%s slug=%s v=%d image=%s pull=%t port=%d",
			p.PlacementId, p.AppId, spec.AppSlug, spec.ConfigVersion, spec.Image, spec.PullImage, spec.InternalPort)
	}
}

func logObservedPlacements(observed []*pb.Placement) {
	log.Printf("[uplink] send Heartbeat observed_placements=%d", len(observed))
	for _, p := range observed {
		st := p.GetStatus()
		if st == nil {
			continue
		}
		log.Printf("[uplink]   observed placement=%s state=%s health=%s v=%d rollout=%t err=%q",
			p.PlacementId, st.State, st.HealthStatus, st.ObservedConfigVersion, st.RolloutInProgress, st.ErrorMessage)
	}
}
