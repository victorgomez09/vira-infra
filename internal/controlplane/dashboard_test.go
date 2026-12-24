package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardSessionsAndPermissions(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.CreateDashboardUser(t.Context(), "reader", "viewer", []byte("reader-password")); err == nil {
		t.Fatal("viewer created before first administrator")
	}
	for _, user := range []struct{ name, role, password string }{
		{"admin", "admin", "admin-password"},
		{"reader", "viewer", "reader-password"},
	} {
		if err := store.CreateDashboardUser(t.Context(), user.name, user.role, []byte(user.password)); err != nil {
			t.Fatal(err)
		}
	}
	router := NewServer(store, "api-token", "join-token", schedulerSecrets(t)).DashboardRouter(store)
	request := func(method, path, body string, cookie *http.Cookie, origin string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:8081"+path, strings.NewReader(body))
		req.RemoteAddr = "127.0.0.1:12345"
		if cookie != nil {
			req.AddCookie(cookie)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		return rec
	}
	login := func(username, password string) *http.Cookie {
		t.Helper()
		body, err := json.Marshal(map[string]string{"username": username, "password": password})
		if err != nil {
			t.Fatal(err)
		}
		rec := request(http.MethodPost, "/api/login", string(body), nil, "http://127.0.0.1:8081")
		if rec.Code != http.StatusOK || len(rec.Result().Cookies()) != 1 {
			t.Fatalf("login %s: %d %s", username, rec.Code, rec.Body.String())
		}
		cookie := rec.Result().Cookies()[0]
		if !cookie.HttpOnly || cookie.SameSite != http.SameSiteStrictMode {
			t.Fatalf("unsafe session cookie: %+v", cookie)
		}
		return cookie
	}
	if rec := request(http.MethodGet, "/api/nodes", "", nil, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request: %d", rec.Code)
	}
	if rec := request(http.MethodPost, "/api/login", `{"username":"admin","password":"wrong"}`, nil, "http://127.0.0.1:8081"); rec.Code != http.StatusUnauthorized {
		t.Fatalf("invalid password: %d", rec.Code)
	}
	admin := login("admin", "admin-password")
	viewer := login("reader", "reader-password")
	if rec := request(http.MethodGet, "/api/nodes", "", viewer, ""); rec.Code != http.StatusOK {
		t.Fatalf("viewer read: %d %s", rec.Code, rec.Body.String())
	}
	probe := `{"host":"127.0.0.1","port":22,"username":"worker"}`
	if rec := request(http.MethodPost, "/api/nodes/ssh-probe", probe, viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer SSH probe: %d", rec.Code)
	}
	if rec := request(http.MethodPost, "/api/nodes/ssh-probe", probe, admin, "http://127.0.0.1:8081"); rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("unconfigured SSH probe: %d %s", rec.Code, rec.Body.String())
	}
	app := `{"slug":"demo","image":"nginx:1","internal_port":80,"cpu_millicores":100,"memory_bytes":1000000,"replicas":[]}`
	if rec := request(http.MethodPost, "/api/apps", app, viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer write: %d %s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPost, "/api/apps", app, admin, "http://evil.example"); rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin write: %d", rec.Code)
	}
	if rec := request(http.MethodPost, "/api/apps", app, admin, ""); rec.Code != http.StatusForbidden {
		t.Fatalf("originless write: %d", rec.Code)
	}
	rec := request(http.MethodPost, "/api/apps", app, admin, "http://127.0.0.1:8081")
	if rec.Code != http.StatusCreated {
		t.Fatalf("admin create: %d %s", rec.Code, rec.Body.String())
	}
	var result struct {
		ID string `json:"app_id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil || result.ID == "" {
		t.Fatalf("invalid created app: %s %v", rec.Body.String(), err)
	}
	if rec := request(http.MethodPut, "/api/apps/"+result.ID, app, viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer update: %d", rec.Code)
	}
	if rec := request(http.MethodDelete, "/api/apps/"+result.ID, "", viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer delete: %d", rec.Code)
	}
	if rec := request(http.MethodPut, "/api/apps/"+result.ID, app, admin, "http://127.0.0.1:8081"); rec.Code != http.StatusOK {
		t.Fatalf("admin update: %d %s", rec.Code, rec.Body.String())
	}
	secretUpdate := `{"slug":"demo","image":"nginx:1","internal_port":80,"cpu_millicores":100,"memory_bytes":1000000,"replicas":[],"secret_changes":{"upsert":[{"filename":"config","mount_path":"/run/config","content_base64":"c2VjcmV0"}],"delete":[]}}`
	rec = request(http.MethodPut, "/api/apps/"+result.ID, secretUpdate, admin, "http://127.0.0.1:8081")
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), "c2VjcmV0") || !strings.Contains(rec.Body.String(), `"filename":"config"`) {
		t.Fatalf("admin secret update: %d %s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPut, "/api/apps/"+result.ID, secretUpdate, viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusForbidden {
		t.Fatalf("viewer secret update: %d", rec.Code)
	}
	if rec := request(http.MethodDelete, "/api/apps/"+result.ID, "", admin, "http://127.0.0.1:8081"); rec.Code != http.StatusNoContent {
		t.Fatalf("admin delete: %d %s", rec.Code, rec.Body.String())
	}
	if rec := request(http.MethodPost, "/api/logout", "", viewer, "http://127.0.0.1:8081"); rec.Code != http.StatusNoContent {
		t.Fatalf("logout: %d", rec.Code)
	}
	if rec := request(http.MethodGet, "/api/session", "", viewer, ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("logged-out session accepted: %d", rec.Code)
	}
	if rec := request(http.MethodGet, "/", "", nil, ""); rec.Code != http.StatusOK || !bytes.Contains(rec.Body.Bytes(), []byte("<html")) {
		t.Fatalf("embedded dashboard: %d %s", rec.Code, rec.Body.String())
	}
}

func TestDashboardRejectsNonLocalHostsAndClients(t *testing.T) {
	store, err := Open(t.Context(), filepath.Join(t.TempDir(), "cluster.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	router := NewServer(store, "api", "join", SecretService{}).DashboardRouter(store)
	for _, tc := range []struct{ host, remote string }{
		{"attacker.example:8081", "127.0.0.1:1234"},
		{"127.0.0.1:8081", "192.0.2.1:1234"},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+"/", nil)
		req.RemoteAddr = tc.remote
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("accepted host %q, client %q: %d", tc.host, tc.remote, rec.Code)
		}
	}
}
