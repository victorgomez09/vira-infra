package sshprobe

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var (
	ErrNotConfigured = errors.New("SSH identity and known_hosts are not configured")
	ErrInvalidTarget = errors.New("invalid SSH host, port or username")
	usernamePattern  = regexp.MustCompile(`^[a-z_][a-z0-9_-]{0,31}$`)
	hostnamePattern  = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

type Config struct {
	IdentityFile   string
	KnownHostsFile string
}

type Target struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
}

type Result struct {
	Kernel       string `json:"kernel"`
	Architecture string `json:"architecture"`
	Distribution string `json:"distribution"`
}

const probeCommand = `printf 'kernel='; uname -s; printf 'arch='; uname -m; printf 'os='; sed -n 's/^ID=//p' /etc/os-release`

func Probe(ctx context.Context, cfg Config, target Target) (Result, error) {
	if cfg.IdentityFile == "" || cfg.KnownHostsFile == "" {
		return Result{}, ErrNotConfigured
	}
	if !validHost(target.Host) || target.Port < 1 || target.Port > 65535 || !usernamePattern.MatchString(target.Username) {
		return Result{}, ErrInvalidTarget
	}
	file, err := os.Open(cfg.IdentityFile)
	if err != nil {
		return Result{}, fmt.Errorf("open SSH identity: %w", err)
	}
	key, err := io.ReadAll(io.LimitReader(file, 1<<20+1))
	closeErr := file.Close()
	if err != nil || closeErr != nil {
		return Result{}, fmt.Errorf("read SSH identity: %w", errors.Join(err, closeErr))
	}
	defer clear(key)
	if len(key) > 1<<20 {
		return Result{}, errors.New("SSH identity exceeds size limit")
	}
	signer, err := ssh.ParsePrivateKey(key)
	if err != nil {
		return Result{}, fmt.Errorf("parse SSH identity (encrypted keys are not supported): %w", err)
	}
	hostKey, err := knownhosts.New(cfg.KnownHostsFile)
	if err != nil {
		return Result{}, fmt.Errorf("load SSH known_hosts: %w", err)
	}
	address := net.JoinHostPort(target.Host, strconv.Itoa(target.Port))
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return Result{}, fmt.Errorf("connect SSH: %w", err)
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return Result{}, fmt.Errorf("set SSH deadline: %w", err)
	}
	clientConn, channels, requests, err := ssh.NewClientConn(conn, address, &ssh.ClientConfig{
		User: target.Username, Auth: []ssh.AuthMethod{ssh.PublicKeys(signer)}, HostKeyCallback: hostKey,
	})
	if err != nil {
		return Result{}, fmt.Errorf("authenticate SSH: %w", err)
	}
	client := ssh.NewClient(clientConn, channels, requests)
	defer client.Close()
	session, err := client.NewSession()
	if err != nil {
		return Result{}, fmt.Errorf("open SSH session: %w", err)
	}
	defer session.Close()
	var output limitedBuffer
	session.Stdout = &output
	session.Stderr = io.Discard
	if err := session.Run(probeCommand); err != nil {
		return Result{}, fmt.Errorf("inspect remote system: %w", err)
	}
	if output.exceeded {
		return Result{}, errors.New("SSH probe output exceeds size limit")
	}
	values := make(map[string]string)
	for line := range strings.SplitSeq(output.String(), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			values[key] = strings.Trim(strings.TrimSpace(value), `"'`)
		}
	}
	result := Result{Kernel: values["kernel"], Architecture: values["arch"], Distribution: values["os"]}
	if result.Kernel == "" || result.Architecture == "" || result.Distribution == "" {
		return Result{}, errors.New("SSH probe returned incomplete system information")
	}
	return result, nil
}

func validHost(host string) bool {
	if ip, err := netip.ParseAddr(host); err == nil {
		return ip.IsValid() && ip.Zone() == ""
	}
	return hostnamePattern.MatchString(host) && !strings.Contains(host, "..")
}

type limitedBuffer struct {
	bytes.Buffer
	exceeded bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if len(p) > 8192-b.Len() {
		b.exceeded = true
		return 0, errors.New("SSH probe output exceeds size limit")
	}
	return b.Buffer.Write(p)
}
