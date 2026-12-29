package controlplane

import (
	"context"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func TestSchedulerReconcilesAppWithoutWaitingForTick(t *testing.T) {
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	registerSchedulerNode(t, t.Context(), store, "node-1", time.Now())
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		NewScheduler(store, secrets).Run(ctx)
	}()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for len(store.reconcileCh) != 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}

	if len(store.reconcileCh) != 0 {
		t.Fatal("scheduler did not start")
	}
	input := scheduledAppInput()
	input.Autoscaling = &models.Autoscaling{MinReplicas: 1, MaxReplicas: 1, TargetCPUPercent: 70, TargetMemoryPercent: 80}
	app, err := services.NewApps(store, secrets).Create(t.Context(), input)
	if err != nil {
		t.Fatal(err)
	}
	for time.Now().Before(deadline) {
		if len(scheduledPlacements(t, t.Context(), store, app.ID)) == 1 {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("app was not scheduled before the periodic tick")
}
