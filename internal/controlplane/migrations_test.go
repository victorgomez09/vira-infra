package controlplane

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/controlplane/migrations"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"google.golang.org/protobuf/encoding/protojson"
)

func TestMigrationsUpgradeExistingUnversionedSQLite(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer legacy.Close()
	schema, err := migrations.FS.ReadFile("001_baseline.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, string(schema)); err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.ExecContext(ctx, `
		INSERT INTO nodes (node_id, hostname, wg_ip, arch, last_heartbeat, revision)
		VALUES ('node-1','worker','10.0.0.1','amd64',1000,7);
		INSERT INTO placements (placement_id,node_id,app_id,spec,status)
		VALUES ('manual-1','node-1','legacy-app','{"image":"old:v1"}','{"state":"running"}');
	`); err != nil {
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	for i := 0; i < 2; i++ {
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		view, err := services.NewPlacements(store.PlacementStore, SecretService{}).Observed(ctx, "node-1")
		if err != nil {
			t.Fatal(err)
		}
		if view.Revision != 7 || len(view.Placements) != 1 || view.Placements[0].GetSpec().GetImage() != "old:v1" ||
			view.Placements[0].GetStatus().GetState() != "running" {
			t.Fatalf("migration did not preserve the old assignment: %s", protojson.Format(view))
		}
		var applied int
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != 5 {
			t.Fatalf("expected five migrations applied once each, got %d: %v", applied, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
