//go:build linux

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/jobs"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

type jobClient interface {
	PollJob(context.Context, *pb.PollJobRequest, ...grpc.CallOption) (*pb.JobAssignment, error)
	ReportJob(context.Context, *pb.ReportJobRequest, ...grpc.CallOption) (*pb.JobAck, error)
}

type jobRuntime interface {
	InspectJob(context.Context, string) (runtime.JobContainer, error)
	EnsureImage(context.Context, string) error
	PullImage(context.Context, string) error
	CreateJob(context.Context, *pb.JobAssignment, []secrets.VolumeBinding) error
	RemoveJob(context.Context, string) error
}

func runJobWorker(ctx context.Context, addr, dataDir string, agent *pb.JobAgent, transport credentials.TransportCredentials, rt jobRuntime, sec *secrets.Manager) {
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(transport))
	if err != nil {
		log.Printf("job worker connection: %v", err)
		return
	}
	defer conn.Close()
	client := pb.NewClusterControlClient(conn)
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		job, err := client.PollJob(requestCtx, &pb.PollJobRequest{Agent: agent})
		cancel()
		if err != nil && ctx.Err() == nil {
			log.Printf("poll job: %v", err)
		}
		if err == nil && job.GetId() != "" {
			if err := handleJob(ctx, client, rt, sec, dataDir, agent, job); err != nil && ctx.Err() == nil {
				log.Printf("job %s: %v", job.Id, err)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func handleJob(ctx context.Context, client jobClient, rt jobRuntime, sec *secrets.Manager, dataDir string, agent *pb.JobAgent, job *pb.JobAssignment) error {
	defer func() {
		for _, file := range job.SecretFiles {
			clear(file.Content)
		}
	}()
	report := func(state string, exitCode int) error {
		requestCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := client.ReportJob(requestCtx, &pb.ReportJobRequest{
			Agent: agent, Id: job.Id, State: state, ExitCode: int32(exitCode),
		})
		return err
	}
	existing, err := rt.InspectJob(ctx, job.Id)
	if job.State == "succeeded" || job.State == "failed" {
		if err != nil && !errors.Is(err, runtime.ErrJobContainerNotFound) {
			return err
		}
		if err == nil {
			if existing.State != "exited" || int32(existing.ExitCode) != job.ExitCode {
				return errors.New("retained job container does not match the confirmed result")
			}
			if err := rt.RemoveJob(ctx, existing.ID); err != nil {
				return err
			}
		}
		if err := sec.CleanupAll("_job_" + job.Id); err != nil {
			return fmt.Errorf("clean job secrets: %w", err)
		}
		return report("cleaned", 0)
	}
	if errors.Is(err, runtime.ErrJobContainerNotFound) {
		if err := report("running", 0); err != nil {
			return fmt.Errorf("report job start: %w", err)
		}
		var imageErr error
		if job.PullImage {
			imageErr = rt.PullImage(ctx, job.Image)
		} else {
			imageErr = rt.EnsureImage(ctx, job.Image)
		}
		if err := imageErr; err != nil {
			return fmt.Errorf("prepare job image: %w", err)
		}
		mounts, err := sec.Prepare("_job_"+job.Id, 1, job.SecretFiles)
		if err != nil {
			return fmt.Errorf("prepare job secrets: %w", err)
		}
		startErr := jobs.LaunchOnce(ctx, dataDir, job.Id, func(ctx context.Context) error {
			return rt.CreateJob(ctx, job, mounts)
		})
		existing, err = rt.InspectJob(ctx, job.Id)
		if errors.Is(err, runtime.ErrJobContainerNotFound) {
			if startErr == nil {
				startErr = errors.New("job container disappeared after launch")
			}
			if reportErr := report("uncertain", 0); reportErr != nil {
				return errors.Join(startErr, fmt.Errorf("report uncertainty: %w", reportErr))
			}
			return startErr
		}
		if err != nil {
			return errors.Join(startErr, err)
		}
	} else if err != nil {
		return err
	}
	switch existing.State {
	case "running":
		return report("running", 0)
	case "exited":
		return report("finished", existing.ExitCode)
	default:
		if err := report("uncertain", 0); err != nil {
			return fmt.Errorf("report uncertain container state %q: %w", existing.State, err)
		}
		return fmt.Errorf("job container is in uncertain state %q", existing.State)
	}
}
