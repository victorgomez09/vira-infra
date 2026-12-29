package controlplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
)

func reserveJobResources(ctx context.Context, tx *sql.Tx, nodes map[string]*schedulerNode) error {
	rows, err := tx.QueryContext(ctx, `SELECT run_id,node_id,spec,status FROM job_runs
		WHERE status IN ('assigned','running','uncertain')`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, nodeID string
		var state string
		var raw []byte
		if err := rows.Scan(&id, &nodeID, &raw, &state); err != nil {
			return err
		}
		var spec models.JobSpec
		if err := json.Unmarshal(raw, &spec); err != nil {
			return fmt.Errorf("decode job %s: %w", id, err)
		}
		node := nodes[nodeID]
		if node == nil || math.MaxUint64-node.reservedCPU < spec.CPUMillicores ||
			math.MaxUint64-node.reservedMemory < spec.MemoryBytes {
			return fmt.Errorf("invalid job resource reservation for %s", id)
		}
		node.reservedCPU += spec.CPUMillicores
		node.reservedMemory += spec.MemoryBytes
		if state != "uncertain" {
			node.jobBusy = true
		}
	}
	return rows.Err()
}

func (s *Scheduler) assignQueuedJobs(ctx context.Context, tx *sql.Tx, nodes map[string]*schedulerNode, now time.Time) error {
	rows, err := tx.QueryContext(ctx, `SELECT run_id,spec FROM job_runs WHERE status='queued'
		ORDER BY COALESCE(scheduled_at,created_at),created_at,run_id`)
	if err != nil {
		return err
	}
	type queued struct {
		id   string
		spec models.JobSpec
	}
	var waiting []queued
	for rows.Next() {
		var item queued
		var raw []byte
		if err := rows.Scan(&item.id, &raw); err != nil {
			rows.Close()
			return err
		}
		if err := json.Unmarshal(raw, &item.spec); err != nil {
			rows.Close()
			return fmt.Errorf("decode job %s: %w", item.id, err)
		}
		waiting = append(waiting, item)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, job := range waiting {
		requirements := models.App{AppConfig: models.AppConfig{
			CPUMillicores: job.spec.CPUMillicores, MemoryBytes: job.spec.MemoryBytes, TargetArch: job.spec.TargetArch,
		}}
		var candidates []*schedulerNode
		for _, node := range nodes {
			if node.jobs && (!job.spec.PullImage || node.imagePull) && !node.jobBusy && s.secrets.HasNodeToken(node.id) && canFit(node, requirements, now) {
				candidates = append(candidates, node)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			if candidates[i].reservedCPU != candidates[j].reservedCPU {
				return candidates[i].reservedCPU < candidates[j].reservedCPU
			}
			return candidates[i].id < candidates[j].id
		})
		if len(candidates) == 0 {
			continue
		}
		node := candidates[0]
		assigned, err := repository.AssignQueuedJob(ctx, tx, job.id, node.id, now)
		if err != nil {
			return err
		}
		if assigned {
			node.reservedCPU += job.spec.CPUMillicores
			node.reservedMemory += job.spec.MemoryBytes
			node.jobBusy = true
		}
	}
	return nil
}
