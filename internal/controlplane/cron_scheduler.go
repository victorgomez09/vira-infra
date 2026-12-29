package controlplane

import (
	"context"
	"database/sql"
	"fmt"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

type cronCursor struct {
	id, schedule string
	spec         []byte
	next         int64
}

func readCronCursors(ctx context.Context, tx *sql.Tx) ([]cronCursor, error) {
	rows, err := tx.QueryContext(ctx, `SELECT cron_id,schedule,spec,next_at FROM cron_jobs ORDER BY cron_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var cursors []cronCursor
	for rows.Next() {
		var cursor cronCursor
		if err := rows.Scan(&cursor.id, &cursor.schedule, &cursor.spec, &cursor.next); err != nil {
			return nil, err
		}
		cursors = append(cursors, cursor)
	}
	return cursors, rows.Err()
}

// Startup skips elapsed slots while retaining executions already in job_runs.
func (s *Scheduler) resetCronCursors(ctx context.Context, now time.Time) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	cursors, err := readCronCursors(ctx, tx)
	if err != nil {
		return err
	}
	for _, cursor := range cursors {
		schedule, err := services.ParseCron(cursor.schedule)
		if err != nil {
			return fmt.Errorf("invalid stored cron %s: %w", cursor.id, err)
		}
		next := schedule.Next(now.UTC())
		if next.IsZero() {
			return fmt.Errorf("cron %s has no future occurrence", cursor.id)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cron_jobs SET next_at=? WHERE cron_id=?`, next.UnixMilli(), cursor.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func enqueueDueCronJobs(ctx context.Context, tx *sql.Tx, now time.Time) error {
	cursors, err := readCronCursors(ctx, tx)
	if err != nil {
		return err
	}
	const batchLimit = 1000
	queued := 0
	for _, cursor := range cursors {
		if cursor.next > now.UnixMilli() {
			continue
		}
		schedule, err := services.ParseCron(cursor.schedule)
		if err != nil {
			return fmt.Errorf("invalid stored cron %s: %w", cursor.id, err)
		}
		for cursor.next <= now.UnixMilli() && queued < batchLimit {
			id := uuid.New().String()
			serial := "cron:" + cursor.id
			if _, err := tx.ExecContext(ctx, `INSERT INTO job_runs
				(run_id,kind,serial_key,scheduled_at,spec,secret_owner,status,created_at,updated_at)
				VALUES(?,'cron',?,?,?,?,'queued',?,?)`,
				id, serial, cursor.next, cursor.spec, serial, now.UnixMilli(), now.UnixMilli()); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO job_run_secrets(run_id,filename,mount_path,ciphertext)
				SELECT ?,filename,mount_path,ciphertext FROM cron_job_secrets WHERE cron_id=?`, id, cursor.id); err != nil {
				return err
			}
			next := schedule.Next(time.UnixMilli(cursor.next).UTC())
			if next.IsZero() || next.UnixMilli() <= cursor.next {
				return fmt.Errorf("cron %s has no next occurrence", cursor.id)
			}
			cursor.next = next.UnixMilli()
			queued++
		}
		if _, err := tx.ExecContext(ctx, `UPDATE cron_jobs SET next_at=? WHERE cron_id=?`, cursor.next, cursor.id); err != nil {
			return err
		}
		if queued == batchLimit {
			break
		}
	}
	return nil
}
