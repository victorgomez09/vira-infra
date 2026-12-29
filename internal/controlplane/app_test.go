package controlplane

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestRoutedAppDeletionReturnsAcceptedWhileDraining(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	service := services.NewApps(store, schedulerSecrets(t))
	input := scheduledAppInput()
	input.Domain = "delete.example.com"
	app, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	handler := NewServer(store, "api-token", "join-token", schedulerSecrets(t)).Router()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/apps/"+app.ID, nil)
	req.Header.Set("Authorization", "Bearer api-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected asynchronous deletion, got %d", rec.Code)
	}
	apps, err := store.Apps(ctx, app.ID)
	if err != nil || len(apps) != 1 || !apps[0].Deleting {
		t.Fatalf("expected app in deleting state: %+v, %v", apps, err)
	}
}

func TestUpdateAppBuildAndMigrationConfiguration(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	server := NewServer(store, "api-token", "join-token", schedulerSecrets(t))
	server.RequireNodeTokens()
	if err := server.SetBuildRegistry("registry.example.com"); err != nil {
		t.Fatal(err)
	}
	input := scheduledAppInput()
	input.Secrets = &[]models.SecretInput{{
		SecretRef: models.SecretRef{Filename: "db", MountPath: "/run/db"}, Content: []byte("fixture"),
	}}
	app, err := server.apps.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	router := server.Router()
	call := func(method, path, body string, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer api-token")
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("%s %s: got %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
		}
		return rec
	}
	path := "/api/v1/apps/" + app.ID
	body := `{
		"slug":"web","internal_port":80,
		"cpu_millicores":750,"memory_bytes":67108864,"target_arch":"amd64",
		"env_vars":{"MODE":"test"},"volumes":[{"name":"data","container_path":"/data"}],
		"internal_name":"web-api","health_protocol":"tcp",
		"build":{"repository":"https://example.com/repo.git","branch":"feature/api","path":"backend"},
		"migration_command":["migrate","up"],
		"autoscaling":{"min_replicas":1,"max_replicas":4,"target_cpu_percent":70,"target_memory_percent":80}
	}`
	call(http.MethodPut, path, body, http.StatusOK)
	var updated models.App
	response := call(http.MethodGet, path, "", http.StatusOK)
	if err := json.Unmarshal(response.Body.Bytes(), &updated); err != nil {
		t.Fatal(err)
	}
	if updated.ConfigVersion != app.ConfigVersion+1 || updated.Build == nil ||
		updated.Build.Repository != "https://example.com/repo.git" || updated.Build.Branch != "feature/api" ||
		updated.Build.Path != "backend" || !strings.HasPrefix(updated.Build.Image, "registry.example.com/vira/") ||
		updated.TargetArch != "amd64" || updated.InternalName != "web-api" || updated.HealthProtocol != "tcp" ||
		updated.CPUMillicores != 750 || updated.EnvVars["MODE"] != "test" ||
		len(updated.Volumes) != 1 || updated.Volumes[0].ContainerPath != "/data" ||
		len(updated.MigrationCommand) != 2 || updated.MigrationCommand[1] != "up" ||
		updated.Autoscaling == nil || updated.Autoscaling.MaxReplicas != 4 || len(updated.Secrets) != 1 {
		t.Fatalf("configuration not preserved: %+v", updated)
	}
	var migrationData []byte
	err = store.db.QueryRowContext(ctx, `SELECT spec FROM job_runs WHERE kind='migration' AND app_id=? AND app_version=?`,
		app.ID, updated.ConfigVersion).Scan(&migrationData)
	if err != nil {
		t.Fatal(err)
	}
	var migration models.JobSpec
	if err := json.Unmarshal(migrationData, &migration); err != nil || len(migration.Command) != 2 ||
		migration.Image != updated.Image || migration.EnvVars["MODE"] != "test" || len(migration.Volumes) != 1 {
		t.Fatalf("migration does not use updated configuration: %+v, %v", migration, err)
	}
	for _, invalid := range []string{
		strings.Replace(body, `"path":"backend"`, `"path":"../outside"`, 1),
		strings.Replace(body, `"branch":"feature/api"`, `"branch":"feature/api","revision":"0123456789012345678901234567890123456789"`, 1),
		strings.Replace(body, `"path":"backend"`, `"path":"backend","image":"registry.example.com/project/api"`, 1),
		strings.Replace(body, `"path":"backend"`, `"path":"backend","unknown":true`, 1),
	} {
		call(http.MethodPut, path, invalid, http.StatusBadRequest)
	}
	current, err := server.apps.Get(ctx, app.ID)
	if err != nil || current.ConfigVersion != updated.ConfigVersion || current.Build == nil || current.Build.Path != "backend" {
		t.Fatalf("invalid update changed the app: %+v, %v", current, err)
	}
	deployment := call(http.MethodPost, "/api/v1/deployments", `{"app_id":"`+app.ID+`","build":true}`, http.StatusAccepted)
	var result struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(deployment.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	var manifestData []byte
	if err := store.db.QueryRowContext(ctx, `SELECT manifest FROM builds WHERE build_id=?`, result.ID).Scan(&manifestData); err != nil {
		t.Fatal(err)
	}
	var manifest deploymentManifest
	if err := json.Unmarshal(manifestData, &manifest); err != nil || manifest.Source != *updated.Build {
		t.Fatalf("deployment did not use updated build configuration: %+v, %v", manifest, err)
	}
	cleared := strings.Replace(body, `"build":{"repository":"https://example.com/repo.git","branch":"feature/api","path":"backend"}`, `"image":"nginx:1"`, 1)
	cleared = strings.Replace(cleared, `"migration_command":["migrate","up"]`, `"migration_command":[]`, 1)
	call(http.MethodPut, path, cleared, http.StatusOK)
	current, err = server.apps.Get(ctx, app.ID)
	if err != nil || current.Build != nil || len(current.MigrationCommand) != 0 || len(current.Secrets) != 1 {
		t.Fatalf("optional fields could not be cleared: %+v, %v", current, err)
	}
}

func TestIncrementalAppSecretsAreAtomicAndVersioned(t *testing.T) {
	ctx := t.Context()
	store := testSchedulerStore(t)
	secrets := schedulerSecrets(t)
	service := services.NewApps(store, secrets)
	input := scheduledAppInput()
	secret := func(name, path, value string) models.SecretInput {
		return models.SecretInput{SecretRef: models.SecretRef{Filename: name, MountPath: path}, Content: []byte(value)}
	}
	input.Secrets = &[]models.SecretInput{secret("keep", "/run/keep", "original"), secret("remove", "/run/remove", "remove")}
	app, err := service.Create(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	input.Secrets = nil
	input.SecretChanges = &models.SecretChangesInput{
		Upsert: []models.SecretInput{secret("add", "/run/add", "new")},
		Delete: []string{"remove"},
	}
	app, err = service.Update(ctx, app.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if app.ConfigVersion != 2 || len(app.Secrets) != 2 {
		t.Fatalf("unexpected updated app: %+v", app)
	}
	read := func(table string, version int, name string) (models.EncryptedSecret, error) {
		t.Helper()
		var result models.EncryptedSecret
		query := `SELECT filename, mount_path, ciphertext FROM app_secrets WHERE app_id=? AND filename=?`
		args := []any{app.ID, name}
		if table == "revision" {
			query = `SELECT filename, mount_path, ciphertext FROM app_revision_secrets WHERE app_id=? AND version=? AND filename=?`
			args = []any{app.ID, version, name}
		}
		err := store.db.QueryRowContext(ctx, query, args...).Scan(&result.Filename, &result.MountPath, &result.Ciphertext)
		return result, err
	}
	before, err := read("revision", 1, "keep")
	if err != nil {
		t.Fatal(err)
	}
	after, err := read("revision", 2, "keep")
	if err != nil || !bytes.Equal(before.Ciphertext, after.Ciphertext) {
		t.Fatalf("unchanged secret not preserved: %v", err)
	}
	if _, err := read("revision", 1, "remove"); err != nil {
		t.Fatalf("historical secret lost: %v", err)
	}
	content, err := secrets.Decrypt(app.ID, after)
	if err != nil || string(content) != "original" {
		t.Fatalf("unchanged secret cannot be decrypted: %v", err)
	}
	input.SecretChanges = &models.SecretChangesInput{Upsert: []models.SecretInput{secret("keep", "/run/keep", "replacement")}}
	app, err = service.Update(ctx, app.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	replacement, err := read("current", 0, "keep")
	if err != nil {
		t.Fatal(err)
	}
	content, err = secrets.Decrypt(app.ID, replacement)
	if err != nil || string(content) != "replacement" {
		t.Fatalf("replacement was not saved: %v", err)
	}
	for _, change := range []*models.SecretChangesInput{
		{Delete: []string{"missing"}},
		{Upsert: []models.SecretInput{secret("third", "/run/add", "duplicate path")}},
		{Upsert: []models.SecretInput{secret("large", "/run/large", strings.Repeat("x", 256<<10))}},
		{Upsert: []models.SecretInput{secret("keep", "/run/keep", "x")}, Delete: []string{"keep"}},
	} {
		input.SecretChanges = change
		if _, err := service.Update(ctx, app.ID, input); !errors.Is(err, models.ErrInvalidSecret) {
			t.Fatalf("expected invalid secret error, got %v", err)
		}
		current, err := service.Get(ctx, app.ID)
		if err != nil || current.ConfigVersion != 3 || len(current.Secrets) != 2 {
			t.Fatalf("failed update was not rolled back: %+v, %v", current, err)
		}
	}
}

func TestApplicationCRUDDeliversSecretsOnlyToAssignedNodes(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	token1, token2 := strings.Repeat("a", 32), strings.Repeat("b", 32)
	key := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{7}, 32))
	secretService, err := NewSecretService(key, `{"node-1":"`+token1+`","node-2":"`+token2+`"}`, "api-token", "join-token")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "apps.db")
	api, rpc, stop := startControlPlane(t, ctx, path, secretService)
	defer stop()
	worker1 := connectNode(t, ctx, rpc, "node-1", token1)
	worker2 := connectNode(t, ctx, rpc, "node-2", token2)
	shared := connectNode(t, ctx, rpc, "node-3", "join-token")
	for _, worker := range []pb.ClusterControl_StreamSyncClient{worker1, worker2, shared} {
		receiveDesired(t, worker)
	}
	for _, badToken := range []string{"join-token", token2} {
		impersonator := connectAgent(t, ctx, rpc, badToken)
		if _, err := impersonator.Recv(); status.Code(err) != codes.Unauthenticated {
			t.Fatalf("node impersonation was not blocked: %v", err)
		}
	}

	const plaintext = "fixture-secret-content"
	const appsPath = "/api/v1/apps"
	input := appInput{
		AppConfig: models.AppConfig{
			Slug: "web", Image: "nginx:1.28", InternalPort: 80, CPUMillicores: 250, MemoryBytes: 64 << 20,
			Volumes: []models.AppVolume{
				{Name: "data", ContainerPath: "/var/lib/web"},
				{Name: "assets", ContainerPath: "/srv/assets", ReadOnly: true},
			},
		},
		Replicas: &[]models.Placement{{ID: "web-replica-1", NodeID: "node-1"}, {ID: "web-replica-2", NodeID: "node-2"}},
		Secrets:  &[]models.SecretInput{{SecretRef: models.SecretRef{Filename: "site.conf", MountPath: "/run/site.conf"}, Content: []byte(plaintext)}},
	}
	call := func(method, path string, input *appInput, code int) string {
		t.Helper()
		var body []byte
		if input != nil {
			body, err = json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
		}
		response := request(t, api, method, path, "api-token", string(body), code)
		if strings.Contains(response, plaintext) || strings.Contains(response, "content_base64") ||
			strings.Contains(response, base64.StdEncoding.EncodeToString([]byte(plaintext))) {
			t.Fatal("secret material exposed in REST")
		}
		return response
	}
	for _, volumes := range [][]models.AppVolume{
		{{Name: "../data", ContainerPath: "/var/lib/web"}},
		{{Name: "data", ContainerPath: "/"}},
		{{Name: "data", ContainerPath: "/var/lib/web"}, {Name: "data", ContainerPath: "/var/lib/other"}},
	} {
		invalid := input
		invalid.Volumes = volumes
		call(http.MethodPost, appsPath, &invalid, http.StatusBadRequest)
	}
	var app models.App
	if err := json.Unmarshal([]byte(call(http.MethodPost, appsPath, &input, http.StatusCreated)), &app); err != nil {
		t.Fatal(err)
	}
	if app.ID == "" || app.ConfigVersion != 1 || len(app.Secrets) != 1 || len(app.Replicas) != 2 || len(app.Volumes) != 2 {
		t.Fatalf("unexpected app on creation: %+v", app)
	}
	appPath := appsPath + "/" + app.ID
	call(http.MethodGet, appsPath, nil, http.StatusOK)
	call(http.MethodGet, appPath, nil, http.StatusOK)
	call(http.MethodPost, appsPath, &input, http.StatusConflict)
	assertDesiredApp := func(worker pb.ClusterControl_StreamSyncClient, nodeID, placementID string, revision uint64, appVersion uint32) {
		t.Helper()
		sendHeartbeat(t, worker, &pb.Heartbeat{})
		update := receiveDesired(t, worker)
		if update.Revision != revision || len(update.Placements) != 1 {
			t.Fatalf("want one placement at revision %d, got revision %d with %d placements", revision, update.Revision, len(update.Placements))
		}
		p := update.Placements[0]
		if p.NodeId != nodeID || p.PlacementId != placementID || p.AppId != app.ID || p.Spec.ConfigVersion != appVersion ||
			p.Spec.CpuMillicores != 250 || p.Spec.MemoryBytes != 64<<20 ||
			len(p.Spec.SecretFiles) != 1 || string(p.Spec.SecretFiles[0].Content) != plaintext ||
			len(p.Spec.Volumes) != 2 || p.Spec.Volumes[0].VolumeName != "data" ||
			p.Spec.Volumes[0].ContainerPath != "/var/lib/web" || p.Spec.Volumes[0].ReadOnly ||
			p.Spec.Volumes[1].VolumeName != "assets" || p.Spec.Volumes[1].ContainerPath != "/srv/assets" ||
			!p.Spec.Volumes[1].ReadOnly {
			t.Fatal("assigned agent did not receive expected app resources and decrypted secret")
		}
	}
	assertDesiredApp(worker1, "node-1", "web-replica-1", 1, 1)
	assertDesiredApp(worker2, "node-2", "web-replica-2", 1, 1)
	if unassigned := receiveDesired(t, connectNode(t, ctx, rpc, "node-3", "join-token")); len(unassigned.Placements) != 0 {
		t.Fatal("unassigned agent received a placement")
	}
	call(http.MethodGet, "/api/v1/nodes/node-1/placements", nil, http.StatusOK)
	nested := input
	nested.Secrets = nil
	nested.Replicas = &[]models.Placement{{ID: "web-replica-1", NodeID: "node-3"}}
	call(http.MethodPut, appPath, &nested, http.StatusConflict)
	nested.Replicas = &[]models.Placement{{ID: "web-replica-1", NodeID: "missing"}}
	call(http.MethodPut, appPath, &nested, http.StatusBadRequest)

	nested.Replicas = &[]models.Placement{{ID: "web-replica-1", NodeID: "node-2"}}
	call(http.MethodPut, appPath, &nested, http.StatusOK)
	assertDesiredApp(worker2, "node-2", "web-replica-1", 2, 2)
	sendHeartbeat(t, worker1, &pb.Heartbeat{})
	if update := receiveDesired(t, worker1); update.Revision != 2 || len(update.Placements) != 0 {
		t.Fatal("previous node did not receive removal of the moved replica")
	}
	request(t, api, http.MethodPut, "/api/v1/nodes/node-2/placements", "api-token", `{"placements":[]}`, http.StatusOK)
	assertDesiredApp(worker2, "node-2", "web-replica-1", 3, 2)

	store, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	var ciphertext []byte
	if err := store.db.QueryRowContext(ctx, `SELECT ciphertext FROM app_secrets WHERE app_id=?`, app.ID).Scan(&ciphertext); err != nil {
		t.Fatal(err)
	}
	if len(ciphertext) <= len(plaintext) || bytes.Contains(ciphertext, []byte(plaintext)) {
		t.Fatal("app secret was not encrypted at rest")
	}
	if err := store.CheckSecrets(ctx, secretService); err != nil {
		t.Fatal(err)
	}
	if err := store.CheckSecrets(ctx, SecretService{}); err == nil {
		t.Fatal("startup should not accept a missing key with secrets already stored")
	}
	call(http.MethodDelete, appPath, nil, http.StatusNoContent)
	sendHeartbeat(t, worker2, &pb.Heartbeat{})
	if update := receiveDesired(t, worker2); update.Revision != 4 || len(update.Placements) != 0 {
		t.Fatal("assigned node did not receive removal of the deleted application")
	}
	call(http.MethodGet, appPath, nil, http.StatusNotFound)
	var secretsLeft int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM app_secrets WHERE app_id=?`, app.ID).Scan(&secretsLeft); err != nil || secretsLeft != 0 {
		t.Fatalf("application deletion did not remove its secret rows: %d, %v", secretsLeft, err)
	}
}
