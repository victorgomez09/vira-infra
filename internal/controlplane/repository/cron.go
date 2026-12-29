package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

var ErrCronNotFound = errors.New("cron job not found")

func (s *JobStore) CreateCron(ctx context.Context, job models.CronJob, secrets []models.EncryptedSecret) error {
	if !validation.Identifier.MatchString(job.ID) || job.Schedule == "" || job.NextAt.IsZero() || job.CreatedAt.IsZero() {
		return errors.New("invalid cron job")
	}
	spec, err := json.Marshal(job.Spec)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `INSERT INTO cron_jobs(cron_id,schedule,spec,next_at,created_at)
		VALUES(?,?,?,?,?)`, job.ID, job.Schedule, spec, job.NextAt.UnixMilli(), job.CreatedAt.UnixMilli()); err != nil {
		return err
	}
	for _, secret := range secrets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO cron_job_secrets(cron_id,filename,mount_path,ciphertext)
			VALUES(?,?,?,?)`, job.ID, secret.Filename, secret.MountPath, secret.Ciphertext); err != nil {
			return err
		}
	}
	return commitAndNotify(tx, s.notify)
}

func (s *JobStore) GetCron(ctx context.Context, id string) (models.CronJob, error) {
	var job models.CronJob
	var spec []byte
	var next, created int64
	err := s.db.QueryRowContext(ctx, `SELECT cron_id,schedule,spec,next_at,created_at FROM cron_jobs WHERE cron_id=?`,
		id).Scan(&job.ID, &job.Schedule, &spec, &next, &created)
	if errors.Is(err, sql.ErrNoRows) {
		return job, ErrCronNotFound
	}
	if err != nil {
		return job, err
	}
	if err := json.Unmarshal(spec, &job.Spec); err != nil {
		return job, fmt.Errorf("decode cron job %s: %w", id, err)
	}
	job.NextAt, job.CreatedAt = time.UnixMilli(next).UTC(), time.UnixMilli(created).UTC()
	job.Secrets = []models.SecretRef{}
	rows, err := s.db.QueryContext(ctx, `SELECT filename,mount_path FROM cron_job_secrets WHERE cron_id=? ORDER BY filename`, id)
	if err != nil {
		return job, err
	}
	defer rows.Close()
	for rows.Next() {
		var secret models.SecretRef
		if err := rows.Scan(&secret.Filename, &secret.MountPath); err != nil {
			return job, err
		}
		job.Secrets = append(job.Secrets, secret)
	}
	return job, rows.Err()
}

func (s *JobStore) DeleteCron(ctx context.Context, id string) error {
	result, err := s.db.ExecContext(ctx, `DELETE FROM cron_jobs WHERE cron_id=?`, id)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrCronNotFound
	}
	s.notify()
	return nil
}

func (s *JobStore) ListJobRuns(ctx context.Context, cronID string, limit, offset int) ([]models.JobRun, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT run_id FROM job_runs WHERE (?='' OR (kind='cron' AND serial_key=?))
		ORDER BY COALESCE(scheduled_at,created_at) DESC,run_id DESC LIMIT ? OFFSET ?`, cronID, "cron:"+cronID, limit, offset)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var runID string
		if err := rows.Scan(&runID); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, runID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	runs := make([]models.JobRun, 0, len(ids))
	for _, runID := range ids {
		run, err := s.GetJob(ctx, runID)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	return runs, nil
}

func (s *JobStore) ListCron(ctx context.Context, limit, offset int) ([]models.CronJob, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT cron_id FROM cron_jobs ORDER BY created_at DESC,cron_id DESC LIMIT ? OFFSET ?`, limit, offset)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	jobs := make([]models.CronJob, 0, len(ids))
	for _, id := range ids {
		job, err := s.GetCron(ctx, id)
		if err != nil {
			return nil, err
		}
		jobs = append(jobs, job)
	}
	return jobs, nil
}
