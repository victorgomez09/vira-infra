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
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM schema_migrations`).Scan(&applied); err != nil || applied != 16 {
			t.Fatalf("expected sixteen migrations applied once each, got %d: %v", applied, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDeploymentHistoryMigrationBackfillsPublishedBuilds(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "v13.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	files, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() >= "014_" {
			break
		}
		script, err := migrations.FS.ReadFile(file.Name())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(script)); err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, `INSERT INTO schema_migrations (version) VALUES (?)`, file.Name()); err != nil {
			t.Fatal(err)
		}
	}
	rows := []struct {
		id, status, artifact, failure string
		wantPublished                 bool
	}{
		{"published", "published", "image:v1", "", true},
		{"succeeded", "succeeded", "image:v2", "", true},
		{"apply-failed", "failed", "image:v3", "could not apply application: conflict", true},
		{"build-failed", "failed", "image:v4", "build failed", false},
		{"no-artifact", "failed", "", "could not apply application: conflict", false},
	}
	for _, row := range rows {
		if _, err := db.ExecContext(ctx, `INSERT INTO builds
			(build_id,slug,manifest,repository,revision,image,registry,arch,status,error,created_at,artifact)
			VALUES (?,?, '{}','','','','','',?,?,123,?)`,
			row.id, row.id, row.status, row.failure, row.artifact); err != nil {
			t.Fatal(err)
		}
	}
	if err := migrations.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		var requested bool
		var published sql.NullInt64
		if err := db.QueryRowContext(ctx, `SELECT build_requested,published_at FROM builds WHERE build_id=?`, row.id).Scan(&requested, &published); err != nil {
			t.Fatal(err)
		}
		if !requested || published.Valid != row.wantPublished || (published.Valid && published.Int64 != 123) {
			t.Errorf("%s: requested=%t published=%v", row.id, requested, published)
		}
	}
}
