package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane"
	"github.com/victorgomez09/vira-infra/internal/controlplane/config"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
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
	cfg, err := config.Load(".env")
	if err != nil {
		return err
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
		controlplane.NewScheduler(store, secrets).Run(schedulerCtx)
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
	tunnel, err := net.Listen("tcp", cfg.GRPCAddr)
	if err != nil {
		return fmt.Errorf("listen for gRPC: %w", err)
	}
	defer tunnel.Close()

	httpServer := &http.Server{
		Handler: server.Router(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 10 * time.Second, WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
	}
	grpcServer := grpc.NewServer(grpc.WaitForHandlers(true), grpc.KeepaliveEnforcementPolicy(
		keepalive.EnforcementPolicy{MinTime: 10 * time.Second},
	))
	pb.RegisterClusterControlServer(grpcServer, server)
	errs := make(chan error, 2)
	go func() { errs <- httpServer.Serve(rest) }()
	go func() { errs <- grpcServer.Serve(tunnel) }()
	log.Printf("REST listening on %s; gRPC listening on %s", rest.Addr(), tunnel.Addr())

	select {
	case err = <-errs:
	case <-ctx.Done():
	}
	grpcServer.Stop()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if shutdownErr := httpServer.Shutdown(shutdown); shutdownErr != nil {
		return errors.Join(err, shutdownErr, httpServer.Close())
	}
	return err
}
