//go:build linux

package main

import (
	"context"
	"errors"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc"
)

type fakeJobRuntime struct {
	container *runtime.JobContainer
	starts    int
	pulls     int
}

func (r *fakeJobRuntime) InspectJob(context.Context, string) (runtime.JobContainer, error) {
	if r.container == nil {
		return runtime.JobContainer{}, runtime.ErrJobContainerNotFound
	}
	return *r.container, nil
}

func (r *fakeJobRuntime) EnsureImage(context.Context, string) error { return nil }
func (r *fakeJobRuntime) PullImage(context.Context, string) error {
	r.pulls++
	return nil
}
func (r *fakeJobRuntime) RemoveJob(context.Context, string) error {
	r.container = nil
	return nil
}
func (r *fakeJobRuntime) CreateJob(context.Context, *pb.JobAssignment, []secrets.VolumeBinding) error {
	r.starts++
	r.container = &runtime.JobContainer{ID: "container", State: "running"}
	return nil
}

type fakeJobClient struct {
	reports []string
}

func (c *fakeJobClient) PollJob(context.Context, *pb.PollJobRequest, ...grpc.CallOption) (*pb.JobAssignment, error) {
	return nil, errors.New("unexpected poll")
}
func (c *fakeJobClient) ReportJob(_ context.Context, req *pb.ReportJobRequest, _ ...grpc.CallOption) (*pb.JobAck, error) {
	c.reports = append(c.reports, req.State)
	return &pb.JobAck{}, nil
}

func TestJobWorkerDoesNotRelaunchAfterContainerDisappears(t *testing.T) {
	dir := t.TempDir()
	manager, err := secrets.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt, client := &fakeJobRuntime{}, &fakeJobClient{}
	agent := &pb.JobAgent{NodeId: "node"}
	job := &pb.JobAssignment{Id: "run", Image: "image", Command: []string{"run"}}
	if err := handleJob(t.Context(), client, rt, manager, dir, agent, job); err != nil {
		t.Fatal(err)
	}
	if err := handleJob(t.Context(), client, rt, manager, dir, agent, job); err != nil {
		t.Fatal(err)
	}
	rt.container = nil
	if err := handleJob(t.Context(), client, rt, manager, dir, agent, job); err == nil {
		t.Fatal("missing container did not produce an uncertainty error")
	}
	if rt.starts != 1 || client.reports[len(client.reports)-1] != "uncertain" {
		t.Fatalf("job was relaunched or uncertainty not reported: starts=%d reports=%v", rt.starts, client.reports)
	}
}

func TestJobWorkerReportsExitWithoutRelaunch(t *testing.T) {
	manager, err := secrets.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeJobRuntime{container: &runtime.JobContainer{State: "exited", ExitCode: 2}}
	client := &fakeJobClient{}
	if err := handleJob(t.Context(), client, rt, manager, t.TempDir(), &pb.JobAgent{}, &pb.JobAssignment{Id: "run"}); err != nil {
		t.Fatal(err)
	}
	if rt.starts != 0 || len(client.reports) != 1 || client.reports[0] != "finished" {
		t.Fatalf("unexpected result: starts=%d reports=%v", rt.starts, client.reports)
	}
}

func TestJobWorkerCleansOnlyConfirmedFinishedContainer(t *testing.T) {
	manager, err := secrets.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt := &fakeJobRuntime{container: &runtime.JobContainer{ID: "container", State: "exited", ExitCode: 2}}
	client := &fakeJobClient{}
	job := &pb.JobAssignment{Id: "run", State: "failed", ExitCode: 2}
	if err := handleJob(t.Context(), client, rt, manager, t.TempDir(), &pb.JobAgent{}, job); err != nil {
		t.Fatal(err)
	}
	if rt.container != nil || len(client.reports) != 1 || client.reports[0] != "cleaned" {
		t.Fatalf("confirmed job not cleaned: %+v %v", rt.container, client.reports)
	}
	rt.container = &runtime.JobContainer{ID: "container", State: "running"}
	if err := handleJob(t.Context(), client, rt, manager, t.TempDir(), &pb.JobAgent{}, job); err == nil || rt.container == nil {
		t.Fatal("removed a container whose state did not match the confirmed result")
	}
}
