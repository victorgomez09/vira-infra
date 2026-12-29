package controlplane

import (
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/distribution/reference"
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
	store             *Store
	buildRegistry     string
	deploymentsCh     chan struct{}
}

func (s *Server) SetBuildRegistry(registry string) error {
	if registry != "" {
		named, err := reference.ParseNormalizedNamed(registry + "/vira/test")
		if err != nil || reference.Domain(named) != registry || registry == "docker.io" {
			return fmt.Errorf("BUILD_REGISTRY must be a private registry host with an optional port")
		}
	}
	s.buildRegistry = registry
	return nil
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
		store:     store,
		secrets:   secrets,
		apiToken:      sha256.Sum256([]byte(apiToken)),
		joinToken:     sha256.Sum256([]byte(joinToken)),
		deploymentsCh: make(chan struct{}, 1),
	}
}

func (s *Server) notifyDeployments() {
	if s.deploymentsCh == nil {
		return
	}
	select {
	case s.deploymentsCh <- struct{}{}:
	default:
	}
}
