package repository

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

var (
	ErrJobNotFound   = errors.New("job run not found")
	ErrJobTransition = errors.New("job run state does not permit this operation")
)

const JobNodeLostAfter = time.Minute

type JobStore struct {
	db     *sql.DB
	notify func()
}

func NewJobStore(db *sql.DB, notify func()) *JobStore {
	return &JobStore{db: db, notify: notify}
}

// EnqueueJob persists the immutable specification and encrypted secret snapshot together.
func (s *JobStore) EnqueueJob(ctx context.Context, run models.JobRun, secrets []models.EncryptedSecret, now time.Time) error {
	if !validation.Identifier.MatchString(run.ID) ||
		(run.Kind != "job" && run.Kind != "cron") ||
		(run.Status != "" && run.Status != "queued") || now.IsZero() {
		return errors.New("invalid job run")
	}
	if run.SecretOwner != "job:"+run.ID {
		return errors.New("invalid job secret owner")
	}
	spec, err := json.Marshal(run.Spec)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.ExecContext(ctx, `INSERT INTO job_runs
		(run_id,kind,serial_key,scheduled_at,app_id,app_version,spec,secret_owner,status,created_at,updated_at)
		VALUES (?,?,?,?,?,?,?,?,'queued',?,?)`,
		run.ID, run.Kind, run.SerialKey, run.ScheduledAt, run.AppID, run.AppVersion,
		spec, run.SecretOwner, now.UnixMilli(), now.UnixMilli())
	if err != nil {
		return err
	}
	for _, secret := range secrets {
		if _, err := tx.ExecContext(ctx, `INSERT INTO job_run_secrets
			(run_id,filename,mount_path,ciphertext) VALUES (?,?,?,?)`,
			run.ID, secret.Filename, secret.MountPath, secret.Ciphertext); err != nil {
			return err
		}
	}
	return commitAndNotify(tx, s.notify)
}

// EnqueueMigration snapshots the specified revision and its encrypted secrets
// in the same transaction, rather than reading the current application config.
func (s *JobStore) EnqueueMigration(ctx context.Context, id, appID string, version uint32, command []string, now time.Time) error {
	if !validation.Identifier.MatchString(id) || !validation.Identifier.MatchString(appID) ||
		version == 0 || len(command) == 0 || now.IsZero() {
		return errors.New("invalid migration")
	}
	for _, arg := range command {
		if strings.ContainsRune(arg, 0) {
			return errors.New("invalid migration command")
		}
	}
	if strings.TrimSpace(command[0]) == "" {
		return errors.New("invalid migration command")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := enqueueMigrationTx(ctx, tx, id, appID, version, command, now); err != nil {
		return err
	}
	return commitAndNotify(tx, s.notify)
}

func enqueueMigrationTx(ctx context.Context, tx *sql.Tx, id, appID string, version uint32, command []string, now time.Time) error {
	var raw []byte
	if err := tx.QueryRowContext(ctx, `SELECT config FROM app_revisions WHERE app_id=? AND version=?`,
		appID, version).Scan(&raw); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return models.ErrAppNotFound
		}
		return err
	}
	var app models.AppConfig
	if err := json.Unmarshal(raw, &app); err != nil {
		return fmt.Errorf("decode revision %s/%d: %w", appID, version, err)
	}
	if err := validateMigrationSecretMounts(ctx, tx, appID, version, app.Volumes); err != nil {
		return err
	}
	spec, err := json.Marshal(models.JobSpec{
		Image: app.Image, Command: command, EnvVars: app.EnvVars, Volumes: app.Volumes,
		CPUMillicores: app.CPUMillicores, MemoryBytes: app.MemoryBytes, TargetArch: app.TargetArch, PullImage: app.PullImage,
	})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_runs
		(run_id,kind,serial_key,app_id,app_version,spec,secret_owner,status,created_at,updated_at)
		VALUES (?,'migration',?,?,?,?,?,'queued',?,?)`,
		id, "migration:"+appID, appID, version, spec, appID, now.UnixMilli(), now.UnixMilli()); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO job_run_secrets(run_id,filename,mount_path,ciphertext)
		SELECT ?,filename,mount_path,ciphertext FROM app_revision_secrets WHERE app_id=? AND version=?`,
		id, appID, version); err != nil {
		return err
	}
	return nil
}

func validateMigrationSecretMounts(ctx context.Context, tx *sql.Tx, appID string, version uint32, volumes []models.AppVolume) error {
	for _, volume := range volumes {
		var duplicate bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM app_revision_secrets
			WHERE app_id=? AND version=? AND mount_path=?)`, appID, version, volume.ContainerPath).Scan(&duplicate); err != nil {
			return err
		}
		if duplicate {
			return models.ErrInvalidSecret
		}
	}
	return nil
}

func (s *JobStore) GetJob(ctx context.Context, id string) (models.JobRun, error) {
	var run models.JobRun
	var spec []byte
	var created, updated int64
	err := s.db.QueryRowContext(ctx, `SELECT run_id,kind,serial_key,scheduled_at,app_id,app_version,
		spec,secret_owner,status,node_id,exit_code,resolution,created_at,updated_at FROM job_runs WHERE run_id=?`,
		id).Scan(&run.ID, &run.Kind, &run.SerialKey, &run.ScheduledAt, &run.AppID, &run.AppVersion,
		&spec, &run.SecretOwner, &run.Status, &run.NodeID, &run.ExitCode, &run.Resolution, &created, &updated)
	if errors.Is(err, sql.ErrNoRows) {
		return run, ErrJobNotFound
	}
	if err != nil {
		return run, err
	}
	if err := json.Unmarshal(spec, &run.Spec); err != nil {
		return run, fmt.Errorf("decode job run %s: %w", id, err)
	}
	run.CreatedAt, run.UpdatedAt = time.UnixMilli(created).UTC(), time.UnixMilli(updated).UTC()
	return run, nil
}

func (s *JobStore) JobSecrets(ctx context.Context, id string) ([]models.EncryptedSecret, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT s.filename,s.mount_path,s.ciphertext
		FROM job_runs j LEFT JOIN job_run_secrets s ON s.run_id=j.run_id
		WHERE j.run_id=? ORDER BY s.filename`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []models.EncryptedSecret
	found := false
	for rows.Next() {
		found = true
		var filename, mountPath sql.NullString
		var secret models.EncryptedSecret
		if err := rows.Scan(&filename, &mountPath, &secret.Ciphertext); err != nil {
			return nil, err
		}
		if !filename.Valid {
			continue
		}
		secret.Filename, secret.MountPath = filename.String, mountPath.String
		result = append(result, secret)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if !found {
		return nil, ErrJobNotFound
	}
	return result, nil
}

// AssignJob never reassigns an existing attempt. Serial keys prevent overlapping
// executions, including an execution whose outcome has become uncertain.
func (s *JobStore) AssignJob(ctx context.Context, id, nodeID string, now time.Time) error {
	assigned, err := AssignQueuedJob(ctx, s.db, id, nodeID, now)
	if err != nil {
		return err
	}
	if !assigned {
		return ErrJobTransition
	}
	s.notify()
	return nil
}

type jobExecutor interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func AssignQueuedJob(ctx context.Context, db jobExecutor, id, nodeID string, now time.Time) (bool, error) {
	result, err := db.ExecContext(ctx, `UPDATE job_runs AS current SET status='assigned',node_id=?,updated_at=?
		WHERE run_id=? AND status='queued' AND (
			kind<>'migration' OR NOT EXISTS (SELECT 1 FROM job_runs earlier
				WHERE earlier.kind='migration' AND earlier.app_id=current.app_id
				AND earlier.app_version<current.app_version AND earlier.status<>'succeeded')
		) AND (
			serial_key IS NULL OR (
				NOT EXISTS (SELECT 1 FROM job_runs other WHERE other.serial_key=current.serial_key
					AND other.status IN ('assigned','running','uncertain')) AND
				NOT EXISTS (SELECT 1 FROM job_runs other WHERE other.serial_key=current.serial_key
					AND other.status='queued' AND (COALESCE(other.scheduled_at,other.created_at) < COALESCE(current.scheduled_at,current.created_at)
					OR (COALESCE(other.scheduled_at,other.created_at) = COALESCE(current.scheduled_at,current.created_at)
						AND (other.created_at < current.created_at OR (other.created_at=current.created_at AND other.run_id<current.run_id)))))
			))`, nodeID, now.UnixMilli(), id)
	if err != nil {
		return false, err
	}
	count, err := result.RowsAffected()
	return count == 1, err
}

func (s *JobStore) StartJob(ctx context.Context, id, nodeID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE job_runs SET status='running',updated_at=?
		WHERE run_id=? AND node_id=? AND status='assigned'`, now.UnixMilli(), id, nodeID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		var identical bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs
			WHERE run_id=? AND node_id=? AND status='running')`, id, nodeID).Scan(&identical); err != nil {
			return err
		}
		if !identical {
			return ErrJobTransition
		}
		return tx.Commit()
	}
	return commitAndNotify(tx, s.notify)
}

// FinishJob accepts duplicate identical reports but never resolves uncertainty.
func (s *JobStore) FinishJob(ctx context.Context, id, nodeID string, exitCode int, now time.Time) error {
	state := "failed"
	if exitCode == 0 {
		state = "succeeded"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE job_runs SET status=?,exit_code=?,updated_at=?
		WHERE run_id=? AND node_id=? AND status IN ('assigned','running')`, state, exitCode, now.UnixMilli(), id, nodeID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		var identical bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs
			WHERE run_id=? AND node_id=? AND status=? AND exit_code=?)`, id, nodeID, state, exitCode).Scan(&identical); err != nil {
			return err
		}
		if !identical {
			return ErrJobTransition
		}
		return tx.Commit()
	}
	return commitAndNotify(tx, s.notify)
}

func (s *JobStore) MarkNodeJobsUncertain(ctx context.Context, nodeID string, now time.Time) (int64, error) {
	result, err := s.db.ExecContext(ctx, `UPDATE job_runs SET status='uncertain',updated_at=?
		WHERE node_id=? AND status IN ('assigned','running')`, now.UnixMilli(), nodeID)
	if err != nil {
		return 0, err
	}
	count, err := result.RowsAffected()
	if err == nil && count > 0 {
		s.notify()
	}
	return count, err
}

func (s *JobStore) MarkJobUncertain(ctx context.Context, id, nodeID string, now time.Time) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `UPDATE job_runs SET status='uncertain',updated_at=?
		WHERE run_id=? AND node_id=? AND status IN ('assigned','running')`, now.UnixMilli(), id, nodeID)
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count == 0 {
		var identical bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs
			WHERE run_id=? AND node_id=? AND status='uncertain')`, id, nodeID).Scan(&identical); err != nil {
			return err
		}
		if !identical {
			return ErrJobTransition
		}
		return tx.Commit()
	}
	return commitAndNotify(tx, s.notify)
}

func (s *JobStore) AcknowledgeJobCleanup(ctx context.Context, id, nodeID string) error {
	result, err := s.db.ExecContext(ctx, `UPDATE job_runs SET cleanup_ack=1
		WHERE run_id=? AND node_id=? AND status IN ('succeeded','failed') AND resolution IS NULL`, id, nodeID)
	return s.jobUpdateResult(result, err)
}

// MarkLostJobsUncertain participates in the scheduler transaction so a lost
// attempt cannot be reassigned by the same reconciliation.
func MarkLostJobsUncertain(ctx context.Context, tx *sql.Tx, cutoff, now time.Time) error {
	_, err := tx.ExecContext(ctx, `UPDATE job_runs SET status='uncertain',updated_at=?
		WHERE status IN ('assigned','running') AND node_id IN
			(SELECT node_id FROM nodes WHERE last_heartbeat<?)`, now.UnixMilli(), cutoff.UnixMilli())
	return err
}

// ResolveJob requires an explicit operator explanation and cannot be performed by an agent.
func (s *JobStore) ResolveJob(ctx context.Context, id string, exitCode int, explanation string, now time.Time) error {
	if strings.TrimSpace(explanation) == "" || len(explanation) > 1024 {
		return errors.New("a resolution explanation is required")
	}
	state := "failed"
	if exitCode == 0 {
		state = "succeeded"
	}
	result, err := s.db.ExecContext(ctx, `UPDATE job_runs SET status=?,exit_code=?,
		resolution=CASE WHEN status='failed' THEN 'previous exit code ' || exit_code || ': ' || ? ELSE ? END,updated_at=?
		WHERE run_id=? AND (status='uncertain' OR (kind='migration' AND status='failed' AND ?=0))`,
		state, exitCode, explanation, explanation, now.UnixMilli(), id, exitCode)
	return s.jobUpdateResult(result, err)
}

func (s *JobStore) jobUpdateResult(result sql.Result, err error) error {
	if err != nil {
		return err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if count != 1 {
		return ErrJobTransition
	}
	s.notify()
	return nil
}
