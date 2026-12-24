//go:build linux

package gluster

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"net/netip"
	"path"
	"regexp"
	"strings"
	"time"
)

var volumeName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,62}$`)

type glusterVolumeInfo struct {
	OpRet   int    `xml:"opRet"`
	OpError string `xml:"opErrstr"`
	Volumes []struct {
		Name       string `xml:"name"`
		Type       string `xml:"typeStr"`
		Bricks     int    `xml:"brickCount"`
		Replicas   int    `xml:"replicaCount"`
		Arbiters   int    `xml:"arbiterCount"`
		BrickNodes []struct {
			Name string `xml:"name"`
			UUID string `xml:"hostUuid"`
		} `xml:"bricks>brick"`
	} `xml:"volInfo>volumes>volume"`
}

type glusterOption struct {
	OpRet   int    `xml:"opRet"`
	OpError string `xml:"opErrstr"`
	Options []struct {
		Name  string `xml:"Option"`
		Value string `xml:"Value"`
	} `xml:"volGetopts>Opt"`
}

// ConfigureQuorum only accepts one replica set with three distinct mesh nodes.
func ConfigureQuorum(ctx context.Context, volume, nodePool string) error {
	pool, err := netip.ParsePrefix(nodePool)
	if !volumeName.MatchString(volume) || err != nil || !pool.Addr().Is4() ||
		!pool.Addr().IsPrivate() || pool.Bits() != 16 || pool != pool.Masked() {
		return errors.New("invalid Gluster volume name or node pool")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	return configureQuorum(ctx, volume, pool, run)
}

func configureQuorum(ctx context.Context, volume string, pool netip.Prefix, runner commandRunner) error {
	output, err := runner(ctx, "gluster", "volume", "info", volume, "--xml")
	if err != nil {
		return err
	}
	if err := validateReplicaSet(volume, pool, output); err != nil {
		return err
	}
	for _, option := range []struct{ name, value string }{
		{"cluster.quorum-type", "auto"},
		{"nfs.disable", "on"},
		{"transport.address-family", "inet"},
	} {
		if _, err := runner(ctx, "gluster", "volume", "set", volume, option.name, option.value); err != nil {
			return fmt.Errorf("set %s: %w", option.name, err)
		}
		output, err := runner(ctx, "gluster", "volume", "get", volume, option.name, "--xml")
		if err != nil {
			return fmt.Errorf("read %s: %w", option.name, err)
		}
		var result glusterOption
		if err := xml.Unmarshal(output, &result); err != nil {
			return fmt.Errorf("decode %s: %w", option.name, err)
		}
		if result.OpRet != 0 || len(result.Options) != 1 || result.Options[0].Name != option.name || result.Options[0].Value != option.value {
			return fmt.Errorf("Gluster option %s was not applied", option.name)
		}
	}
	return nil
}

func validateReplicaSet(volume string, pool netip.Prefix, data []byte) error {
	var result glusterVolumeInfo
	if err := xml.Unmarshal(data, &result); err != nil {
		return fmt.Errorf("decode Gluster volume info: %w", err)
	}
	if result.OpRet != 0 {
		return fmt.Errorf("Gluster volume info failed: %s", result.OpError)
	}
	if len(result.Volumes) != 1 {
		return errors.New("expected exactly one Gluster volume")
	}
	v := result.Volumes[0]
	if v.Name != volume || v.Type != "Replicate" || v.Bricks != 3 || v.Replicas != 3 || v.Arbiters != 0 || len(v.BrickNodes) != 3 {
		return errors.New("Gluster volume must have exactly three full replicas")
	}
	addresses, identities := make(map[netip.Addr]bool), make(map[string]bool)
	for _, brick := range v.BrickNodes {
		host, directory, ok := strings.Cut(brick.Name, ":")
		ip, err := netip.ParseAddr(host)
		if !ok || err != nil || !ip.Is4() || !pool.Contains(ip) || addresses[ip] ||
			!path.IsAbs(directory) || path.Clean(directory) != directory || directory == "/" ||
			strings.ContainsAny(directory, "\x00\r\n:") || brick.UUID == "" || identities[brick.UUID] {
			return errors.New("replica bricks must be on three distinct mesh nodes")
		}
		addresses[ip], identities[brick.UUID] = true, true
	}
	return nil
}
