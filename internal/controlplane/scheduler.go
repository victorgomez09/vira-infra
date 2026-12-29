package controlplane

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"math"
	"sort"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	scheduleInterval  = 5 * time.Second
	failoverAfter     = repository.JobNodeLostAfter
	scaleUpCooldown   = 60 * time.Second
	scaleDownCooldown = 180 * time.Second
)

type schedulerNode struct {
	id             string
	arch           string
	lastSeen       time.Time
	fencing        bool
	routeSupport   bool
	tcpHealth      bool
	l4Services     bool
	jobs           bool
	imagePull      bool
	jobBusy        bool
	metrics        pb.NodeMetrics
	hasMetrics     bool
	reservedCPU    uint64
	reservedMemory uint64
}

type scheduledReplica struct {
	id        string
	node      string
	app       string
	version   uint32
	status    *pb.PlacementStatus
	cpu       uint64
	memory    uint64
	arch      string
	oldCPU    uint64
	oldMemory uint64
	rollout   bool
	draining  bool
}

type Scheduler struct {
	store         *Store
	secrets       SecretService
	allowUnfenced bool
}

func (s *Scheduler) AllowUnfencedNodes(allow bool) {
	s.allowUnfenced = allow
}

func NewScheduler(store *Store, secrets SecretService) *Scheduler {
	return &Scheduler{store: store, secrets: secrets}
}

func (s *Scheduler) Run(ctx context.Context) {
	ticker := time.NewTicker(scheduleInterval)
	defer ticker.Stop()
	for {
		if err := s.resetCronCursors(ctx, time.Now()); err == nil {
			break
		} else if ctx.Err() == nil {
			log.Printf("reset cron cursors: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
	for {
		if err := s.reconcile(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("scheduler reconciliation failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-s.store.reconcileCh:
		case <-ticker.C:
		}
	}
}

func (s *Scheduler) reconcile(ctx context.Context, now time.Time) error {
	tx, err := s.store.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var before int64
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
		return err
	}
	if err := repository.MarkLostJobsUncertain(ctx, tx, now.Add(-failoverAfter), now); err != nil {
		return err
	}
	if err := enqueueDueCronJobs(ctx, tx, now); err != nil {
		return err
	}
	apps, err := repository.ReadApps(ctx, tx, "")
	if err != nil {
		return err
	}
	nodes, err := readSchedulerNodes(ctx, tx)
	if err != nil {
		return err
	}
	replicas, err := readSchedulerReplicas(ctx, tx, nodes)
	if err != nil {
		return err
	}
	if err := reserveJobResources(ctx, tx, nodes); err != nil {
		return err
	}
	for _, app := range apps {
		if app.Autoscaling == nil || app.Deleting || app.Image == "" {
			continue
		}
		if err := s.reconcileApp(ctx, tx, app, nodes, replicas[app.ID], now); err != nil {
			return fmt.Errorf("schedule app %s: %w", app.ID, err)
		}
	}
	if err := s.assignQueuedJobs(ctx, tx, nodes, now); err != nil {
		return err
	}
	var after int64
	if err := tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if after != before {
		s.store.notifyAgents()
	}
	return nil
}

func readSchedulerNodes(ctx context.Context, tx *sql.Tx) (map[string]*schedulerNode, error) {
	rows, err := tx.QueryContext(ctx, `SELECT node_id, arch, last_heartbeat, self_fencing, route_coordination, tcp_health, l4_services, jobs, image_pull, metrics FROM nodes ORDER BY node_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	nodes := make(map[string]*schedulerNode)
	for rows.Next() {
		n := &schedulerNode{}
		var last int64
		var metrics []byte
		if err := rows.Scan(&n.id, &n.arch, &last, &n.fencing, &n.routeSupport, &n.tcpHealth, &n.l4Services, &n.jobs, &n.imagePull, &metrics); err != nil {
			return nil, err
		}
		n.lastSeen = time.UnixMilli(last)
		if metrics != nil {
			if err := protojson.Unmarshal(metrics, &n.metrics); err != nil {
				return nil, fmt.Errorf("decode metrics for node %s: %w", n.id, err)
			}
			n.hasMetrics = true
		}
		nodes[n.id] = n
	}
	return nodes, rows.Err()
}

func readSchedulerReplicas(ctx context.Context, tx *sql.Tx, nodes map[string]*schedulerNode) (map[string][]scheduledReplica, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT p.placement_id, p.node_id, p.managed_app_id, p.desired_version, p.status,
		       CASE WHEN p.desired_version IS NULL THEN a.config ELSE r.config END, p.spec,
		       p.rollout_from_version, previous.config, p.route_draining
		FROM placements p LEFT JOIN apps a ON a.app_id=p.managed_app_id
		LEFT JOIN app_revisions r ON r.app_id=p.managed_app_id AND r.version=p.desired_version
		LEFT JOIN app_revisions previous ON previous.app_id=p.managed_app_id AND previous.version=p.rollout_from_version
		ORDER BY p.placement_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	byApp := make(map[string][]scheduledReplica)
	for rows.Next() {
		var p scheduledReplica
		var app sql.NullString
		var version sql.Null[uint32]
		var rollout sql.Null[uint32]
		var state, config, spec, oldConfig []byte
		if err := rows.Scan(&p.id, &p.node, &app, &version, &state, &config, &spec, &rollout, &oldConfig, &p.draining); err != nil {
			return nil, err
		}
		n := nodes[p.node]
		if n == nil {
			return nil, fmt.Errorf("placement %s has missing node %s", p.id, p.node)
		}
		if app.Valid {
			var cfg models.AppConfig
			if err := json.Unmarshal(config, &cfg); err != nil {
				return nil, fmt.Errorf("decode config for placement %s: %w", p.id, err)
			}
			p.cpu, p.memory, p.arch = cfg.CPUMillicores, cfg.MemoryBytes, cfg.TargetArch
		} else {
			var manual pb.PlacementSpec
			if err := protojson.Unmarshal(spec, &manual); err != nil {
				return nil, fmt.Errorf("decode placement %s: %w", p.id, err)
			}
			p.cpu, p.memory = manual.CpuMillicores, manual.MemoryBytes
		}
		if math.MaxUint64-n.reservedCPU < p.cpu || math.MaxUint64-n.reservedMemory < p.memory {
			return nil, fmt.Errorf("resource reservations overflow for node %s", n.id)
		}
		n.reservedCPU += p.cpu
		n.reservedMemory += p.memory
		if rollout.Valid {
			var cfg models.AppConfig
			if err := json.Unmarshal(oldConfig, &cfg); err != nil {
				return nil, fmt.Errorf("decode previous config for placement %s: %w", p.id, err)
			}
			p.oldCPU, p.oldMemory, p.rollout = cfg.CPUMillicores, cfg.MemoryBytes, true
			if math.MaxUint64-n.reservedCPU < p.oldCPU || math.MaxUint64-n.reservedMemory < p.oldMemory {
				return nil, fmt.Errorf("resource reservations overflow for node %s", n.id)
			}
			n.reservedCPU += p.oldCPU
			n.reservedMemory += p.oldMemory
		}
		if !version.Valid {
			continue
		}
		p.app, p.version = app.String, version.V
		if state != nil {
			p.status = &pb.PlacementStatus{}
			if err := protojson.Unmarshal(state, p.status); err != nil {
				return nil, fmt.Errorf("decode status for placement %s: %w", p.id, err)
			}
		}
		byApp[p.app] = append(byApp[p.app], p)
	}
	return byApp, rows.Err()
}

func (s *Scheduler) reconcileApp(ctx context.Context, tx *sql.Tx, app models.App, nodes map[string]*schedulerNode, replicas []scheduledReplica, now time.Time) error {
	policy := app.Autoscaling
	desired := policy.DesiredReplicas
	var migrationBlocked bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_runs
		WHERE kind='migration' AND app_id=? AND app_version<=? AND status<>'succeeded')`,
		app.ID, app.ConfigVersion).Scan(&migrationBlocked); err != nil {
		return err
	}
	var lastScale int64
	if err := tx.QueryRowContext(ctx, `SELECT last_scale_at FROM app_scheduling WHERE app_id=?`, app.ID).Scan(&lastScale); err != nil {
		return err
	}
	if app.Autoscaling.IsEnabled() {
		if next, ok := autoscaleCount(app, replicas, nodes, now, time.UnixMilli(lastScale)); ok && next != desired {
			if _, err := tx.ExecContext(ctx, `UPDATE app_scheduling SET desired_replicas=?, last_scale_at=? WHERE app_id=?`,
				next, now.UnixMilli(), app.ID); err != nil {
				return err
			}
			desired = next
		}
	}

	for i := range replicas {
		p := &replicas[i]
		if p.draining {
			continue
		}
		old := nodes[p.node]
		if now.Sub(old.lastSeen) <= failoverAfter {
			continue
		}
		requirements := app
		requirements.CPUMillicores, requirements.MemoryBytes, requirements.TargetArch = p.cpu, p.memory, p.arch
		target := s.selectNode(requirements, nodes, replicas, now)
		if target == nil {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE placements SET node_id=?, status=NULL, rollout_from_version=NULL WHERE placement_id=?`, target.id, p.id); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, old.id, target.id); err != nil {
			return err
		}
		old.reservedCPU -= p.cpu + p.oldCPU
		old.reservedMemory -= p.memory + p.oldMemory
		target.reservedCPU = saturatingAdd(target.reservedCPU, p.cpu)
		target.reservedMemory = saturatingAdd(target.reservedMemory, p.memory)
		p.node, p.status, p.rollout, p.oldCPU, p.oldMemory = target.id, nil, false, 0, 0
	}

	active := 0
	for i := range replicas {
		if !replicas[i].draining {
			active++
		}
	}
	for i := range replicas {
		p := &replicas[i]
		if active >= desired || !p.draining {
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE placements SET route_draining=0 WHERE placement_id=?`, p.id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM route_drains WHERE placement_id=?`, p.id); err != nil {
			return err
		}
		p.draining = false
		active++
	}
	for active < desired && !migrationBlocked {
		target := s.selectNode(app, nodes, replicas, now)
		if target == nil {
			break
		}
		id := uuid.New().String()
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO placements (placement_id,node_id,app_id,managed_app_id,desired_version) VALUES (?,?,?,?,?)`,
			id, target.id, app.ID, app.ID, app.ConfigVersion); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, target.id); err != nil {
			return err
		}
		replicas = append(replicas, scheduledReplica{id: id, node: target.id, app: app.ID, version: app.ConfigVersion, cpu: app.CPUMillicores, memory: app.MemoryBytes})
		active++
		target.reservedCPU = saturatingAdd(target.reservedCPU, app.CPUMillicores)
		target.reservedMemory = saturatingAdd(target.reservedMemory, app.MemoryBytes)
	}
	for active > desired {
		index := len(replicas) - 1
		for replicas[index].draining {
			index--
		}
		p := replicas[index]
		if app.Routed() {
			if _, err := tx.ExecContext(ctx, `UPDATE placements SET route_draining=1 WHERE placement_id=?`, p.id); err != nil {
				return err
			}
			replicas[index].draining = true
			active--
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM placements WHERE placement_id=?`, p.id); err != nil {
			return err
		}
		if err := bumpNodes(ctx, tx, p.node); err != nil {
			return err
		}
		n := nodes[p.node]
		n.reservedCPU -= p.cpu + p.oldCPU
		n.reservedMemory -= p.memory + p.oldMemory
		replicas = append(replicas[:index], replicas[index+1:]...)
		active--
	}
	if migrationBlocked {
		log.Printf("scheduler: app %s (%s) v%d blocked by pending/failed/uncertain migration", app.Slug, app.ID, app.ConfigVersion)
		return nil
	}
	return advanceRollout(ctx, tx, app, desired, nodes, replicas, now)
}

func (s *Scheduler) selectNode(app models.App, nodes map[string]*schedulerNode, replicas []scheduledReplica, now time.Time) *schedulerNode {
	counts := make(map[string]int)
	for _, p := range replicas {
		counts[p.node]++
	}
	candidates := make([]*schedulerNode, 0, len(nodes))
	requiresPrivate := !s.allowUnfenced || len(app.Secrets) > 0 || app.Routed()
	for _, n := range nodes {
		private := s.secrets.HasNodeToken(n.id)
		if (!n.fencing && (!s.allowUnfenced || app.Routed())) || (requiresPrivate && !private) || (app.Routed() && !n.routeSupport) ||
			(app.HealthProtocol == "tcp" && !n.tcpHealth) || !canFit(n, app, now) {
			continue
		}
		candidates = append(candidates, n)
	}
	sort.Slice(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if counts[a.id] != counts[b.id] {
			return counts[a.id] < counts[b.id]
		}
		if a.reservedCPU != b.reservedCPU {
			return a.reservedCPU < b.reservedCPU
		}
		return a.id < b.id
	})
	if len(candidates) == 0 {
		return nil
	}
	return candidates[0]
}

func autoscaleCount(app models.App, replicas []scheduledReplica, nodes map[string]*schedulerNode, now, lastScale time.Time) (int, bool) {
	if !app.Autoscaling.IsEnabled() || app.CPUMillicores == 0 || app.MemoryBytes == 0 ||
		app.Autoscaling.TargetCPUPercent <= 0 || app.Autoscaling.TargetMemoryPercent <= 0 ||
		len(replicas) == 0 || len(replicas) != app.Autoscaling.DesiredReplicas {
		return 0, false
	}
	cpuTotal, memoryTotal := 0.0, 0.0
	for _, p := range replicas {
		n := nodes[p.node]
		if p.draining || n == nil || now.Sub(n.lastSeen) > offlineAfter || p.status == nil ||
			p.status.State != "running" || p.status.HealthStatus != "healthy" ||
			p.status.ObservedConfigVersion != p.version || p.version != app.ConfigVersion || p.status.RolloutInProgress || !p.status.CpuSampleValid || !p.status.MemorySampleValid ||
			math.IsNaN(float64(p.status.CpuPercent)) || math.IsInf(float64(p.status.CpuPercent), 0) || p.status.CpuPercent < 0 {
			return 0, false
		}
		cpuTotal += float64(p.status.CpuPercent) * 1000 / float64(app.CPUMillicores)
		memoryTotal += float64(p.status.MemoryBytes) * 100 / float64(app.MemoryBytes)
	}
	raw := math.Ceil(max(cpuTotal/float64(app.Autoscaling.TargetCPUPercent),
		memoryTotal/float64(app.Autoscaling.TargetMemoryPercent)))
	next := app.Autoscaling.MaxReplicas
	if raw < float64(next) {
		next = max(app.Autoscaling.MinReplicas, int(raw))
	}
	if next > len(replicas) && now.Sub(lastScale) < scaleUpCooldown ||
		next < len(replicas) && now.Sub(lastScale) < scaleDownCooldown {
		return 0, false
	}
	return next, true
}

func advanceRollout(ctx context.Context, tx *sql.Tx, app models.App, desired int, nodes map[string]*schedulerNode, replicas []scheduledReplica, now time.Time) error {
	var next *scheduledReplica
	var unhealthyNext *scheduledReplica
	for i := range replicas {
		p := &replicas[i]
		if p.draining {
			continue
		}
		n := nodes[p.node]
		online := n != nil && now.Sub(n.lastSeen) <= offlineAfter
		ready := online && p.status != nil && p.status.State == "running" &&
			p.status.HealthStatus == "healthy" && p.status.ObservedConfigVersion == p.version && !p.status.RolloutInProgress
		if p.version == app.ConfigVersion {
			if !ready {
				return nil
			}
			if p.rollout {
				if _, err := tx.ExecContext(ctx, `UPDATE placements SET rollout_from_version=NULL WHERE placement_id=?`, p.id); err != nil {
					return err
				}
				n.reservedCPU -= p.oldCPU
				n.reservedMemory -= p.oldMemory
				p.rollout = false
			}
			continue
		}
		if p.status != nil && p.status.RolloutInProgress {
			return nil
		}
		if !ready && unhealthyNext == nil {
			unhealthyNext = p
		} else if next == nil {
			next = p
		}
	}
	if unhealthyNext != nil {
		next = unhealthyNext
	}
	if next == nil {
		return nil
	}
	node := nodes[next.node]
	if node == nil || (app.PullImage && !node.imagePull) || !canFit(node, app, now) {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `UPDATE placements SET desired_version=?, rollout_from_version=? WHERE placement_id=?`,
		app.ConfigVersion, next.version, next.id); err != nil {
		return err
	}
	node.reservedCPU = saturatingAdd(node.reservedCPU, app.CPUMillicores)
	node.reservedMemory = saturatingAdd(node.reservedMemory, app.MemoryBytes)
	return bumpNodes(ctx, tx, next.node)
}

func canFit(n *schedulerNode, app models.App, now time.Time) bool {
	return n.hasMetrics && now.Sub(n.lastSeen) <= offlineAfter &&
		(!app.PullImage || n.imagePull) &&
		(!app.RequiresL4() || n.l4Services) &&
		(app.HealthProtocol != "tcp" || n.tcpHealth) &&
		(app.TargetArch == "" || n.arch == app.TargetArch) && n.metrics.TempCelsius <= 80 &&
		n.metrics.CpuCores > 0 && uint64(n.metrics.CpuCores)*1000 >= n.reservedCPU &&
		uint64(n.metrics.CpuCores)*1000-n.reservedCPU >= app.CPUMillicores &&
		n.metrics.RamFreeMb >= ceilMB(app.MemoryBytes) &&
		math.MaxUint64-n.reservedMemory >= app.MemoryBytes &&
		n.metrics.RamTotalMb >= ceilMB(n.reservedMemory+app.MemoryBytes)
}

func ceilMB(bytes uint64) uint64 {
	const mb = 1024 * 1024
	return bytes/mb + boolInt(bytes%mb != 0)
}

func boolInt(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

func saturatingAdd(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

func bumpNodes(ctx context.Context, tx *sql.Tx, ids ...string) error {
	for _, id := range ids {
		if _, err := tx.ExecContext(ctx, `UPDATE nodes SET revision=revision+1 WHERE node_id=?`, id); err != nil {
			return err
		}
	}
	return nil
}
