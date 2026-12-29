package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

type SchedulerStore struct{ db *sql.DB }

func NewSchedulerStore(db *sql.DB) SchedulerStore { return SchedulerStore{db: db} }

type schedulerTx struct{ tx *sql.Tx }

func (s SchedulerStore) Reconcile(ctx context.Context, fn func(services.SchedulerTx) error) (bool, error) {
	var before, after int64
	err := inTx(ctx, s.db, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
			return err
		}
		if err := fn(schedulerTx{tx}); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after)
	})
	return err == nil && after != before, err
}

func (s SchedulerStore) CronTransaction(ctx context.Context, fn func(services.CronTx) error) error {
	return inTx(ctx, s.db, func(tx *sql.Tx) error { return fn(schedulerTx{tx}) })
}

func (t schedulerTx) MarkLostJobsUncertain(ctx context.Context, cutoff, now time.Time) error {
	return MarkLostJobsUncertain(ctx, t.tx, cutoff, now)
}

func (t schedulerTx) Apps(ctx context.Context) ([]models.App, error) {
	return ReadApps(ctx, t.tx, "")
}

func (t schedulerTx) Nodes(ctx context.Context) (map[string]*models.SchedulerNode, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT node_id, arch, last_heartbeat, self_fencing, route_coordination, tcp_health, l4_services, jobs, image_pull, metrics FROM nodes ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := make(map[string]*models.SchedulerNode)
	for rows.Next() {
		n := &models.SchedulerNode{}
		var last int64
		var metrics []byte
		if err := rows.Scan(&n.ID, &n.Arch, &last, &n.Fencing, &n.RouteSupport, &n.TCPHealth, &n.L4Services, &n.Jobs, &n.ImagePull, &metrics); err != nil {
			return nil, err
		}
		n.LastSeen = time.UnixMilli(last)
		if metrics != nil {
			if err := protojson.Unmarshal(metrics, &n.Metrics); err != nil {
				return nil, fmt.Errorf("decode metrics for node %s: %w", n.ID, err)
			}
			n.HasMetrics = true
		}
		nodes[n.ID] = n
	}
	return nodes, rows.Err()
}

func (t schedulerTx) Replicas(ctx context.Context) ([]models.ScheduledReplica, error) {
	rows, err := t.tx.QueryContext(ctx, `
		SELECT p.placement_id, p.node_id, p.managed_app_id, p.desired_version, p.status,
		       CASE WHEN p.desired_version IS NULL THEN a.config ELSE r.config END, p.spec,
		       p.rollout_from_version, previous.config, p.route_draining
		FROM placements p LEFT JOIN apps a ON a.app_id=p.managed_app_id
		LEFT JOIN app_revisions r ON r.app_id=p.managed_app_id AND r.version=p.desired_version
		LEFT JOIN app_revisions previous ON previous.app_id=p.managed_app_id AND previous.version=p.rollout_from_version
		ORDER BY p.placement_id`)
	return collect(rows, err, func(rows *sql.Rows) (models.ScheduledReplica, error) {
		var p models.ScheduledReplica
		var app sql.NullString
		var version, rollout sql.Null[uint32]
		var state, config, spec, oldConfig []byte
		if err := rows.Scan(&p.ID, &p.Node, &app, &version, &state, &config, &spec, &rollout, &oldConfig, &p.Draining); err != nil {
			return p, err
		}
		if app.Valid {
			var cfg models.AppConfig
			if err := json.Unmarshal(config, &cfg); err != nil {
				return p, fmt.Errorf("decode config for placement %s: %w", p.ID, err)
			}
			p.CPU, p.Memory, p.Arch = cfg.CPUMillicores, cfg.MemoryBytes, cfg.TargetArch
		} else {
			var manual pb.PlacementSpec
			if err := protojson.Unmarshal(spec, &manual); err != nil {
				return p, fmt.Errorf("decode placement %s: %w", p.ID, err)
			}
			p.CPU, p.Memory = manual.CpuMillicores, manual.MemoryBytes
		}
		if rollout.Valid {
			var cfg models.AppConfig
			if err := json.Unmarshal(oldConfig, &cfg); err != nil {
				return p, fmt.Errorf("decode previous config for placement %s: %w", p.ID, err)
			}
			p.OldCPU, p.OldMemory, p.Rollout = cfg.CPUMillicores, cfg.MemoryBytes, true
		}
		if !version.Valid {
			return p, nil
		}
		p.App, p.Version = app.String, version.V
		if state != nil {
			p.Status = &pb.PlacementStatus{}
			if err := protojson.Unmarshal(state, p.Status); err != nil {
				return p, fmt.Errorf("decode status for placement %s: %w", p.ID, err)
			}
		}
		return p, nil
	})
}

func (t schedulerTx) JobReservations(ctx context.Context) ([]models.JobReservation, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT run_id,node_id,spec,status FROM job_runs
		WHERE status IN ('assigned','running','uncertain')`)
	return collect(rows, err, func(rows *sql.Rows) (models.JobReservation, error) {
		var job models.JobReservation
		var raw []byte
		if err := rows.Scan(&job.ID, &job.NodeID, &raw, &job.Status); err != nil {
			return job, err
		}
		if err := json.Unmarshal(raw, &job.Spec); err != nil {
			return job, fmt.Errorf("decode job %s: %w", job.ID, err)
		}
		return job, nil
	})
}

func (t schedulerTx) QueuedJobs(ctx context.Context) ([]models.PendingJob, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT run_id,spec FROM job_runs WHERE status='queued'
		ORDER BY COALESCE(scheduled_at,created_at),created_at,run_id`)
	return collect(rows, err, func(rows *sql.Rows) (models.PendingJob, error) {
		var job models.PendingJob
		var raw []byte
		if err := rows.Scan(&job.ID, &raw); err != nil {
			return job, err
		}
		if err := json.Unmarshal(raw, &job.Spec); err != nil {
			return job, fmt.Errorf("decode job %s: %w", job.ID, err)
		}
		return job, nil
	})
}

func (t schedulerTx) AssignJob(ctx context.Context, id, nodeID string, now time.Time) (bool, error) {
	return AssignQueuedJob(ctx, t.tx, id, nodeID, now)
}

func (t schedulerTx) MigrationBlocked(ctx context.Context, appID string, version uint32) (bool, error) {
	var blocked bool
	err := t.tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs
		WHERE kind='migration' AND app_id=? AND app_version<=? AND status<>'succeeded')`,
		appID, version).Scan(&blocked)
	return blocked, err
}

func (t schedulerTx) LastScale(ctx context.Context, appID string) (time.Time, error) {
	var last int64
	err := t.tx.QueryRowContext(ctx, `SELECT last_scale_at FROM app_scheduling WHERE app_id=?`, appID).Scan(&last)
	return time.UnixMilli(last), err
}

func (t schedulerTx) SetDesiredReplicas(ctx context.Context, appID string, desired int, now time.Time) error {
	return execTx(ctx, t.tx, `UPDATE app_scheduling SET desired_replicas=?, last_scale_at=? WHERE app_id=?`,
		desired, now.UnixMilli(), appID)
}

func (t schedulerTx) MovePlacement(ctx context.Context, id, nodeID string) error {
	return execTx(ctx, t.tx, `UPDATE placements SET node_id=?, status=NULL, rollout_from_version=NULL WHERE placement_id=?`, nodeID, id)
}

func (t schedulerTx) ResumePlacement(ctx context.Context, id string) error {
	if err := execTx(ctx, t.tx, `UPDATE placements SET route_draining=0 WHERE placement_id=?`, id); err != nil {
		return err
	}
	return execTx(ctx, t.tx, `DELETE FROM route_drains WHERE placement_id=?`, id)
}

func (t schedulerTx) CreatePlacement(ctx context.Context, id, nodeID, appID string, version uint32) error {
	return execTx(ctx, t.tx, `INSERT INTO placements (placement_id,node_id,app_id,managed_app_id,desired_version) VALUES (?,?,?,?,?)`,
		id, nodeID, appID, appID, version)
}

func (t schedulerTx) DrainPlacement(ctx context.Context, id string) error {
	return execTx(ctx, t.tx, `UPDATE placements SET route_draining=1 WHERE placement_id=?`, id)
}

func (t schedulerTx) DeletePlacement(ctx context.Context, id string) error {
	return execTx(ctx, t.tx, `DELETE FROM placements WHERE placement_id=?`, id)
}

func (t schedulerTx) StartRollout(ctx context.Context, id string, version, previous uint32) error {
	return execTx(ctx, t.tx, `UPDATE placements SET desired_version=?, rollout_from_version=? WHERE placement_id=?`,
		version, previous, id)
}

func (t schedulerTx) CompleteRollout(ctx context.Context, id string) error {
	return execTx(ctx, t.tx, `UPDATE placements SET rollout_from_version=NULL WHERE placement_id=?`, id)
}

func (t schedulerTx) BumpNodes(ctx context.Context, ids ...string) error {
	return bumpNodes(ctx, t.tx, ids...)
}

func (t schedulerTx) CronCursors(ctx context.Context) ([]models.CronCursor, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT cron_id,schedule,spec,next_at FROM cron_jobs ORDER BY cron_id`)
	return collect(rows, err, func(rows *sql.Rows) (models.CronCursor, error) {
		var cursor models.CronCursor
		err := rows.Scan(&cursor.ID, &cursor.Schedule, &cursor.Spec, &cursor.Next)
		return cursor, err
	})
}

func (t schedulerTx) SetCronNext(ctx context.Context, id string, next int64) error {
	return execTx(ctx, t.tx, `UPDATE cron_jobs SET next_at=? WHERE cron_id=?`, next, id)
}

func (t schedulerTx) EnqueueCronRun(ctx context.Context, runID string, cursor models.CronCursor, now time.Time) error {
	serial := "cron:" + cursor.ID
	if err := execTx(ctx, t.tx, `INSERT INTO job_runs
		(run_id,kind,serial_key,scheduled_at,spec,secret_owner,status,created_at,updated_at)
		VALUES(?,'cron',?,?,?,?,'queued',?,?)`,
		runID, serial, cursor.Next, cursor.Spec, serial, now.UnixMilli(), now.UnixMilli()); err != nil {
		return err
	}
	return execTx(ctx, t.tx, `INSERT INTO job_run_secrets(run_id,filename,mount_path,ciphertext)
		SELECT ?,filename,mount_path,ciphertext FROM cron_job_secrets WHERE cron_id=?`, runID, cursor.ID)
}
