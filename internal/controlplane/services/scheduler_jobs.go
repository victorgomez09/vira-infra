package services

import (
	"context"
	"fmt"
	"math"
	"sort"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
)

type CronTx interface {
	CronCursors(context.Context) ([]models.CronCursor, error)
	SetCronNext(ctx context.Context, id string, next int64) error
	EnqueueCronRun(ctx context.Context, runID string, cursor models.CronCursor, now time.Time) error
}

// ResetCronCursors skips elapsed slots at startup while retaining already queued executions.
func (s *Scheduler) ResetCronCursors(ctx context.Context, now time.Time) error {
	return s.repo.CronTransaction(ctx, func(tx CronTx) error {
		cursors, err := tx.CronCursors(ctx)
		if err != nil {
			return err
		}
		for _, cursor := range cursors {
			schedule, err := ParseCron(cursor.Schedule)
			if err != nil {
				return fmt.Errorf("invalid stored cron %s: %w", cursor.ID, err)
			}
			next := schedule.Next(now.UTC())
			if next.IsZero() {
				return fmt.Errorf("cron %s has no future occurrence", cursor.ID)
			}
			if err := tx.SetCronNext(ctx, cursor.ID, next.UnixMilli()); err != nil {
				return err
			}
		}
		return nil
	})
}

func enqueueDueCronJobs(ctx context.Context, tx CronTx, now time.Time) error {
	cursors, err := tx.CronCursors(ctx)
	if err != nil {
		return err
	}
	const batchLimit = 1000
	queued := 0
	for _, cursor := range cursors {
		if cursor.Next > now.UnixMilli() {
			continue
		}
		schedule, err := ParseCron(cursor.Schedule)
		if err != nil {
			return fmt.Errorf("invalid stored cron %s: %w", cursor.ID, err)
		}
		for cursor.Next <= now.UnixMilli() && queued < batchLimit {
			if err := tx.EnqueueCronRun(ctx, uuid.New().String(), cursor, now); err != nil {
				return err
			}
			next := schedule.Next(time.UnixMilli(cursor.Next).UTC())
			if next.IsZero() || next.UnixMilli() <= cursor.Next {
				return fmt.Errorf("cron %s has no next occurrence", cursor.ID)
			}
			cursor.Next = next.UnixMilli()
			queued++
		}
		if err := tx.SetCronNext(ctx, cursor.ID, cursor.Next); err != nil {
			return err
		}
		if queued == batchLimit {
			break
		}
	}
	return nil
}

func reserveJobResources(ctx context.Context, tx SchedulerTx, nodes map[string]*models.SchedulerNode) error {
	reservations, err := tx.JobReservations(ctx)
	if err != nil {
		return err
	}
	for _, job := range reservations {
		node := nodes[job.NodeID]
		if node == nil || math.MaxUint64-node.ReservedCPU < job.Spec.CPUMillicores ||
			math.MaxUint64-node.ReservedMemory < job.Spec.MemoryBytes {
			return fmt.Errorf("invalid job resource reservation for %s", job.ID)
		}
		node.ReservedCPU += job.Spec.CPUMillicores
		node.ReservedMemory += job.Spec.MemoryBytes
		if job.Status != "uncertain" {
			node.JobBusy = true
		}
	}
	return nil
}

func (s *Scheduler) assignQueuedJobs(ctx context.Context, tx SchedulerTx, nodes map[string]*models.SchedulerNode, now time.Time) error {
	waiting, err := tx.QueuedJobs(ctx)
	if err != nil {
		return err
	}
	for _, job := range waiting {
		requirements := models.App{AppConfig: models.AppConfig{
			CPUMillicores: job.Spec.CPUMillicores, MemoryBytes: job.Spec.MemoryBytes, TargetArch: job.Spec.TargetArch,
		}}
		var candidates []*models.SchedulerNode
		for _, node := range nodes {
			if node.Jobs && (!job.Spec.PullImage || node.ImagePull) && !node.JobBusy && s.secrets.HasNodeToken(node.ID) && canFit(node, requirements, now) {
				candidates = append(candidates, node)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].ReservedCPU != candidates[j].ReservedCPU {
				return candidates[i].ReservedCPU < candidates[j].ReservedCPU
			}
			return candidates[i].ID < candidates[j].ID
		})
		if len(candidates) == 0 {
			continue
		}
		node := candidates[0]
		assigned, err := tx.AssignJob(ctx, job.ID, node.ID, now)
		if err != nil {
			return err
		}
		if assigned {
			node.ReservedCPU += job.Spec.CPUMillicores
			node.ReservedMemory += job.Spec.MemoryBytes
			node.JobBusy = true
		}
	}
	return nil
}
