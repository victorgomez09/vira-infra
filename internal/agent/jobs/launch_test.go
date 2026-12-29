//go:build linux

package jobs

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"testing"
)

func TestLaunchOnceSurvivesRestartAndFailure(t *testing.T) {
	dir := t.TempDir()
	var calls int
	failed := func(context.Context) error {
		calls++
		return errors.New("connection lost")
	}
	if err := LaunchOnce(t.Context(), dir, "run-1", failed); !errors.Is(err, ErrLaunchUncertain) {
		t.Fatalf("launch failure must be uncertain: %v", err)
	}
	if err := LaunchOnce(t.Context(), dir, "run-1", failed); !errors.Is(err, ErrAlreadyAttempted) || calls != 1 {
		t.Fatalf("launch was repeated: calls=%d, error=%v", calls, err)
	}
}

func TestLaunchMarkerSurvivesProcessExit(t *testing.T) {
	const envName = "VIRA_TEST_JOB_LAUNCH_DIR"
	if dir := os.Getenv(envName); dir != "" {
		err := LaunchOnce(context.Background(), dir, "crashed-run", func(context.Context) error {
			os.Exit(17)
			return nil
		})
		t.Fatalf("launch unexpectedly returned: %v", err)
	}

	dir := t.TempDir()
	cmd := exec.Command(os.Args[0], "-test.run=^TestLaunchMarkerSurvivesProcessExit$")
	cmd.Env = append(os.Environ(), envName+"="+dir)
	err := cmd.Run()
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 17 {
		t.Fatalf("child did not exit during launch: %v", err)
	}
	if err := LaunchOnce(t.Context(), dir, "crashed-run", func(context.Context) error {
		t.Error("launch was repeated after process exit")
		return nil
	}); !errors.Is(err, ErrAlreadyAttempted) {
		t.Fatalf("expected a recorded launch: %v", err)
	}
}

func TestConcurrentLaunchOnlyStartsOnce(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int32
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- LaunchOnce(t.Context(), dir, "same-run", func(context.Context) error {
				calls.Add(1)
				return nil
			})
		}()
	}
	wg.Wait()
	close(errs)
	succeeded, attempted := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			succeeded++
		case errors.Is(err, ErrAlreadyAttempted):
			attempted++
		default:
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if calls.Load() != 1 || succeeded != 1 || attempted != 1 {
		t.Fatalf("unexpected launches: calls=%d, succeeded=%d, attempted=%d", calls.Load(), succeeded, attempted)
	}
}

func TestLaunchRejectsInvalidRunID(t *testing.T) {
	if err := LaunchOnce(t.Context(), t.TempDir(), "../outside", func(context.Context) error { return nil }); err == nil {
		t.Fatal("accepted a run ID containing a path")
	}
}
