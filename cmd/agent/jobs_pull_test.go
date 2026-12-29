//go:build linux

package main

import (
	"testing"

	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestMigrationPullsImageBeforeStarting(t *testing.T) {
	manager, err := secrets.NewManager(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rt, client := &fakeJobRuntime{}, &fakeJobClient{}
	job := &pb.JobAssignment{Id: "run", Image: "image", Command: []string{"run"}, PullImage: true}
	if err := handleJob(t.Context(), client, rt, manager, t.TempDir(), &pb.JobAgent{}, job); err != nil {
		t.Fatal(err)
	}
	if rt.pulls != 1 || rt.starts != 1 {
		t.Fatalf("migration image not refreshed: pulls=%d starts=%d", rt.pulls, rt.starts)
	}
}
