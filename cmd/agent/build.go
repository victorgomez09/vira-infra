package main

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/build"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

func runBuildWorker(ctx context.Context, addr string, agent *pb.BuildAgent, transport credentials.TransportCredentials) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(transport))
	if err != nil {
		log.Printf("build worker connection: %v", err)
		return
	}
	defer conn.Close()
	client := pb.NewClusterControlClient(conn)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		job, err := client.PollBuild(requestCtx, &pb.PollBuildRequest{Agent: agent})
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("poll build: %v", err)
		}
		if err == nil && job.Id != "" {
			runBuild(ctx, client, agent, job)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func runBuild(ctx context.Context, client pb.ClusterControlClient, agent *pb.BuildAgent, job *pb.BuildAssignment) {
	workCtx, cancel := context.WithCancel(ctx)
	leaseDone := make(chan struct{})
	lease := &pb.BuildLeaseRequest{Agent: agent, Id: job.Id, Lease: job.Lease}
	go func() {
		defer close(leaseDone)
		ticker := time.NewTicker(20 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-workCtx.Done():
				return
			case <-ticker.C:
				renewCtx, stop := context.WithTimeout(workCtx, 10*time.Second)
				_, err := client.RenewBuild(renewCtx, lease)
				stop()
				if err != nil {
					if workCtx.Err() == nil {
						log.Printf("renew build %s: %v", job.Id, err)
					}
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-leaseDone }()
	buildCtx, stopBuild := context.WithTimeout(workCtx, 30*time.Minute)
	err := build.Run(buildCtx, job)
	if errors.Is(buildCtx.Err(), context.DeadlineExceeded) {
		err = errors.New("build timed out after 30 minutes")
	}
	stopBuild()
	if workCtx.Err() != nil {
		return
	}
	result := &pb.FinishBuildRequest{Assignment: lease}
	if err != nil {
		log.Printf("build %s: %v", job.Id, err)
		result.Error = err.Error()
	}
	for workCtx.Err() == nil {
		finishCtx, stop := context.WithTimeout(workCtx, 10*time.Second)
		_, err := client.FinishBuild(finishCtx, result)
		stop()
		if err == nil {
			return
		}
		log.Printf("finish build %s: %v", job.Id, err)
		select {
		case <-workCtx.Done():
			return
		case <-time.After(5 * time.Second):
		}
	}
}
