package tlsidentity

import (
	"bytes"
	"crypto/x509"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestLoadOrCreatePersistsIdentity(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cluster")
	first, err := LoadOrCreate(dir, "control.example")
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(filepath.Join(dir, CAFile))
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(ca) {
		t.Fatal("public CA is not a PEM certificate")
	}
	if _, err := first.Leaf.Verify(x509.VerifyOptions{Roots: pool, DNSName: "control.example"}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, bundleName))
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("private identity permissions: %v, %v", info, err)
	}
	second, err := LoadOrCreate(dir, "control.example")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first.Certificate[0], second.Certificate[0]) {
		t.Fatal("server identity changed after restart")
	}
	if _, err := LoadOrCreate(dir, "other.example"); err == nil {
		t.Fatal("expected a name mismatch to fail")
	}
	after, err := os.ReadFile(filepath.Join(dir, CAFile))
	if err != nil || !bytes.Equal(ca, after) {
		t.Fatalf("CA changed after a name mismatch: %v", err)
	}
}

func TestLoadOrCreateRejectsUnsafeState(t *testing.T) {
	t.Run("orphaned public CA", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, CAFile), []byte("old CA"), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreate(dir, "127.0.0.1"); err == nil {
			t.Fatal("expected orphaned CA to prevent new trust")
		}
	})
	t.Run("corrupt identity", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, bundleName)
		if err := os.WriteFile(path, []byte("broken"), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreate(dir, "127.0.0.1"); err == nil {
			t.Fatal("expected corrupt identity error")
		}
		data, err := os.ReadFile(path)
		if err != nil || string(data) != "broken" {
			t.Fatalf("corrupt identity was replaced: %v", err)
		}
	})
	t.Run("unsafe identity permissions", func(t *testing.T) {
		dir := t.TempDir()
		if _, err := LoadOrCreate(dir, "127.0.0.1"); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(dir, bundleName), 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadOrCreate(dir, "127.0.0.1"); err == nil {
			t.Fatal("expected unsafe permission error")
		}
	})
	for _, name := range []string{"", "0.0.0.0", "example.com:443", "*.example.com"} {
		t.Run("invalid name "+name, func(t *testing.T) {
			if _, err := LoadOrCreate(t.TempDir(), name); err == nil {
				t.Fatal("expected invalid server name error")
			}
		})
	}
}

func TestConcurrentCreationUsesOneCA(t *testing.T) {
	dir := t.TempDir()
	const count = 8
	results := make([][]byte, count)
	errs := make([]error, count)
	var wg sync.WaitGroup
	for i := range count {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cert, err := LoadOrCreate(dir, "127.0.0.1")
			if err == nil {
				results[i] = cert.Certificate[0]
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i := range count {
		if errs[i] != nil {
			t.Fatal(errs[i])
		}
		if !bytes.Equal(results[0], results[i]) {
			t.Fatal("concurrent processes created different identities")
		}
	}
}

func TestPublicCAMismatchIsRejected(t *testing.T) {
	dir := t.TempDir()
	if _, err := LoadOrCreate(dir, "control.example"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, CAFile), []byte("different"), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadOrCreate(dir, "control.example"); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("expected mismatch error, got %v", err)
	}
}
