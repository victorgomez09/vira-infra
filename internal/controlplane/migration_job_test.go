package controlplane

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func TestAppRevisionAtomicallyQueuesMigrationAndGatesRollout(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	now := time.Now()
	if err := store.Handshake(ctx, &pb.Handshake{NodeId: "node-1", Hostname: "worker", WgIp: "127.0.0.1",
		Arch: "amd64", Jobs: true, SelfFencing: true}, now); err != nil {
		t.Fatal(err)
	}
	if err := store.Heartbeat(ctx, "node-1", &pb.Heartbeat{Metrics: &pb.NodeMetrics{
		CpuCores: 4, RamTotalMb: 4096, RamFreeMb: 2048,
	}}, now); err != nil {
		t.Fatal(err)
	}
	input := scheduledAppInput()
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}
	input.MigrationCommand = []string{"migrate", "up"}
	input.Secrets = &[]models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/run/db"}, Content: []byte("revision-secret"),
	}}
	app, err := services.NewApps(store, secrets).Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := services.NewApps(store, secrets).Delete(ctx, app.ID); !errors.Is(err, models.ErrAppMigrationActive) {
		t.Fatalf("deleted app with an active migration: %v", err)
	}
	var id string
	if err := store.db.QueryRowContext(ctx, `SELECT run_id FROM job_runs
		WHERE kind='migration' AND app_id=? AND app_version=?`, app.ID, app.ConfigVersion).Scan(&id); err != nil {
		t.Fatal(err)
	}
	scheduler := NewScheduler(store, secrets)
	if err := scheduler.reconcile(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 0 {
		t.Fatalf("app started before migration: %+v", got)
	}
	server := NewServer(store, "api-token", "join-token", secrets)
	server.RequireNodeTokens()
	agent := &pb.JobAgent{NodeId: "node-1", Token: strings.Repeat("a", 32)}
	job, err := server.PollJob(ctx, &pb.PollJobRequest{Agent: agent})
	if err != nil || job.Id != id || job.Image != app.Image || job.StorageOwner != app.ID ||
		len(job.SecretFiles) != 1 || string(job.SecretFiles[0].Content) != "revision-secret" {
		t.Fatalf("incorrect migration assignment: %+v %v", job, err)
	}
	if _, err := server.ReportJob(ctx, &pb.ReportJobRequest{Agent: agent, Id: id, State: "finished"}); err != nil {
		t.Fatal(err)
	}
	if err := scheduler.reconcile(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if got := scheduledPlacements(t, ctx, store, app.ID); len(got) != 1 {
		t.Fatalf("successful migration did not unblock rollout: %+v", got)
	}
}

func TestMigrationRejectsManualScheduling(t *testing.T) {
	input := scheduledAppInput()
	input.Autoscaling = nil
	replicas := []models.Placement{}
	input.Replicas = &replicas
	input.MigrationCommand = []string{"migrate"}
	store := testSchedulerStore(t)
	if _, err := services.NewApps(store, schedulerSecrets(t)).Create(t.Context(), input); err == nil {
		t.Fatal("manual application accepted a migration")
	}
}

func TestMigrationRejectsExistingSecretVolumeConflictAtomically(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	apps := services.NewApps(store, schedulerSecrets(t))
	input := scheduledAppInput()
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}
	input.Secrets = &[]models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/data"}, Content: []byte("secret"),
	}}
	app, err := apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Secrets = nil
	input.Volumes = []models.AppVolume{{Name: "data", ContainerPath: "/data"}}
	input.MigrationCommand = []string{"migrate"}
	if _, err := apps.Update(ctx, app.ID, input); !errors.Is(err, models.ErrInvalidSecret) {
		t.Fatalf("conflicting migration accepted: %v", err)
	}
	current, err := apps.Get(ctx, app.ID)
	if err != nil || current.ConfigVersion != app.ConfigVersion {
		t.Fatalf("failed migration changed the revision: %+v %v", current, err)
	}
}
