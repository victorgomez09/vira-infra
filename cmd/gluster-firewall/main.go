//go:build linux

package main

import (
	"context"
	"flag"
	"log"
	"os"
	"os/exec"
	"time"

	"github.com/victorgomez09/vira-infra/internal/agent/gluster"
)

func main() {
	pool := flag.String("node-pool", "10.245.0.0/16", "managed WireGuard node pool")
	config := flag.String("glusterd-vol", "/etc/glusterfs/glusterd.vol", "Gluster management configuration")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}
	file, err := os.Open(*config)
	if err != nil {
		log.Fatalf("open Gluster configuration: %v", err)
	}
	verifyErr := gluster.VerifyDaemonConfig(file)
	closeErr := file.Close()
	if verifyErr != nil {
		log.Fatalf("invalid Gluster configuration: %v", verifyErr)
	}
	if closeErr != nil {
		log.Fatalf("close Gluster configuration: %v", closeErr)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	version, err := exec.CommandContext(ctx, "glusterd", "--version").Output()
	if err != nil {
		log.Fatalf("read Gluster version: %v", err)
	}
	if err := gluster.VerifyDaemonVersion(string(version)); err != nil {
		log.Fatal(err)
	}
	if err := gluster.Protect(ctx, *pool); err != nil {
		log.Fatal(err)
	}
}
