package sshprobe

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

func TestProbeVerifiesHostAndUsesFixedCommand(t *testing.T) {
	_, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	_, hostKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	clientSigner, err := ssh.NewSignerFromKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	hostSigner, err := ssh.NewSignerFromKey(hostKey)
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	config := &ssh.ServerConfig{PublicKeyCallback: func(conn ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
		if conn.User() != "worker" || !bytes.Equal(key.Marshal(), clientSigner.PublicKey().Marshal()) {
			return nil, errors.New("invalid key")
		}
		return nil, nil
	}}
	config.AddHostKey(hostSigner)
	commands := make(chan string, 2)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			server, channels, requests, err := ssh.NewServerConn(conn, config)
			if err != nil {
				conn.Close()
				continue
			}
			go ssh.DiscardRequests(requests)
			for channel := range channels {
				if channel.ChannelType() != "session" {
					_ = channel.Reject(ssh.UnknownChannelType, "session required")
					continue
				}
				stream, requests, err := channel.Accept()
				if err != nil {
					continue
				}
				for request := range requests {
					var command struct{ Value string }
					if request.Type != "exec" || ssh.Unmarshal(request.Payload, &command) != nil {
						_ = request.Reply(false, nil)
						continue
					}
					commands <- command.Value
					_ = request.Reply(true, nil)
					_, _ = stream.Write([]byte("kernel=Linux\narch=x86_64\nos=debian\n"))
					_, _ = stream.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{0}))
					_ = stream.Close()
					break
				}
			}
			server.Close()
		}
	}()
	t.Cleanup(func() { _ = listener.Close(); <-done })
	keyDER, err := x509.MarshalPKCS8PrivateKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "identity")
	hostsFile := filepath.Join(dir, "known_hosts")
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0600); err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().(*net.TCPAddr)
	line := knownhosts.Line([]string{knownhosts.Normalize(address.String())}, hostSigner.PublicKey()) + "\n"
	if err := os.WriteFile(hostsFile, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := Config{IdentityFile: keyFile, KnownHostsFile: hostsFile}
	target := Target{Host: "127.0.0.1", Port: address.Port, Username: "worker"}
	result, err := Probe(context.Background(), cfg, target)
	if err != nil || result != (Result{Kernel: "Linux", Architecture: "x86_64", Distribution: "debian"}) {
		t.Fatalf("unexpected probe result: %+v, %v", result, err)
	}
	if command := <-commands; command != probeCommand {
		t.Fatalf("unexpected remote command: %s", command)
	}
	if err := os.WriteFile(hostsFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), cfg, target); err == nil {
		t.Fatal("unknown host key was accepted")
	}
	select {
	case command := <-commands:
		t.Fatalf("command executed on untrusted host: %s", command)
	default:
	}
	target.Host = "example.com;touch"
	if _, err := Probe(context.Background(), cfg, target); !errors.Is(err, ErrInvalidTarget) {
		t.Fatalf("invalid target accepted: %v", err)
	}
}
