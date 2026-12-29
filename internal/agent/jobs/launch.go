//go:build linux

package jobs

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"golang.org/x/sys/unix"
)

var (
	ErrAlreadyAttempted = errors.New("job launch was already attempted")
	ErrLaunchUncertain  = errors.New("job launch outcome is uncertain")
	runIDPattern        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)
)

// LaunchOnce records an attempt durably before invoking launch. A failed
// launch is not retried automatically because it may already have started.
func LaunchOnce(ctx context.Context, dataDir, runID string, launch func(context.Context) error) (result error) {
	if !runIDPattern.MatchString(runID) || dataDir == "" || launch == nil {
		return errors.New("invalid job launch arguments")
	}
	dir := filepath.Join(dataDir, "job-launches")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("create job launch directory: %w", err)
	}
	dataDirectory, err := os.Open(dataDir)
	if err != nil {
		return fmt.Errorf("open job data directory: %w", err)
	}
	syncErr := dataDirectory.Sync()
	closeErr := dataDirectory.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return fmt.Errorf("sync job data directory: %w", err)
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("inspect job launch directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm()&0077 != 0 {
		return errors.New("job launch directory must be private")
	}
	lock, err := os.OpenFile(filepath.Join(dir, runID+".lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open job launch lock: %w", err)
	}
	defer func() {
		if err := lock.Close(); err != nil {
			result = errors.Join(result, fmt.Errorf("close job launch lock: %w", err))
		}
	}()
	for {
		err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB)
		if err == nil {
			break
		}
		if !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			return fmt.Errorf("lock job launch: %w", err)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(50 * time.Millisecond):
		}
	}
	defer func() {
		if err := unix.Flock(int(lock.Fd()), unix.LOCK_UN); err != nil {
			result = errors.Join(result, fmt.Errorf("unlock job launch: %w", err))
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	marker, err := os.OpenFile(filepath.Join(dir, runID+".started"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if errors.Is(err, os.ErrExist) {
		return ErrAlreadyAttempted
	}
	if err != nil {
		return fmt.Errorf("create job launch marker: %w", err)
	}
	if err := marker.Sync(); err != nil {
		return fmt.Errorf("%w: sync marker: %w", ErrLaunchUncertain, errors.Join(err, marker.Close()))
	}
	if err := marker.Close(); err != nil {
		return fmt.Errorf("%w: close marker: %v", ErrLaunchUncertain, err)
	}
	parent, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("%w: open marker directory: %v", ErrLaunchUncertain, err)
	}
	syncErr = parent.Sync()
	closeErr = parent.Close()
	if err := errors.Join(syncErr, closeErr); err != nil {
		return fmt.Errorf("%w: sync marker directory: %v", ErrLaunchUncertain, err)
	}
	if err := launch(ctx); err != nil {
		return fmt.Errorf("%w: %w", ErrLaunchUncertain, err)
	}
	return nil
}
