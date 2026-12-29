package services

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"log"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type MeshTx interface {
	// KeyOwner returns "" when the key is unused.
	KeyOwner(ctx context.Context, publicKey string) (string, error)
	Allocation(ctx context.Context, nodeID string) (int, bool, error)
	Allocations(context.Context) ([]int, error)
	InsertMeshNode(context.Context, models.MeshPeerRecord) error
	UpdateMeshNode(ctx context.Context, nodeID, publicKey, endpoint string) error
	Peers(ctx context.Context, excludedNodeID string) ([]models.MeshPeerRecord, error)
}

type MeshRepository interface {
	// PersistPools stores the pools on first use and returns the persisted ones.
	PersistPools(ctx context.Context, nodePool, containerPool string) (string, string, error)
	MeshTransaction(context.Context, func(MeshTx) error) error
	NodeAllocation(ctx context.Context, nodeID string) (int, bool, error)
	ServiceRows(context.Context) ([]models.ServiceRow, error)
}

type MeshNode struct {
	NodeID, Token, PublicKey, EndpointIP string
	ListenPort                           uint32
}

type Mesh struct {
	repo          MeshRepository
	secrets       SecretService
	joinToken     [32]byte
	nodePool      netip.Prefix
	containerPool netip.Prefix
}

var (
	errMeshFull     = models.NewError(models.KindExhausted, "mesh address pool is exhausted")
	errMeshKeyInUse = models.NewError(models.KindAlreadyExists, "WireGuard public key belongs to another node")
)

func NewMesh(ctx context.Context, repo MeshRepository, secrets SecretService, joinToken [32]byte, nodeCIDR, containerCIDR string) (*Mesh, error) {
	nodePool, err := meshPool(nodeCIDR)
	if err != nil {
		return nil, fmt.Errorf("node pool: %w", err)
	}
	containerPool, err := meshPool(containerCIDR)
	if err != nil {
		return nil, fmt.Errorf("container pool: %w", err)
	}
	if nodePool.Overlaps(containerPool) {
		return nil, errors.New("mesh pools overlap")
	}
	oldNodes, oldContainers, err := repo.PersistPools(ctx, nodePool.String(), containerPool.String())
	if err != nil {
		return nil, err
	}
	if oldNodes != nodePool.String() || oldContainers != containerPool.String() {
		return nil, errors.New("configured mesh pools differ from the persisted pools")
	}
	return &Mesh{repo: repo, secrets: secrets, joinToken: joinToken, nodePool: nodePool, containerPool: containerPool}, nil
}

func meshPool(value string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(value)
	if err != nil || !prefix.Addr().Is4() || prefix.Bits() != 16 || prefix != prefix.Masked() || !prefix.Addr().IsPrivate() {
		return netip.Prefix{}, errors.New("must be a canonical private IPv4 /16")
	}
	return prefix, nil
}

// Register assigns mesh addresses to a node. peerHost is used when the agent reports no endpoint.
func (m *Mesh) Register(ctx context.Context, node MeshNode, peerHost string) (*pb.MeshState, error) {
	private, accepted := m.secrets.Authenticate(node.NodeID, node.Token, m.joinToken)
	if !accepted || !private {
		return nil, models.NewError(models.KindUnauthenticated, "invalid individual node token")
	}
	if !validation.Identifier.MatchString(node.NodeID) || !validPublicKey(node.PublicKey) ||
		node.ListenPort == 0 || node.ListenPort > 65535 {
		return nil, models.NewError(models.KindInvalid, "invalid mesh registration")
	}
	endpointIP := node.EndpointIP
	if endpointIP == "" {
		if peerHost == "" {
			return nil, models.NewError(models.KindInvalid, "mesh endpoint IP is required")
		}
		endpointIP = peerHost
	}
	ip, err := netip.ParseAddr(endpointIP)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || ip.IsLinkLocalUnicast() ||
		m.nodePool.Contains(ip) || m.containerPool.Contains(ip) {
		return nil, models.NewError(models.KindInvalid, "mesh endpoint must be a non-loopback IPv4 outside the mesh pools")
	}
	endpoint := net.JoinHostPort(ip.String(), strconv.FormatUint(uint64(node.ListenPort), 10))
	state, err := m.allocate(ctx, node.NodeID, node.PublicKey, endpoint)
	if err != nil {
		var rule *models.Error
		if errors.As(err, &rule) {
			return nil, err
		}
		log.Printf("register mesh node %q: %v", node.NodeID, err)
		return nil, errors.New("mesh registration failed")
	}
	state.Services, err = m.InternalServices(ctx)
	if err != nil {
		log.Printf("read internal services: %v", err)
		return nil, errors.New("internal service catalog unavailable")
	}
	state.ServiceCatalog = true
	peers := state.Peers[:0]
	for _, peer := range state.Peers {
		if m.secrets.HasNodeToken(peer.NodeId) {
			peers = append(peers, peer)
		}
	}
	state.Peers = peers
	return state, nil
}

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

func (m *Mesh) allocate(ctx context.Context, nodeID, key, endpoint string) (*pb.MeshState, error) {
	var state *pb.MeshState
	err := m.repo.MeshTransaction(ctx, func(tx MeshTx) error {
		owner, err := tx.KeyOwner(ctx, key)
		if err != nil {
			return err
		}
		if owner != "" && owner != nodeID {
			return errMeshKeyInUse
		}
		allocation, found, err := tx.Allocation(ctx, nodeID)
		if err != nil {
			return err
		}
		if found {
			err = tx.UpdateMeshNode(ctx, nodeID, key, endpoint)
		} else {
			allocations, listErr := tx.Allocations(ctx)
			if listErr != nil {
				return listErr
			}
			used := [256]bool{}
			for _, n := range allocations {
				used[n] = true
			}
			allocation = -1
			for i, taken := range used {
				if !taken {
					allocation = i
					break
				}
			}
			if allocation < 0 {
				return errMeshFull
			}
			err = tx.InsertMeshNode(ctx, models.MeshPeerRecord{NodeID: nodeID, Allocation: allocation, PublicKey: key, Endpoint: endpoint})
		}
		if err != nil {
			return err
		}
		peers, err := tx.Peers(ctx, nodeID)
		if err != nil {
			return err
		}
		state = &pb.MeshState{
			NodeIp: m.nodeIP(allocation), ContainerSubnet: m.containerSubnet(allocation),
			NodePool: m.nodePool.String(), ContainerPool: m.containerPool.String(),
		}
		for _, p := range peers {
			state.Peers = append(state.Peers, &pb.MeshPeer{
				NodeId: p.NodeID, PublicKey: p.PublicKey, Endpoint: p.Endpoint,
				NodeIp: m.nodeIP(p.Allocation), ContainerSubnet: m.containerSubnet(p.Allocation),
			})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return state, nil
}

func (m *Mesh) nodeIP(allocation int) string {
	return addIPv4(m.nodePool.Addr(), uint32(allocation+1)).String()
}

func (m *Mesh) containerSubnet(allocation int) string {
	return netip.PrefixFrom(addIPv4(m.containerPool.Addr(), uint32(allocation)<<8), 24).String()
}

func addIPv4(ip netip.Addr, n uint32) netip.Addr {
	bytes := ip.As4()
	binary.BigEndian.PutUint32(bytes[:], binary.BigEndian.Uint32(bytes[:])+n)
	return netip.AddrFrom4(bytes)
}

// MatchesNode reports whether ip is the mesh address assigned to the node.
func (m *Mesh) MatchesNode(ctx context.Context, nodeID, ip string) (bool, error) {
	allocation, found, err := m.repo.NodeAllocation(ctx, nodeID)
	return err == nil && found && ip == m.nodeIP(allocation), err
}

// InternalServices lists the healthy container addresses behind each internal service name.
func (m *Mesh) InternalServices(ctx context.Context) ([]*pb.InternalService, error) {
	rows, err := m.repo.ServiceRows(ctx)
	if err != nil {
		return nil, err
	}
	records := make(map[string]map[string]bool)
	for _, row := range rows {
		name := row.Name
		if !ValidInternalName(name) {
			return nil, fmt.Errorf("invalid stored internal service name %q", name)
		}
		if records[name] == nil {
			records[name] = make(map[string]bool)
		}
		if row.NodeID == "" || !m.secrets.HasNodeToken(row.NodeID) || row.LastSeen.IsZero() ||
			time.Since(row.LastSeen) > OfflineAfter || !row.Allocated ||
			row.Allocation < 0 || row.Allocation > 255 || row.Draining || len(row.Status) == 0 {
			continue
		}
		subnet := netip.MustParsePrefix(m.containerSubnet(row.Allocation))
		status := &pb.PlacementStatus{}
		if err := protojson.Unmarshal(row.Status, status); err != nil {
			return nil, fmt.Errorf("decode placement status for %s: %w", name, err)
		}
		add := func(value string) {
			ip, err := netip.ParseAddr(value)
			if err == nil && ip.Is4() && subnet.Contains(ip) && ip != subnet.Addr() {
				records[name][ip.String()] = true
			}
		}
		if status.State == "running" && status.HealthStatus == "healthy" {
			add(status.ContainerIp)
		}
		for _, old := range status.PreviousBackends {
			if old.HealthStatus == "healthy" {
				add(old.ContainerIp)
			}
		}
	}
	names := make([]string, 0, len(records))
	for name := range records {
		names = append(names, name)
	}
	sort.Strings(names)
	result := make([]*pb.InternalService, 0, len(names))
	for _, name := range names {
		service := &pb.InternalService{Name: name}
		for address := range records[name] {
			service.Addresses = append(service.Addresses, address)
		}
		sort.Strings(service.Addresses)
		result = append(result, service)
	}
	return result, nil
}
