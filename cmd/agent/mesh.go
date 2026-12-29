package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/discovery"
	"github.com/victorgomez09/vira-infra/internal/agent/mesh"
	"github.com/victorgomez09/vira-infra/internal/agent/reconciler"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/status"
)

type managedMesh struct {
	conn    *grpc.ClientConn
	lock    *os.File
	client  pb.ClusterControlClient
	manager *mesh.Manager
	request *pb.MeshRegistration
	state   *pb.MeshState
	dns     *discovery.Resolver
}

func startManagedMesh(ctx context.Context, address, nodeID, token, endpointIP, dataDir string, port int,
	transport credentials.TransportCredentials, re *reconciler.Reconciler, rt *runtime.DockerRuntime) (*managedMesh, error) {
	lock, err := mesh.AcquireLock()
	if err != nil {
		return nil, err
	}
	success := false
	defer func() {
		if !success {
			if err := lock.Close(); err != nil {
				log.Printf("close mesh lock: %v", err)
			}
		}
	}()
	if err := re.Fence(ctx); err != nil {
		return nil, fmt.Errorf("fence existing managed containers: %w", err)
	}
	manager, err := mesh.New(dataDir, port)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(transport))
	if err != nil {
		return nil, err
	}
	session := &managedMesh{
		conn: conn, lock: lock, client: pb.NewClusterControlClient(conn), manager: manager,
		request: manager.Registration(nodeID, token, endpointIP),
	}
	defer func() {
		if !success {
			if err := conn.Close(); err != nil {
				log.Printf("close mesh connection: %v", err)
			}
		}
	}()
	for {
		session.state, err = session.refresh(ctx)
		if err == nil {
			break
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if !transientMeshError(err) {
			return nil, fmt.Errorf("register mesh: %w", err)
		}
		log.Printf("mesh registration failed: %v; retrying", err)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(reconnectBackoffMin):
		}
	}
	if err := manager.Preflight(ctx, session.state); err != nil {
		return nil, fmt.Errorf("validate mesh and host routes: %w", err)
	}
	if err := rt.ConfigureMesh(ctx, session.state.ContainerSubnet, session.state.NodeIp); err != nil {
		return nil, err
	}
	if err := manager.Apply(ctx, session.state); err != nil {
		return nil, err
	}
	if err := mesh.AllowForwarding(ctx, session.state.ContainerSubnet, session.state.NodePool, session.state.ContainerPool); err != nil {
		return nil, err
	}
	success = true
	return session, nil
}

func (m *managedMesh) Close() error {
	return errors.Join(m.conn.Close(), m.lock.Close())
}

func (m *managedMesh) refresh(ctx context.Context) (*pb.MeshState, error) {
	ctx, cancel := context.WithTimeout(ctx, handshakeTimeout)
	defer cancel()
	return m.client.RefreshMesh(ctx, m.request)
}

func (m *managedMesh) watch(ctx context.Context, stop context.CancelFunc) {
	ticker := time.NewTicker(heartbeatInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		state, err := m.refresh(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if transientMeshError(err) {
				log.Printf("mesh peer refresh failed: %v", err)
				state = m.state
			} else {
				log.Printf("mesh peer refresh rejected: %v; stopping agent", err)
				stop()
				return
			}
		}
		if state.GetNodeIp() != m.state.GetNodeIp() || state.GetContainerSubnet() != m.state.GetContainerSubnet() ||
			state.GetNodePool() != m.state.GetNodePool() || state.GetContainerPool() != m.state.GetContainerPool() {
			log.Print("mesh assignment changed unexpectedly; stopping agent")
			stop()
			return
		}
		if err := m.manager.Apply(ctx, state); err != nil {
			if !errors.Is(err, context.Canceled) {
				log.Printf("apply mesh peers: %v; stopping agent", err)
			}
			stop()
			return
		}
		if err := mesh.AllowForwarding(ctx, state.ContainerSubnet, state.NodePool, state.ContainerPool); err != nil {
			log.Printf("restore mesh forwarding: %v; stopping agent", err)
			stop()
			return
		}
		if m.dns != nil && state.ServiceCatalog {
			if err := m.dns.Update(state.Services); err != nil {
				log.Printf("invalid internal DNS catalog: %v", err)
			}
		}
		m.state = state
	}
}

func transientMeshError(err error) bool {
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded:
		return true
	default:
		return false
	}
}
