package controlplane

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"strconv"

	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/peer"
	"google.golang.org/grpc/status"
)

type meshService struct {
	store         *Store
	nodePool      netip.Prefix
	containerPool netip.Prefix
}

func (s *Server) EnableMesh(ctx context.Context, store *Store, nodeCIDR, containerCIDR string) error {
	nodePool, err := meshPool(nodeCIDR)
	if err != nil {
		return fmt.Errorf("node pool: %w", err)
	}
	containerPool, err := meshPool(containerCIDR)
	if err != nil {
		return fmt.Errorf("container pool: %w", err)
	}
	if nodePool.Overlaps(containerPool) {
		return errors.New("mesh pools overlap")
	}
	_, err = store.db.ExecContext(ctx, `INSERT INTO mesh_config (singleton, node_pool, container_pool)
		VALUES (1, ?, ?) ON CONFLICT(singleton) DO NOTHING`, nodePool.String(), containerPool.String())
	if err != nil {
		return fmt.Errorf("persist mesh pools: %w", err)
	}
	var oldNodes, oldContainers string
	if err := store.db.QueryRowContext(ctx, `SELECT node_pool, container_pool FROM mesh_config WHERE singleton=1`).
		Scan(&oldNodes, &oldContainers); err != nil {
		return fmt.Errorf("read mesh pools: %w", err)
	}
	if oldNodes != nodePool.String() || oldContainers != containerPool.String() {
		return errors.New("configured mesh pools differ from the persisted pools")
	}
	s.mesh = &meshService{store: store, nodePool: nodePool, containerPool: containerPool}
	s.RequireNodeTokens()
	return nil
}

func meshPool(value string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 16 || prefix != prefix.Masked() || !prefix.Addr().IsPrivate() {
		return netip.Prefix{}, errors.New("must be a canonical private IPv4 /16")
	}
	return prefix, nil
}

func (s *Server) RefreshMesh(ctx context.Context, req *pb.MeshRegistration) (*pb.MeshState, error) {
	if s.mesh == nil {
		return nil, status.Error(codes.FailedPrecondition, "managed mesh is disabled")
	}
	private, accepted := s.secrets.Authenticate(req.GetNodeId(), req.GetToken(), s.joinToken)
	if !accepted || !private {
		return nil, status.Error(codes.Unauthenticated, "invalid individual node token")
	}
	if !validation.Identifier.MatchString(req.GetNodeId()) || !validPublicKey(req.GetPublicKey()) ||
		req.GetListenPort() == 0 || req.GetListenPort() > 65535 {
		return nil, status.Error(codes.InvalidArgument, "invalid mesh registration")
	}
	endpointIP := req.GetEndpointIp()
	if endpointIP == "" {
		p, ok := peer.FromContext(ctx)
		if !ok {
			return nil, status.Error(codes.InvalidArgument, "mesh endpoint IP is required")
		}
		host, _, err := net.SplitHostPort(p.Addr.String())
		if err != nil {
			return nil, status.Error(codes.InvalidArgument, "mesh endpoint IP is required")
		}
		endpointIP = host
	}
	ip, err := netip.ParseAddr(endpointIP)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() ||
		s.mesh.nodePool.Contains(ip) || s.mesh.containerPool.Contains(ip) {
		return nil, status.Error(codes.InvalidArgument, "mesh endpoint must be a non-loopback IPv4 outside the mesh pools")
	}
	endpoint := net.JoinHostPort(ip.String(), strconv.FormatUint(uint64(req.ListenPort), 10))
	state, err := s.mesh.register(ctx, req.NodeId, req.PublicKey, endpoint)
	if err != nil {
		if errors.Is(err, errMeshFull) {
			return nil, status.Error(codes.ResourceExhausted, err.Error())
		}
		if errors.Is(err, errMeshKeyInUse) {
			return nil, status.Error(codes.AlreadyExists, err.Error())
		}
		log.Printf("register mesh node %q: %v", req.NodeId, err)
		return nil, status.Error(codes.Internal, "mesh registration failed")
	}
	state.Services, err = s.internalServices(ctx)
	if err != nil {
		log.Printf("read internal services: %v", err)
		return nil, status.Error(codes.Internal, "internal service catalog unavailable")
	}
	state.ServiceCatalog = true
	peers := state.Peers[:0]
	for _, peer := range state.Peers {
		if s.secrets.HasNodeToken(peer.NodeId) {
			peers = append(peers, peer)
		}
	}
	state.Peers = peers
	return state, nil
}

var (
	errMeshFull     = errors.New("mesh address pool is exhausted")
	errMeshKeyInUse = errors.New("WireGuard public key belongs to another node")
)

func validPublicKey(value string) bool {
	raw, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || len(raw) != 32 || base64.StdEncoding.EncodeToString(raw) != value {
		return false
	}
	for _, b := range raw {
		if b != 0 {
			return true
		}
	}
	return false
}

func (m *meshService) register(ctx context.Context, nodeID, key, endpoint string) (*pb.MeshState, error) {
	tx, err := m.store.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var owner string
	err = tx.QueryRowContext(ctx, `SELECT node_id FROM mesh_nodes WHERE public_key=?`, key).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	if err == nil && owner != nodeID {
		return nil, errMeshKeyInUse
	}
	var allocation int
	err = tx.QueryRowContext(ctx, `SELECT allocation FROM mesh_nodes WHERE node_id=?`, nodeID).Scan(&allocation)
	if errors.Is(err, sql.ErrNoRows) {
		rows, queryErr := tx.QueryContext(ctx, `SELECT allocation FROM mesh_nodes ORDER BY allocation`)
		if queryErr != nil {
			return nil, queryErr
		}
		used := [256]bool{}
		for rows.Next() {
			var n int
			if err := rows.Scan(&n); err != nil {
				rows.Close()
				return nil, err
			}
			used[n] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		allocation = -1
		for i, taken := range used {
			if !taken {
				allocation = i
				break
			}
		}
		if allocation < 0 {
			return nil, errMeshFull
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO mesh_nodes (node_id, allocation, public_key, endpoint) VALUES (?, ?, ?, ?)`,
			nodeID, allocation, key, endpoint)
	} else if err == nil {
		_, err = tx.ExecContext(ctx, `UPDATE mesh_nodes SET public_key=?, endpoint=? WHERE node_id=?`, key, endpoint, nodeID)
	}
	if err != nil {
		return nil, err
	}
	state := &pb.MeshState{
		NodeIp: m.nodeIP(allocation), ContainerSubnet: m.containerSubnet(allocation),
		NodePool: m.nodePool.String(), ContainerPool: m.containerPool.String(),
	}
	rows, err := tx.QueryContext(ctx, `SELECT node_id, allocation, public_key, endpoint FROM mesh_nodes WHERE node_id<>? ORDER BY node_id`, nodeID)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		p := &pb.MeshPeer{}
		var n int
		if err := rows.Scan(&p.NodeId, &n, &p.PublicKey, &p.Endpoint); err != nil {
			rows.Close()
			return nil, err
		}
		p.NodeIp, p.ContainerSubnet = m.nodeIP(n), m.containerSubnet(n)
		state.Peers = append(state.Peers, p)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return state, nil
}

func (m *meshService) nodeIP(allocation int) string {
	return addIPv4(m.nodePool.Addr(), uint32(allocation+1)).String()
}

func (m *meshService) containerSubnet(allocation int) string {
	return netip.PrefixFrom(addIPv4(m.containerPool.Addr(), uint32(allocation)<<8), 24).String()
}

func addIPv4(ip netip.Addr, n uint32) netip.Addr {
	bytes := ip.As4()
	binary.BigEndian.PutUint32(bytes[:], binary.BigEndian.Uint32(bytes[:])+n)
	return netip.AddrFrom4(bytes)
}

func (m *meshService) matchesNode(ctx context.Context, nodeID, ip string) (bool, error) {
	var allocation int
	err := m.store.db.QueryRowContext(ctx, `SELECT allocation FROM mesh_nodes WHERE node_id=?`, nodeID).Scan(&allocation)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil && ip == m.nodeIP(allocation), err
}
