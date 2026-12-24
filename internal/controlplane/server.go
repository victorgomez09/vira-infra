package controlplane

import (
	"crypto/sha256"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"github.com/victorgomez09/vira-infra/internal/controlplane/sshprobe"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

type Server struct {
	pb.UnimplementedClusterControlServer
	state             stateService
	apps              services.Apps
	secrets           SecretService
	apiToken          [32]byte
	joinToken         [32]byte
	proxy             *ProxyController
	requireNodeTokens bool
	mesh              *meshService
	sshProbe          sshprobe.Config
}

func (s *Server) SetSSHProbe(cfg sshprobe.Config) {
	s.sshProbe = cfg
}

func (s *Server) RequireNodeTokens() {
	s.requireNodeTokens = true
}

func (s *Server) SetProxy(proxy *ProxyController) {
	s.proxy = proxy
}

func NewServer(store *Store, apiToken, joinToken string, secrets SecretService) *Server {
	return &Server{
		state: stateService{
			nodes:      services.NewNodes(store.NodeStore, time.Now),
			placements: services.NewPlacements(store.PlacementStore, secrets),
		},
		apps:      services.NewApps(store, secrets),
		secrets:   secrets,
		apiToken:  sha256.Sum256([]byte(apiToken)),
		joinToken: sha256.Sum256([]byte(joinToken)),
	}
}
