//go:build linux

package main

import (
	"context"
	"flag"
	"log"

	"github.com/victorgomez09/vira-infra/internal/agent/gluster"
)

func main() {
	pool := flag.String("node-pool", "10.245.0.0/16", "managed WireGuard node pool")
	volume := flag.String("volume", "", "Gluster volume name")
	flag.Parse()
	if flag.NArg() != 0 {
		log.Fatal("unexpected positional arguments")
	}
	if err := gluster.ConfigureQuorum(context.Background(), *volume, *pool); err != nil {
		log.Fatal(err)
	}
}
