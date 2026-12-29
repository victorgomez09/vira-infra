package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"github.com/victorgomez09/vira-infra/internal/envfile"
)

func TestLocalSetupCreatesMatchingPrivateConfiguration(t *testing.T) {
	script, err := filepath.Abs("../../scripts/setup-local.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	run := func() error {
		cmd := exec.CommandContext(t.Context(), "bash", script)
		cmd.Dir = dir
		return cmd.Run()
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	read := func(name string) map[string]string {
		t.Helper()
		values, exists, err := envfile.Read(filepath.Join(dir, name))
		if err != nil || !exists {
			t.Fatalf("load %s: %v", name, err)
		}
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || info.Mode().Perm()&0077 != 0 {
			t.Fatalf("%s is not private: %v", name, err)
		}
		return values
	}
	control, agent := read("control-plane.env"), read("agent.env")
	identity, err := os.ReadFile(filepath.Join(dir, agent["DATA_DIR"], "node_id"))
	if err != nil {
		t.Fatal(err)
	}
	var nodeTokens map[string]string
	if err := json.Unmarshal([]byte(control["NODE_TOKENS"]), &nodeTokens); err != nil {
		t.Fatal(err)
	}
	if nodeTokens[string(identity)] == "" || nodeTokens[string(identity)] != agent["JOIN_TOKEN"] {
		t.Fatal("agent identity and token do not match control-plane configuration")
	}
	if _, err := services.NewSecretService(control["APP_SECRETS_KEY"], control["NODE_TOKENS"],
		control["API_TOKEN"], control["JOIN_TOKEN"]); err != nil {
		t.Fatalf("generated credentials are invalid: %v", err)
	}
	if control["GRPC_TLS_AUTO_DIR"]+"/ca.crt" != agent["CONTROL_PLANE_CA"] ||
		agent["CONTROL_PLANE_ADDR"] != control["GRPC_ADDR"] ||
		strings.Contains(control["NODE_TOKENS"], "__") {
		t.Fatal("generated service settings do not match")
	}
	if err := run(); err == nil {
		t.Fatal("setup overwrote an existing lab")
	}
	after, err := os.ReadFile(filepath.Join(dir, agent["DATA_DIR"], "node_id"))
	if err != nil || string(after) != string(identity) {
		t.Fatal("existing node identity changed on repeated setup")
	}
}

func TestRuntimeEnvironmentUsesOnlyAgentRuntimeSettings(t *testing.T) {
	t.Setenv("PRIVATE_REGISTRY", "process-registry")
	t.Setenv("SHARED_STORAGE_ROOT", "")
	if err := os.Unsetenv("SHARED_STORAGE_ROOT"); err != nil {
		t.Fatal(err)
	}
	t.Setenv("JOIN_TOKEN", "")
	values := map[string]string{
		"PRIVATE_REGISTRY": "file-registry", "SHARED_STORAGE_ROOT": "/local/storage", "JOIN_TOKEN": "node-token",
	}
	if err := configureRuntimeEnv(values); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("PRIVATE_REGISTRY") != "process-registry" || os.Getenv("SHARED_STORAGE_ROOT") != "/local/storage" {
		t.Fatal("runtime settings did not respect process environment precedence")
	}
	if os.Getenv("JOIN_TOKEN") != "" {
		t.Fatal("agent token was exported to runtime subprocesses")
	}
}
