package repository

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

func (s *JobStore) JobNodeConnected(ctx context.Context, nodeID string, since time.Time) (bool, error) {
	var connected bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM nodes
		WHERE node_id=? AND jobs=1 AND last_heartbeat>=?)`, nodeID, since.UnixMilli()).Scan(&connected)
	return connected, err
}

// NodeJob prioritizes finished runs awaiting cleanup over active ones.
func (s *JobStore) NodeJob(ctx context.Context, nodeID string) (string, error) {
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT run_id FROM job_runs WHERE node_id=?
		AND (status IN ('assigned','running') OR
			(status IN ('succeeded','failed') AND resolution IS NULL AND cleanup_ack=0))
		ORDER BY CASE WHEN status IN ('succeeded','failed') THEN 0 ELSE 1 END,created_at,run_id LIMIT 1`, nodeID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

func (s *JobStore) NodeLastSeen(ctx context.Context, nodeID string) (time.Time, bool, error) {
	var last int64
	err := s.db.QueryRowContext(ctx, `SELECT last_heartbeat FROM nodes WHERE node_id=?`, nodeID).Scan(&last)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	return time.UnixMilli(last), err == nil, err
}
