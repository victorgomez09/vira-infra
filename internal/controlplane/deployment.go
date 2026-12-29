package controlplane

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log"
	"time"
)

func (s *Server) RunDeployments(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if _, err := s.store.db.ExecContext(ctx, `UPDATE builds SET status='queued',node_id=NULL,lease=NULL,lease_until=NULL
			WHERE status='building' AND lease_until<?`, time.Now().UnixMilli()); err != nil && ctx.Err() == nil {
			log.Printf("requeue expired builds: %v", err)
		}
		if err := s.applyPublishedDeployment(ctx); err != nil && ctx.Err() == nil {
			log.Printf("apply deployment: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.deploymentsCh:
		case <-ticker.C:
		}
	}
}

func (s *Server) applyPublishedDeployment(ctx context.Context) error {
	var id, image string
	var appID sql.NullString
	var version sql.NullInt64
	err := s.store.db.QueryRowContext(ctx, `SELECT build_id,artifact,app_id,expected_version
		FROM builds WHERE status='published' ORDER BY created_at,build_id LIMIT 1`).
		Scan(&id, &image, &appID, &version)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if !appID.Valid || !version.Valid {
		err = errors.New("deployment is not associated with an existing application")
	} else {
		_, err = s.apps.ApplyDeployment(ctx, appID.String, uint32(version.Int64), image, id)
	}
	if err != nil {
		log.Printf("deployment %s failed: %v", id, err)
		_, updateErr := s.store.db.ExecContext(ctx, `UPDATE builds SET status='failed',error=?
			WHERE build_id=? AND status='published'`, fmt.Sprintf("could not apply application: %v", err), id)
		return updateErr
	}
	return nil
}
