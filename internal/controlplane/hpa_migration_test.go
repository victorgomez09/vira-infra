package controlplane

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/controlplane/migrations"
)

func TestExistingAppsConvertToFixedReplicas(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "v15.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version TEXT PRIMARY KEY NOT NULL)`); err != nil {
		t.Fatal(err)
	}
	files, err := migrations.FS.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		if file.Name() >= "016_" {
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
	_, err = db.ExecContext(ctx, `
		INSERT INTO nodes(node_id,hostname,wg_ip,arch,last_heartbeat) VALUES ('n','node','127.0.0.1','amd64',1);
		INSERT INTO apps(app_id,slug,config,config_version) VALUES
			('manual','manual','{"slug":"manual","image":"nginx"}',2),
			('auto','auto','{"slug":"auto","image":"nginx"}',4),
			('empty','empty','{"slug":"empty","image":"nginx"}',1),
			('pending','pending','{"slug":"pending","image":""}',1);
		INSERT INTO app_secrets(app_id,filename,mount_path,ciphertext) VALUES ('manual','key','/key',x'0102');
		INSERT INTO app_revisions(app_id,version,config) VALUES ('auto',4,'{"slug":"auto","image":"nginx"}');
		INSERT INTO app_scheduling(app_id,min_replicas,max_replicas,target_cpu_percent,desired_replicas)
			VALUES ('auto',1,5,70,3);
		INSERT INTO placements(placement_id,node_id,app_id,managed_app_id,desired_version) VALUES
			('m1','n','manual','manual',NULL),('m2','n','manual','manual',NULL),
			('a1','n','auto','auto',4);
		INSERT INTO pending_app_replicas(placement_id,app_id,node_id) VALUES ('p1','pending','n');
		INSERT INTO job_runs(run_id,kind,app_id,app_version,spec,secret_owner,status,created_at,updated_at)
			VALUES ('migration','migration','auto',4,'{}','auto','queued',1,1);
	`)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		store, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		for id, count := range map[string]int{"manual": 2, "auto": 3, "empty": 0, "pending": 1} {
			apps, err := store.Apps(ctx, id)
			if err != nil || len(apps) != 1 || apps[0].Autoscaling == nil || apps[0].Autoscaling.IsEnabled() ||
				apps[0].ReplicaCount != count || apps[0].Autoscaling.DesiredReplicas != count {
				t.Fatalf("%s migration: %+v %v", id, apps, err)
			}
		}
		var version, secrets int
		if err := store.db.QueryRowContext(ctx, `SELECT desired_version FROM placements WHERE placement_id='m1'`).Scan(&version); err != nil || version != 2 {
			t.Fatalf("manual replica not adopted: %d %v", version, err)
		}
		if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM app_revision_secrets WHERE app_id='manual' AND version=2`).Scan(&secrets); err != nil || secrets != 1 {
			t.Fatalf("manual secret snapshot missing: %d %v", secrets, err)
		}
		var status string
		if err := store.db.QueryRowContext(ctx, `SELECT status FROM job_runs WHERE run_id='migration' AND app_id='auto' AND app_version=4`).Scan(&status); err != nil || status != "queued" {
			t.Fatalf("active migration changed: %q %v", status, err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
