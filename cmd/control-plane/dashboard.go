package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/victorgomez09/vira-infra/internal/controlplane"
	"github.com/victorgomez09/vira-infra/internal/controlplane/config"
	"golang.org/x/term"
)

func dashboardCommand(ctx context.Context, args []string) (err error) {
	if len(args) != 3 || args[0] != "create-user" || (args[2] != "admin" && args[2] != "viewer") {
		return errors.New("usage: control-plane create-user <username> <admin|viewer>")
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return errors.New("user creation requires an interactive terminal")
	}
	fmt.Fprint(os.Stderr, "Password: ")
	password, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("read password: %w", err)
	}
	defer clear(password)
	fmt.Fprint(os.Stderr, "Confirm password: ")
	confirmation, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	if err != nil {
		return fmt.Errorf("read password confirmation: %w", err)
	}
	defer clear(confirmation)
	if !bytes.Equal(password, confirmation) {
		return errors.New("passwords do not match")
	}
	cfg, err := config.Load(".env")
	if err != nil {
		return err
	}
	store, err := controlplane.Open(ctx, cfg.SQLitePath)
	if err != nil {
		return fmt.Errorf("open SQLite: %w", err)
	}
	defer func() { err = errors.Join(err, store.Close()) }()
	if err := store.CreateDashboardUser(ctx, args[1], args[2], password); err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "Created dashboard user %q with role %s.\n", args[1], args[2])
	return nil
}
