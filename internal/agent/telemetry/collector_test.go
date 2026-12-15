package telemetry

import (
	"context"
	"testing"
)

func TestCollectMetrics(t *testing.T) {
	metrics, err := CollectMetrics(context.Background())
	if err != nil {
		t.Fatalf("CollectMetrics failed: %v", err)
	}
	if metrics.CpuCores == 0 {
		t.Errorf("Expected non-zero CPU cores")
	}
	if metrics.RamTotalMb == 0 {
		t.Errorf("Expected non-zero RAM total")
	}
	if metrics.DiskTotalGb == 0 {
		t.Errorf("Expected non-zero Disk total")
	}
	if metrics.UptimeSeconds == 0 {
		t.Errorf("Expected non-zero Uptime")
	}
}
