package health

import (
	"testing"
)

func TestProber(t *testing.T) {
	prober := NewProber()

	target := Target{
		PlacementId: "test",
		HostPort:    8080,
		HealthPath:  "/health",
	}
	prober.Register(target)

	status := prober.GetStatus(target)
	if status != StatusStarting {
		t.Errorf("expected status %s, got %s", StatusStarting, status)
	}
}
