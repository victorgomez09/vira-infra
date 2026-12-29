package controlplane

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"time"

	"github.com/distribution/reference"
	"github.com/victorgomez09/vira-infra/internal/controlplane/handlers/rest"
	"github.com/victorgomez09/vira-infra/internal/controlplane/handlers/rpc"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"github.com/victorgomez09/vira-infra/internal/controlplane/sshprobe"
)

// Server exposes the services over gRPC (embedded) and HTTP.
// Configure it with the Set, Enable and Require methods before serving.
type Server struct {
	*rpc.Server
	api      rest.API
	settings *services.Settings
	proxy    *ProxyController
	sshProbe sshprobe.Config
}

func NewServer(store *Store, apiToken, joinToken string, secrets SecretService) *Server {
	settings := &services.Settings{}
	join := sha256.Sum256([]byte(joinToken))
	apps := services.NewApps(store, secrets)
	nodes := services.NewNodes(store.NodeStore, time.Now)
	placements := services.NewPlacements(store.PlacementStore, secrets)
	deployments := services.NewDeployments(repository.NewDeploymentStore(store.db), apps, settings)
	return &Server{
		Server: &rpc.Server{
			Sync:      services.Sync{Nodes: nodes, Placements: placements},
			Builds:    services.NewBuilds(repository.NewBuildStore(store.db), deployments, secrets, join, settings),
			Jobs:      services.NewJobAgents(store.JobStore, secrets, join, settings),
			Secrets:   secrets,
			Settings:  settings,
			JoinToken: join,
			Changes:   store.events,
		},
		api: rest.API{
			Nodes:       nodes,
			Placements:  placements,
			Apps:        services.NewAppCatalog(apps, settings),
			Deployments: deployments,
			Jobs:        services.NewJobRuns(store.JobStore, secrets, settings),
			Token:       sha256.Sum256([]byte(apiToken)),
		},
		settings: settings,
	}
}

func (s *Server) SetBuildRegistry(registry string) error {
	if registry != "" {
		named, err := reference.ParseNormalizedNamed(registry + "/vira/test")
		if err != nil || reference.Domain(named) != registry || registry == "docker.io" {
			return fmt.Errorf("BUILD_REGISTRY must be a private registry host with an optional port")
		}
	}
	s.settings.BuildRegistry = registry
	return nil
}

func (s *Server) SetSSHProbe(cfg sshprobe.Config) {
	s.sshProbe = cfg
}

func (s *Server) RequireNodeTokens() {
	s.settings.RequireNodeTokens = true
}

func (s *Server) SetProxy(proxy *ProxyController) {
	s.proxy = proxy
	s.settings.PublicPortsEnabled = proxy != nil && proxy.Provider() == "traefik"
}

// EnableMesh turns on the managed WireGuard mesh, which requires individual node tokens.
func (s *Server) EnableMesh(ctx context.Context, store *Store, nodeCIDR, containerCIDR string) error {
	mesh, err := services.NewMesh(ctx, repository.NewMeshStore(store.db), s.Secrets, s.JoinToken, nodeCIDR, containerCIDR)
	if err != nil {
		return err
	}
	s.Mesh = mesh
	s.RequireNodeTokens()
	return nil
}

// RunDeployments applies published deployments until ctx is canceled.
func (s *Server) RunDeployments(ctx context.Context) {
	s.api.Deployments.Run(ctx)
}

func (s *Server) Router() http.Handler {
	api := s.api
	if s.settings.PublicPortsEnabled {
		api.Traefik = s.proxy.TraefikHandler
	}
	return api.Router()
}
