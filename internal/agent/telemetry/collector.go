package telemetry

import (
	"context"
	"time"

	"github.com/prometheus/procfs/sysfs"
	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/host"
	"github.com/shirou/gopsutil/v4/mem"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

func CollectMetrics(ctx context.Context) (*pb.NodeMetrics, error) {
	cpuCores, err := cpu.CountsWithContext(ctx, true)
	if err != nil {
		return nil, err
	}
	cpuPercent, err := cpu.PercentWithContext(ctx, 200*time.Millisecond, true)
	if err != nil {
		return nil, err
	}
	memoryStat, err := mem.VirtualMemoryWithContext(ctx)
	if err != nil {
		return nil, err
	}
	diskStat, err := disk.UsageWithContext(ctx, "/")
	if err != nil {
		return nil, err
	}
	uptime, err := host.UptimeWithContext(ctx)
	if err != nil {
		return nil, err
	}
	temperature, err := readTemperature(ctx)
	if err != nil {
		return nil, err
	}

	return &pb.NodeMetrics{
		CpuCores:       uint32(cpuCores),
		CpuUsedPercent: cpuPercent,
		RamTotalMb:     memoryStat.Total / 1024 / 1024,
		RamFreeMb:      memoryStat.Free / 1024 / 1024,
		DiskTotalGb:    diskStat.Total / 1024 / 1024 / 1024,
		DiskFreeGb:     diskStat.Free / 1024 / 1024 / 1024,
		UptimeSeconds:  uptime,
		TempCelsius:    temperature,
	}, nil
}

// readTemperature returns the hottest thermal zone in Celsius, or 0 when the host exposes no sensors (VMs, containers).
func readTemperature(ctx context.Context) (float32, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}

	fs, err := sysfs.NewDefaultFS()
	if err != nil {
		return 0, err
	}
	zones, err := fs.ClassThermalZoneStats()
	if err != nil {
		return 0, err
	}

	var maxMilli int64
	for _, zone := range zones {
		if zone.ReadErrors != nil {
			continue
		}
		if zone.Temp > maxMilli {
			maxMilli = zone.Temp
		}
	}

	return float32(maxMilli) / 1000, nil
}
