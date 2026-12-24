package main

import (
	"context"
	"fmt"
	"io"
	"log"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"sync"
	"syscall"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/agent/health"
	"github.com/victorgomez09/vira-infra/internal/agent/mesh"
	"github.com/victorgomez09/vira-infra/internal/agent/reconciler"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	"github.com/victorgomez09/vira-infra/internal/agent/telemetry"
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
	addr, token, wgIP := os.Getenv("CONTROL_PLANE_ADDR"), os.Getenv("JOIN_TOKEN"), os.Getenv("WG_IP")
	if addr == "" || token == "" {
		log.Fatal("CONTROL_PLANE_ADDR and JOIN_TOKEN must be set")
	}
	meshEnabled := false
	if value := os.Getenv("MESH_ENABLED"); value != "" {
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
	} else if os.Getenv("CONTROL_PLANE_CA") == "" {
		log.Fatal("MESH_ENABLED requires CONTROL_PLANE_CA")
	}
	transport, err := controlCredentials(os.Getenv("CONTROL_PLANE_CA"))
	if err != nil {
		log.Fatalf("configure control plane transport: %v", err)
	}
	selfFencing := false
	if value := os.Getenv("SELF_FENCING"); value != "" {
		var err error
		selfFencing, err = strconv.ParseBool(value)
		if err != nil {
			log.Fatalf("invalid SELF_FENCING: %v", err)
		}
	}
	if meshEnabled {
		selfFencing = true
	}

	DATA_DIR := os.Getenv("DATA_DIR")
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
	if meshEnabled {
		port, err := mesh.ParsePort(os.Getenv("WG_PORT"))
		if err != nil {
			log.Fatal(err)
		}
		meshSession, err = startManagedMesh(ctx, addr, nodeID, token, os.Getenv("WG_ENDPOINT_IP"), DATA_DIR, port, transport, re, rt)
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
	}
	runUplink(ctx, addr, handshake, re, rt, transport)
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
			msg = &pb.AgentToControl{Payload: &pb.AgentToControl_Heartbeat{Heartbeat: &pb.Heartbeat{
				Metrics:    metrics,
				Placements: re.BuildObservedPlacements(ctx),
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
		case *pb.ControlToAgent_DesiredState:
			re.SetDesiredState(payload.DesiredState)

		case *pb.ControlToAgent_LogCommand:
			cmd := payload.LogCommand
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
