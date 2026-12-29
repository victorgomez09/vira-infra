package repository_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func testRun(id, kind string) models.JobRun {
	return models.JobRun{
		ID: id, Kind: kind, SecretOwner: "job:" + id,
		Spec: models.JobSpec{Image: "image:v1", Command: []string{"run"}, CPUMillicores: 100, MemoryBytes: 1024},
	}
}

func TestJobRunSurvivesRestartAndRequiresManualResolution(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "jobs.db")
	db, err := repository.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO nodes(node_id,hostname,wg_ip,arch,last_heartbeat)
		VALUES('node-1','node','10.0.0.1','amd64',0)`); err != nil {
		t.Fatal(err)
	}
	store := repository.NewJobStore(db, func() {})
	now := time.Now().UTC()
	if err := store.EnqueueJob(ctx, testRun("run-1", "job"), nil, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, "run-1", "node-1", now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.StartJob(ctx, "run-1", "node-1", now); err != nil {
			t.Fatalf("start report must be idempotent: %v", err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db, err = repository.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store = repository.NewJobStore(db, func() {})
	run, err := store.GetJob(ctx, "run-1")
	if err != nil || run.Status != "running" || run.NodeID == nil || *run.NodeID != "node-1" || run.Spec.Image != "image:v1" {
		t.Fatalf("job did not survive restart: %+v, %v", run, err)
	}
	if count, err := store.MarkNodeJobsUncertain(ctx, "node-1", now); err != nil || count != 1 {
		t.Fatalf("mark uncertain: %d %v", count, err)
	}
	if err := store.FinishJob(ctx, "run-1", "node-1", 0, now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("late result resolved an uncertain job: %v", err)
	}
	if err := store.AssignJob(ctx, "run-1", "node-1", now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("uncertain job was reassigned: %v", err)
	}
	if err := store.ResolveJob(ctx, "run-1", 0, "", now); err == nil {
		t.Fatal("accepted resolution without an explanation")
	}
	if err := store.ResolveJob(ctx, "run-1", 0, "verified completion on node", now); err != nil {
		t.Fatal(err)
	}
	run, err = store.GetJob(ctx, "run-1")
	if err != nil || run.Status != "succeeded" || run.Resolution == nil || *run.Resolution != "verified completion on node" {
		t.Fatalf("resolution was not recorded: %+v %v", run, err)
	}
}

func TestCronQueueDoesNotOverlapOrSkipEarlierRun(t *testing.T) {
	ctx := t.Context()
	db, err := repository.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO nodes(node_id,hostname,wg_ip,arch,last_heartbeat)
		VALUES('node-1','node','10.0.0.1','amd64',0),('node-2','node','10.0.0.2','amd64',0)`); err != nil {
		t.Fatal(err)
	}
	store := repository.NewJobStore(db, func() {})
	now := time.Now()
	key := "cron-1"
	first, second := now.Add(time.Minute).UnixMilli(), now.Add(2*time.Minute).UnixMilli()
	a, b := testRun("first", "cron"), testRun("second", "cron")
	a.SerialKey, b.SerialKey, a.ScheduledAt, b.ScheduledAt = &key, &key, &first, &second
	for _, run := range []models.JobRun{b, a} {
		if err := store.EnqueueJob(ctx, run, nil, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.AssignJob(ctx, b.ID, "node-2", now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("later run overtook queued run: %v", err)
	}
	if err := store.AssignJob(ctx, a.ID, "node-1", now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.MarkNodeJobsUncertain(ctx, "node-1", now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, b.ID, "node-2", now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("uncertain run did not block next run: %v", err)
	}
	if err := store.ResolveJob(ctx, a.ID, 1, "verified failure", now); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, node := range []string{"node-1", "node-2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- store.AssignJob(ctx, b.ID, node, now)
		}()
	}
	wg.Wait()
	close(errs)
	succeeded, rejected := 0, 0
	for err := range errs {
		if err == nil {
			succeeded++
		} else if errors.Is(err, repository.ErrJobTransition) {
			rejected++
		} else {
			t.Fatal(err)
		}
	}
	if succeeded != 1 || rejected != 1 {
		t.Fatalf("assignment results: %d succeeded, %d rejected", succeeded, rejected)
	}
}

func TestJobSecretSnapshotAndKeyCheck(t *testing.T) {
	ctx := context.Background()
	db, err := repository.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012"))
	secrets, err := services.NewSecretService(key, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("private", "job")
	sealed, err := secrets.Seal(run.SecretOwner, []models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/run/db"}, Content: []byte("sensitive"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	store := repository.NewJobStore(db, func() {})
	if err := store.EnqueueJob(ctx, run, sealed, time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := repository.CheckSecrets(ctx, db, secrets.Decrypt); err != nil {
		t.Fatal(err)
	}
	if err := repository.CheckSecrets(ctx, db, (services.SecretService{}).Decrypt); err == nil {
		t.Fatal("startup key check ignored job secrets")
	}
	snapshot, err := store.JobSecrets(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	files, err := secrets.Open(run.SecretOwner, snapshot)
	if err != nil || len(files) != 1 || string(files[0].Content) != "sensitive" {
		t.Fatalf("incorrect secret snapshot: %v", err)
	}
	if _, err := store.JobSecrets(ctx, "missing"); !errors.Is(err, repository.ErrJobNotFound) {
		t.Fatalf("missing run reported as empty secrets: %v", err)
	}
}

func TestMigrationSnapshotsTheRequestedRevision(t *testing.T) {
	ctx := t.Context()
	db, err := repository.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	key := base64.StdEncoding.EncodeToString([]byte("12345678901234567890123456789012"))
	secrets, err := services.NewSecretService(key, "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	revision := models.AppConfig{Image: "image:revision-1", CPUMillicores: 100, MemoryBytes: 1024,
		EnvVars: map[string]string{"REVISION": "1"}, Volumes: []models.AppVolume{{Name: "data", ContainerPath: "/data"}}}
	config, err := json.Marshal(revision)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := secrets.Seal("app-1", []models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/run/db"}, Content: []byte("old-secret"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO apps(app_id,slug,config,config_version)
		VALUES('app-1','app',?,2)`, `{"image":"image:current"}`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO app_revisions(app_id,version,config) VALUES('app-1',1,?)`, config); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO app_revision_secrets(app_id,version,filename,mount_path,ciphertext)
		VALUES('app-1',1,?,?,?)`, sealed[0].Filename, sealed[0].MountPath, sealed[0].Ciphertext); err != nil {
		t.Fatal(err)
	}
	store := repository.NewJobStore(db, func() {})
	if err := store.EnqueueMigration(ctx, "migration-1", "app-1", 1, []string{"migrate", "up"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `DELETE FROM app_revision_secrets WHERE app_id='app-1' AND version=1`); err != nil {
		t.Fatal(err)
	}
	run, err := store.GetJob(ctx, "migration-1")
	if err != nil || run.Spec.Image != revision.Image || run.Spec.EnvVars["REVISION"] != "1" ||
		len(run.Spec.Volumes) != 1 || run.AppVersion == nil || *run.AppVersion != 1 {
		t.Fatalf("migration did not preserve its revision: %+v, %v", run, err)
	}
	snapshot, err := store.JobSecrets(ctx, run.ID)
	if err != nil {
		t.Fatal(err)
	}
	files, err := secrets.Open(run.SecretOwner, snapshot)
	if err != nil || len(files) != 1 || string(files[0].Content) != "old-secret" {
		t.Fatalf("migration did not preserve revision secrets: %v", err)
	}
	if err := store.EnqueueMigration(ctx, "migration-2", "app-1", 1, []string{"migrate"}, time.Now()); err == nil {
		t.Fatal("duplicate migration for revision accepted")
	}
}

func TestEnqueueJobRollsBackWhenSecretsFail(t *testing.T) {
	ctx := t.Context()
	db, err := repository.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	store := repository.NewJobStore(db, func() {})
	secret := models.EncryptedSecret{
		SecretRef:  models.SecretRef{Filename: "duplicate", MountPath: "/run/secret"},
		Ciphertext: []byte("encrypted"),
	}
	if err := store.EnqueueJob(ctx, testRun("invalid", "job"), []models.EncryptedSecret{secret, secret}, time.Now()); err == nil {
		t.Fatal("duplicate secrets accepted")
	}
	if _, err := store.GetJob(ctx, "invalid"); !errors.Is(err, repository.ErrJobNotFound) {
		t.Fatalf("job was not rolled back with its secrets: %v", err)
	}
}

func TestJobFinishIsIdempotentButRejectsConflictingResult(t *testing.T) {
	ctx := t.Context()
	db, err := repository.Open(ctx, filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `INSERT INTO nodes(node_id,hostname,wg_ip,arch,last_heartbeat)
		VALUES('node-1','node','10.0.0.1','amd64',0)`); err != nil {
		t.Fatal(err)
	}
	store := repository.NewJobStore(db, func() {})
	now := time.Now()
	if err := store.EnqueueJob(ctx, testRun("run", "job"), nil, now); err != nil {
		t.Fatal(err)
	}
	if err := store.AssignJob(ctx, "run", "node-1", now); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := store.FinishJob(ctx, "run", "node-1", 2, now); err != nil {
			t.Fatalf("duplicate completion rejected: %v", err)
		}
	}
	if err := store.FinishJob(ctx, "run", "node-1", 0, now); !errors.Is(err, repository.ErrJobTransition) {
		t.Fatalf("conflicting completion accepted: %v", err)
	}
}
