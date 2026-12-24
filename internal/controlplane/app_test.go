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
