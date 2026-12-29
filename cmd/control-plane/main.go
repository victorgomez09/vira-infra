package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane"
	"github.com/victorgomez09/vira-infra/internal/controlplane/config"
	"github.com/victorgomez09/vira-infra/internal/controlplane/sshprobe"
	"github.com/victorgomez09/vira-infra/internal/controlplane/tlsidentity"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/keepalive"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context) (err error) {
	cfg, err := config.LoadPreferred("control-plane.env", ".env")
	if err != nil {
		return err
	}
	manualTLS := cfg.GRPCTLSCert != "" || cfg.GRPCTLSKey != ""
	autoTLS := cfg.GRPCTLSAutoDir != ""
	meshEnabled, err := strconv.ParseBool(cfg.MeshEnabled)
	if err != nil {
		return fmt.Errorf("invalid MESH_ENABLED: %w", err)
	}
	allowUnfenced, err := strconv.ParseBool(cfg.AllowUnfencedNodes)
	if err != nil {
		return fmt.Errorf("invalid ALLOW_UNFENCED_NODES: %w", err)
	}
	if allowUnfenced {
		log.Print("WARNING: unfenced nodes may run duplicate replicas and corrupt shared data during partitions")
	}
	if meshEnabled && !manualTLS && !autoTLS {
		return errors.New("MESH_ENABLED requires gRPC TLS")
	}
	if cfg.GRPCTLSServerName != "" && !autoTLS {
		return errors.New("GRPC_TLS_SERVER_NAME requires GRPC_TLS_AUTO_DIR")
	}
	if manualTLS && autoTLS {
		return errors.New("GRPC_TLS_AUTO_DIR cannot be combined with GRPC_TLS_CERT or GRPC_TLS_KEY")
	}
	if manualTLS && (cfg.GRPCTLSCert == "" || cfg.GRPCTLSKey == "") {
		return errors.New("GRPC_TLS_CERT and GRPC_TLS_KEY must both be set")
	}
	var grpcOptions []grpc.ServerOption
	if manualTLS {
		creds, err := credentials.NewServerTLSFromFile(cfg.GRPCTLSCert, cfg.GRPCTLSKey)
		if err != nil {
			return fmt.Errorf("configure gRPC TLS: %w", err)
		}
		grpcOptions = append(grpcOptions, grpc.Creds(creds))
	}
	if autoTLS {
		cert, err := tlsidentity.LoadOrCreate(cfg.GRPCTLSAutoDir, cfg.GRPCTLSServerName)
		if err != nil {
			return fmt.Errorf("configure automatic gRPC TLS: %w", err)
		}
		grpcOptions = append(grpcOptions, grpc.Creds(credentials.NewTLS(&tls.Config{
			MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert},
		})))
	}
	apiToken, joinToken := cfg.APIToken, cfg.JoinToken
	if apiToken == "" || joinToken == "" || apiToken == joinToken {
		return errors.New("API_TOKEN and JOIN_TOKEN must be set to distinct values")
	}
	secrets, err := controlplane.NewSecretService(cfg.AppSecretsKey, cfg.NodeTokens, apiToken, joinToken)
	if err != nil {
		return fmt.Errorf("configure application secrets: %w", err)
	}
	store, err := controlplane.Open(ctx, cfg.SQLitePath)
	if err != nil {
		return fmt.Errorf("open SQLite: %w", err)
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if err := store.CheckSecrets(ctx, secrets); err != nil {
		return fmt.Errorf("check SQLite secrets: %w", err)
	}
	server := controlplane.NewServer(store, apiToken, joinToken, secrets)
	if err := server.SetBuildRegistry(cfg.BuildRegistry); err != nil {
		return fmt.Errorf("configure build registry: %w", err)
	}
	server.SetSSHProbe(sshprobe.Config{IdentityFile: cfg.SSHIdentityFile, KnownHostsFile: cfg.SSHKnownHostsFile})
	if meshEnabled {
		if err := server.EnableMesh(ctx, store, cfg.MeshNodeCIDR, cfg.MeshContainerCIDR); err != nil {
			return fmt.Errorf("configure managed mesh: %w", err)
		}
	}
	if manualTLS || autoTLS {
		server.RequireNodeTokens()
	}
	if err := store.ResetRouteApprovals(ctx); err != nil {
		return fmt.Errorf("reset route approvals: %w", err)
	}
	schedulerCtx, stopScheduler := context.WithCancel(ctx)
	schedulerDone := make(chan struct{})
	defer func() {
		stopScheduler()
		<-schedulerDone
	}()
	go func() {
		defer close(schedulerDone)
		scheduler := controlplane.NewScheduler(store, secrets)
		scheduler.AllowUnfencedNodes(allowUnfenced)
		scheduler.Run(schedulerCtx)
	}()
	deploymentsDone := make(chan struct{})
	defer func() {
		stopScheduler()
		<-deploymentsDone
	}()
	go func() {
		defer close(deploymentsDone)
		server.RunDeployments(schedulerCtx)
	}()
	if provider := cfg.RouteProxy; provider != "" {
		proxy, err := controlplane.NewProxyController(store, controlplane.ProxyConfig{
			Provider: provider, APIURL: cfg.ProxyAPIURL, APIToken: cfg.ProxyAPIToken,
			ProviderToken:       cfg.TraefikProviderToken,
			CertificateResolver: cfg.TraefikCertResolver,
			EntryPoint:          cfg.TraefikEntryPoint, CaddyServerID: cfg.CaddyServerID,
		})
		if err != nil {
			return fmt.Errorf("configure route proxy: %w", err)
		}
		server.SetProxy(proxy)
		proxyDone := make(chan struct{})
		defer func() {
			stopScheduler()
			<-proxyDone
		}()
		go func() {
			defer close(proxyDone)
			proxy.Run(schedulerCtx)
		}()
	}

	rest, err := net.Listen("tcp", cfg.HTTPAddr)
	if err != nil {
		return fmt.Errorf("listen for REST: %w", err)
	}
	defer rest.Close()
	dashboard, err := net.Listen("tcp", cfg.DashboardAddr)
	if err != nil {
		return fmt.Errorf("listen for dashboard: %w", err)
	}
	defer dashboard.Close()
	dashboardAddr, ok := dashboard.Addr().(*net.TCPAddr)
	if !ok || !dashboardAddr.IP.IsLoopback() {
		return errors.New("DASHBOARD_ADDR must listen on a loopback address")
	}
	tunnel, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen for gRPC: %w", err)
	}
	defer tunnel.Close()

	httpServer := &http.Server{
		Handler: server.Router(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	dashboardServer := &http.Server{
		Handler: server.DashboardRouter(store), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	grpcOptions = append(grpcOptions, grpc.WaitForHandlers(true), grpc.KeepaliveEnforcementPolicy(
		keepalive.EnforcementPolicy{MinTime: 10 * time.Second},
	))
	grpcServer := grpc.NewServer(grpcOptions...)
	pb.RegisterClusterControlServer(grpcServer, server)
	errs := make(chan error, 3)
	go func() { errs <- httpServer.Serve(rest) }()
	go func() { errs <- grpcServer.Serve(tunnel) }()
	go func() { errs <- dashboardServer.Serve(dashboard) }()
	log.Printf("REST listening on %s; gRPC listening on %s; dashboard listening on %s", rest.Addr(), tunnel.Addr(), dashboard.Addr())

	select {
	case err = <-errs:
	case <-ctx.Done():
	}
	grpcServer.Stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	shutdownErr := errors.Join(httpServer.Shutdown(shutdown), dashboardServer.Shutdown(shutdown))
	if shutdownErr != nil {
		return errors.Join(err, shutdownErr, httpServer.Close(), dashboardServer.Close())
	}
	return err
}
