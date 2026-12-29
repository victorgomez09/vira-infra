package envfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadAndEnvironmentPrecedence(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.env")
	if err := os.WriteFile(path, []byte("VIRA_TEST_ADDR=file-value\nVIRA_TEST_TOKEN=file-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	values, exists, err := Read(path)
	if err != nil || !exists {
		t.Fatalf("read config: %v", err)
	}
	t.Setenv("VIRA_TEST_ADDR", "")
	if got := Value(values, "VIRA_TEST_ADDR"); got != "" {
		t.Fatalf("empty process variable did not override file: %q", got)
	}
	t.Setenv("VIRA_TEST_TOKEN", "process-token")
	if got := Value(values, "VIRA_TEST_TOKEN"); got != "process-token" {
		t.Fatalf("process variable did not override file: %q", got)
	}
}

func TestMissingAndMalformedFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.env")
	if _, exists, err := Read(path); err != nil || exists {
		t.Fatalf("missing optional config: exists=%v err=%v", exists, err)
	}
	if err := os.WriteFile(path, []byte("TOKEN='private-fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(path); err == nil || !strings.Contains(err.Error(), "invalid dotenv syntax") ||
		strings.Contains(err.Error(), "private-fixture") {
		t.Fatalf("unexpected malformed file error: %v", err)
	}
}
