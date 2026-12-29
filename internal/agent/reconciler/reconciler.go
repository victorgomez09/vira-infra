package reconciler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"sync"
	"time"
	"uuid"

	"github.com/victorgomez09/vira-infra/internal/agent/health"
	"github.com/victorgomez09/vira-infra/internal/agent/runtime"
	"github.com/victorgomez09/vira-infra/internal/agent/secrets"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
)

// backoffState keeps track of the number of retry attempts for a backoff mechanism.
const (
	backoffBase           = 2 * time.Second
	backoffMax            = 60 * time.Second
	defaultRolloutTimeout = 30 * time.Second
	defaultDrainDelay     = 2 * time.Second
	routeDrainDelay       = 15 * time.Second
)

// containerRuntime is the subset of runtime.DockerRuntime used by the reconciler.
type containerRuntime interface {
	ListManaged(ctx context.Context) ([]runtime.ManagedContainer, error)
	EnsureImage(ctx context.Context, imageRef string) error
	PullImage(ctx context.Context, imageRef string) error
	RunContainer(ctx context.Context, placement *pb.Placement, secretMounts []secrets.VolumeBinding) (string, uint32, error)
	StopAndRemoveContainer(ctx context.Context, containerID string) error
	GetContainerStats(ctx context.Context, containerID string) (float64, uint64, uint64, error)
}

// healthProber is the subset of health.Prober used by the reconciler.
type healthProber interface {
	Register(target health.Target)
	RegisterIfAbsent(target health.Target)
	Unregister(target health.Target)
	GetStatus(target health.Target) string
}

type backoffState struct {
	attempts      int
	nextAllowedAt time.Time
	lastError     string
}

type drainState struct {
	container string
	request   string
	started   time.Time
	rejected  bool
}

type routeRequestState struct {
	container, request string
	healthy            bool
}

type Reconciler struct {
	reconcileMu   sync.Mutex
	mu            sync.RWMutex
	desiredState  map[string]*pb.Placement
	backoffMu     sync.Mutex // protects backoffs: read by BuildObservedPlacements from other goroutines
	backoffs      map[string]*backoffState
	rollouts      map[string]time.Time // placementID -> when the new version started its rolling update; only used by the reconcile loop
	draining      map[string]drainState
	requestMu     sync.Mutex
	routeRequests map[string]routeRequestState
	triggerCh     chan struct{} // Channel to trigger instantaneous reconciliation when DesiredStateUpdate arrives
	rt            containerRuntime
	sec           *secrets.Manager
	prober        healthProber

	rolloutTimeout time.Duration // how long a new version may take to become healthy
	drainDelay     time.Duration // grace period before removing the old version
}

func NewReconciler(rt *runtime.DockerRuntime, sec *secrets.Manager, prober *health.Prober) *Reconciler {
	return &Reconciler{
		backoffs:      make(map[string]*backoffState),
		rollouts:      make(map[string]time.Time),
		draining:      make(map[string]drainState),
		routeRequests: make(map[string]routeRequestState),
		triggerCh:     make(chan struct{}, 1),
		rt:            rt,
		sec:           sec,
		prober:        prober,

		rolloutTimeout: defaultRolloutTimeout,
		drainDelay:     defaultDrainDelay,
	}
}

func (r *Reconciler) SetDesiredState(update *pb.DesiredStateUpdate) {
	r.mu.Lock()
	defer r.mu.Unlock()

	log.Printf("[reconciler] SetDesiredState revision=%d placements=%d", update.Revision, len(update.Placements))
	r.desiredState = make(map[string]*pb.Placement, len(update.Placements))
	for _, placement := range update.Placements {
		r.desiredState[placement.PlacementId] = placement
	}

	select {
	case r.triggerCh <- struct{}{}:
	default:
	}
}

func (r *Reconciler) Start(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	log.Printf("[reconciler] loop started interval=%s", interval)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			log.Printf("[reconciler] iteration trigger=ticker")
			r.ReconcileOnce(ctx)
		case <-r.triggerCh:
			log.Printf("[reconciler] iteration trigger=desired_state")
			r.ReconcileOnce(ctx)
		}
	}
}

func (r *Reconciler) ReconcileOnce(ctx context.Context) {
	r.reconcileMu.Lock()
	defer r.reconcileMu.Unlock()
	// 1. photo of desired state
	r.mu.RLock()
	if r.desiredState == nil {
		r.mu.RUnlock()
		return
	}
	desired := make(map[string]*pb.Placement, len(r.desiredState))
	maps.Copy(desired, r.desiredState)
	r.mu.RUnlock()

	// 2. inventory of managed containers
	managed, err := r.rt.ListManaged(ctx)
	if err != nil {
		log.Printf("failed to list managed containers: %v", err)
		return
	}
	log.Printf("[reconciler] ReconcileOnce desired=%d managed_containers=%d", len(desired), len(managed))

	byPlacement := make(map[string][]runtime.ManagedContainer)
	for _, c := range managed {
		byPlacement[c.PlacementID] = append(byPlacement[c.PlacementID], c)
	}
	for id, containers := range byPlacement {
		if _, assigned := desired[id]; assigned {
			continue
		}
		log.Printf("[reconciler] removing orphan placement=%s containers=%d", id, len(containers))
		r.prober.Unregister(health.Target{PlacementId: id})
		allRemoved := true
		for _, container := range containers {
			if err := r.rt.StopAndRemoveContainer(ctx, container.ContainerID); err != nil {
				log.Printf("failed to stop and remove container %s: %v", container.ContainerID, err)
				allRemoved = false
			}
		}
		if allRemoved {
			if err := r.sec.CleanupAll(id); err != nil {
				log.Printf("failed to clean up secrets for removed placement %s: %v", id, err)
			}
		}
	}

	for id, p := range desired {
		if ctx.Err() != nil {
			return
		}
		r.reconcilePlacement(ctx, id, p, byPlacement[id])
	}

	// forget state of placements that are no longer desired
	r.backoffMu.Lock()
	for id := range r.backoffs {
		if _, ok := desired[id]; !ok {
			delete(r.backoffs, id)
		}
	}
	r.backoffMu.Unlock()
	for id := range r.rollouts {
		if _, ok := desired[id]; !ok {
			delete(r.rollouts, id)
		}
	}
	for id := range r.draining {
		if _, ok := desired[id]; !ok {
			delete(r.draining, id)
		}
	}
	r.requestMu.Lock()
	for id := range r.routeRequests {
		if _, ok := desired[id]; !ok {
			delete(r.routeRequests, id)
		}
	}
	r.requestMu.Unlock()
}

// Fence removes managed containers and prevents reconciliation until a new
// desired-state snapshot is received.
func (r *Reconciler) Fence(ctx context.Context) error {
	r.reconcileMu.Lock()
	defer r.reconcileMu.Unlock()

	r.mu.Lock()
	r.desiredState = nil
	r.mu.Unlock()
	r.requestMu.Lock()
	clear(r.routeRequests)
	r.requestMu.Unlock()

	managed, err := r.rt.ListManaged(ctx)
	if err != nil {
		return fmt.Errorf("list containers for fencing: %w", err)
	}
	var failures []error
	for _, c := range managed {
		if err := r.rt.StopAndRemoveContainer(ctx, c.ContainerID); err != nil {
			failures = append(failures, fmt.Errorf("fence container %s: %w", c.ContainerID, err))
			continue
		}
		r.prober.Unregister(health.Target{PlacementId: c.PlacementID})
	}
	return errors.Join(failures...)
}

// BuildObservedPlacements reports the observed status of every desired placement (Spec is left nil).
func (r *Reconciler) BuildObservedPlacements(ctx context.Context) []*pb.Placement {
	r.mu.RLock()
	desired := make(map[string]*pb.Placement, len(r.desiredState))
	maps.Copy(desired, r.desiredState)
	r.mu.RUnlock()

	managed, err := r.rt.ListManaged(ctx)
	if err != nil {
		log.Printf("failed to list managed containers: %v", err)
	}
	byPlacement := make(map[string][]runtime.ManagedContainer)
	for _, c := range managed {
		byPlacement[c.PlacementID] = append(byPlacement[c.PlacementID], c)
	}

	observed := make([]*pb.Placement, 0, len(desired))
	for id, p := range desired {
		lastError := r.lastError(id)
		status := &pb.PlacementStatus{State: "pending", ErrorMessage: lastError, RolloutInProgress: len(byPlacement[id]) > 1}

		if c := pickObserved(byPlacement[id], p.Spec.ConfigVersion); c != nil {
			status.ContainerId = c.ContainerID
			status.ObservedConfigVersion = c.ConfigVersion
			status.HostPort = c.HostPort
			status.ContainerIp = c.ContainerIP

			if c.State == "running" {
				status.State = "running"
				status.HealthStatus = r.prober.GetStatus(health.Target{PlacementId: id, HostPort: c.HostPort})
				cpu, mem, _, err := r.rt.GetContainerStats(ctx, c.ContainerID)
				status.MemoryMb = mem / 1024 / 1024
				if err != nil {
					if !errors.Is(err, runtime.ErrCPUSamplePending) {
						log.Printf("failed to get stats of container %s: %v", c.ContainerID, err)
					}
				} else {
					status.CpuPercent = float32(cpu)
					status.CpuSampleValid = true
					status.MemoryBytes = mem
					status.MemorySampleValid = true
				}
			} else {
				status.State = "restarting"
			}
		}
		for _, c := range byPlacement[id] {
			if p.Spec.RouteManaged && c.ConfigVersion == p.Spec.ConfigVersion {
				healthy := c.State == "running" && r.prober.GetStatus(health.Target{PlacementId: id, HostPort: c.HostPort}) == health.StatusHealthy
				request := r.routeRequest(id, c.ContainerID, healthy)
				if healthy {
					status.ReadyRequestId = request
				} else if lastError == routeFailure {
					status.RollbackContainerId, status.RollbackRequestId = c.ContainerID, request
				}
			}
			if c.State != "running" || c.ConfigVersion == p.Spec.ConfigVersion {
				continue
			}
			status.PreviousBackends = append(status.PreviousBackends, &pb.BackendStatus{
				ContainerId: c.ContainerID, ConfigVersion: c.ConfigVersion, HostPort: c.HostPort,
				HealthStatus: r.prober.GetStatus(health.Target{PlacementId: id, HostPort: c.HostPort}),
				ContainerIp:  c.ContainerIP,
			})
		}

		observed = append(observed, &pb.Placement{PlacementId: id, Status: status})
	}
	return observed
}

// pickObserved prefers the running container of the desired version, then any running one, then any container.
func pickObserved(containers []runtime.ManagedContainer, desiredVersion uint32) *runtime.ManagedContainer {
	var best *runtime.ManagedContainer
	bestScore := -1
	for i := range containers {
		score := 0
		if containers[i].State == "running" {
			score += 2
		}
		if containers[i].ConfigVersion == desiredVersion {
			score++
		}
		if score > bestScore {
			best, bestScore = &containers[i], score
		}
	}
	return best
}

func (r *Reconciler) reconcilePlacement(ctx context.Context, id string, p *pb.Placement, containers []runtime.ManagedContainer) {
	var current *runtime.ManagedContainer // container with the desired config version
	var olds []runtime.ManagedContainer   // containers with any other version
	for i, c := range containers {
		if c.ConfigVersion == p.Spec.ConfigVersion {
			current = &containers[i]
		} else {
			olds = append(olds, c)
		}
	}
	oldRunning := firstRunning(olds)
	if p.Spec.RouteManaged {
		for _, old := range olds {
			if old.State == "running" {
				r.prober.RegisterIfAbsent(targetFor(p, old.HostPort, old.ContainerIP))
			}
		}
	}

	switch {
	// Case 1: no container at all
	case len(containers) == 0:
		log.Printf("[reconciler] placement=%s v=%d action=start_missing", id, p.Spec.ConfigVersion)
		r.startWithBackoff(ctx, id, p)

	// Current version running
	case current != nil && current.State == "running":
		if len(olds) == 0 {
			delete(r.rollouts, id)
			target := targetFor(p, current.HostPort, current.ContainerIP)
			r.prober.Register(target)
			healthStatus := r.prober.GetStatus(target)
			log.Printf("[reconciler] placement=%s v=%d container=%s state=running health=%s", id, p.Spec.ConfigVersion, current.ContainerID, healthStatus)
			if p.Spec.RouteManaged {
				r.routeRequest(id, current.ContainerID, healthStatus == health.StatusHealthy)
			}
			if healthStatus == health.StatusUnhealthy {
				if p.Spec.RouteManaged {
					r.recordRouteFailure(id)
					if !r.awaitRouteDrain(id, current.ContainerID, p.Spec.RouteRejectedContainerId, p.Spec.RouteRejectedRequestId, true) {
						return
					}
				}
				if err := r.rt.StopAndRemoveContainer(ctx, current.ContainerID); err != nil {
					log.Printf("failed to remove unhealthy container %s: %v", current.ContainerID, err)
					return
				}
				r.prober.Unregister(target)
				delete(r.draining, id)
				r.recordFailure(id, fmt.Errorf("container failed health checks"))
			} else {
				delete(r.draining, id)
				if r.lastError(id) == routeFailure {
					r.clearBackoff(id)
				}
			}
			return
		}
		log.Printf("[reconciler] placement=%s v=%d action=progress_rollout current=%s olds=%d", id, p.Spec.ConfigVersion, current.ContainerID, len(olds))
		r.progressRollout(ctx, id, p, current, olds)

	// Case 2: current version is down. If an old version is still serving, the rollout failed.
	case current != nil:
		log.Printf("[reconciler] placement=%s v=%d action=current_not_running container=%s state=%s", id, p.Spec.ConfigVersion, current.ContainerID, current.State)
		if p.Spec.RouteManaged {
			r.recordRouteFailure(id)
			if !r.awaitRouteDrain(id, current.ContainerID, p.Spec.RouteRejectedContainerId, p.Spec.RouteRejectedRequestId, true) {
				return
			}
			if !r.removeContainer(ctx, current.ContainerID) {
				return
			}
			r.prober.Unregister(health.Target{PlacementId: id, HostPort: current.HostPort})
			delete(r.draining, id)
			if oldRunning != nil {
				r.abortRollout(ctx, id, p, *oldRunning, "new container is not running")
			} else {
				r.recordFailure(id, fmt.Errorf("container is not running"))
			}
			return
		}
		if !r.removeContainer(ctx, current.ContainerID) {
			return
		}
		r.prober.Unregister(health.Target{PlacementId: id, HostPort: current.HostPort})
		if oldRunning != nil {
			r.abortRollout(ctx, id, p, *oldRunning, "new container is not running")
			return
		}
		if !r.removeAll(ctx, olds) {
			return
		}
		r.prober.Unregister(health.Target{PlacementId: id})
		r.startWithBackoff(ctx, id, p)

	// Case 3: only an old version is running -> rolling update, keep the old one alive
	case oldRunning != nil:
		log.Printf("[reconciler] placement=%s v=%d action=start_rollout old_container=%s old_v=%d", id, p.Spec.ConfigVersion, oldRunning.ContainerID, oldRunning.ConfigVersion)
		if !r.backoffElapsed(id) {
			log.Printf("[reconciler] placement=%s waiting backoff before rollout", id)
			return
		}
		r.rollouts[id] = time.Now()
		if !r.startWithBackoff(ctx, id, p) {
			delete(r.rollouts, id)
		}

	// Case 2: only dead old versions
	default:
		log.Printf("[reconciler] placement=%s v=%d action=replace_dead_olds count=%d", id, p.Spec.ConfigVersion, len(olds))
		if !r.removeAll(ctx, olds) {
			return
		}
		r.prober.Unregister(health.Target{PlacementId: id})
		r.startWithBackoff(ctx, id, p)
	}
}

// progressRollout runs while the new and old containers coexist.
func (r *Reconciler) progressRollout(ctx context.Context, id string, p *pb.Placement, current *runtime.ManagedContainer, olds []runtime.ManagedContainer) {
	started, ok := r.rollouts[id]
	if !ok {
		started = time.Now()
		r.rollouts[id] = started
	}

	target := targetFor(p, current.HostPort, current.ContainerIP)
	r.prober.Register(target)
	healthStatus := r.prober.GetStatus(target)
	if p.Spec.RouteManaged {
		r.routeRequest(id, current.ContainerID, healthStatus == health.StatusHealthy)
	}
	switch healthStatus {
	case health.StatusHealthy:
		if r.lastError(id) == routeFailure {
			r.clearBackoff(id)
		}
		if p.Spec.RouteManaged && p.Spec.RouteApprovedContainerId != current.ContainerID {
			delete(r.draining, id)
			return
		}
		if p.Spec.RouteManaged && !r.awaitRouteDrain(id, current.ContainerID, p.Spec.RouteApprovedContainerId, p.Spec.RouteApprovedRequestId, false) {
			return
		}
		// Short drain margin so in-flight requests on the old container can finish
		select {
		case <-ctx.Done():
			return
		case <-time.After(r.drainDelay):
		}
		if !r.removeAll(ctx, olds) {
			return
		}
		for _, old := range olds {
			r.prober.Unregister(health.Target{PlacementId: id, HostPort: old.HostPort})
		}
		if err := r.sec.CleanupOldVersions(id, p.Spec.ConfigVersion); err != nil {
			log.Printf("failed to clean up old secrets for %s: %v", id, err)
		}
		delete(r.rollouts, id)
		delete(r.draining, id)
		r.clearBackoff(id)
	default:
		if time.Since(started) < r.rolloutTimeout {
			delete(r.draining, id)
			return
		}
		oldRunning := firstRunning(olds)
		if p.Spec.RouteManaged && oldRunning != nil {
			r.recordRouteFailure(id)
			if !r.awaitRouteDrain(id, current.ContainerID, p.Spec.RouteRejectedContainerId, p.Spec.RouteRejectedRequestId, true) {
				return
			}
			if !r.removeContainer(ctx, current.ContainerID) {
				return
			}
			r.prober.Unregister(health.Target{PlacementId: id, HostPort: current.HostPort})
			delete(r.draining, id)
			r.abortRollout(ctx, id, p, *oldRunning, "new version did not become healthy in time")
			return
		}
		if !r.removeContainer(ctx, current.ContainerID) {
			return
		}
		r.prober.Unregister(health.Target{PlacementId: id, HostPort: current.HostPort})
		if oldRunning == nil {
			r.prober.Unregister(health.Target{PlacementId: id})
			delete(r.rollouts, id)
			r.recordFailure(id, fmt.Errorf("new version did not become healthy"))
			return
		}
		r.abortRollout(ctx, id, p, *oldRunning, "new version did not become healthy in time")
	}
}

const routeFailure = "routed rollout failed; waiting for proxy rollback"

func (r *Reconciler) recordRouteFailure(id string) {
	if r.lastError(id) == routeFailure {
		return
	}
	err := errors.New(routeFailure)
	log.Printf("%s: %v", id, err)
	r.recordFailure(id, err)
}

func (r *Reconciler) routeRequest(id, container string, healthy bool) string {
	r.requestMu.Lock()
	defer r.requestMu.Unlock()
	request, ok := r.routeRequests[id]
	if !ok || request.container != container || request.healthy != healthy {
		request = routeRequestState{container: container, healthy: healthy, request: uuid.New().String()}
		r.routeRequests[id] = request
	}
	return request.request
}

func (r *Reconciler) awaitRouteDrain(id, container, approved, approvedRequest string, rejected bool) bool {
	request := r.routeRequest(id, container, !rejected)
	if approved != container || approvedRequest != request {
		delete(r.draining, id)
		return false
	}
	drain, ok := r.draining[id]
	if !ok || drain.container != container || drain.request != request || drain.rejected != rejected {
		r.draining[id] = drainState{container: container, request: request, started: time.Now(), rejected: rejected}
		return false
	}
	return time.Since(drain.started) >= routeDrainDelay
}

// abortRollout drops the new version, records the failure and points the prober back to the old container.
func (r *Reconciler) abortRollout(_ context.Context, id string, p *pb.Placement, old runtime.ManagedContainer, reason string) {
	log.Printf("rollout of %s aborted: %s", id, reason)
	delete(r.rollouts, id)
	r.recordFailure(id, fmt.Errorf("%s", reason))
	if err := r.sec.CleanupOldVersions(id, old.ConfigVersion); err != nil {
		log.Printf("failed to clean up secrets of aborted rollout for %s: %v", id, err)
	}
	r.prober.Register(targetFor(p, old.HostPort, old.ContainerIP))
}

// startWithBackoff starts the placement unless it is in backoff. It returns true on success.
func (r *Reconciler) startWithBackoff(ctx context.Context, id string, p *pb.Placement) bool {
	if !r.backoffElapsed(id) {
		return false
	}

	hostPort, err := r.startPlacement(ctx, p)
	if err != nil {
		log.Printf("failed to start placement %s: %v", id, err)
		r.recordFailure(id, err)
		return false
	}

	r.clearBackoff(id)
	if p.Spec.HealthPort == 0 {
		r.prober.Register(targetFor(p, hostPort, ""))
	}
	return true
}

func (r *Reconciler) startPlacement(ctx context.Context, p *pb.Placement) (uint32, error) {
	var err error
	if p.Spec.PullImage {
		err = r.rt.PullImage(ctx, p.Spec.Image)
	} else {
		err = r.rt.EnsureImage(ctx, p.Spec.Image)
	}
	if err != nil {
		return 0, err
	}
	mounts, err := r.sec.Prepare(p.PlacementId, p.Spec.ConfigVersion, p.Spec.SecretFiles)
	if err != nil {
		return 0, err
	}
	_, hostPort, err := r.rt.RunContainer(ctx, p, mounts)
	return hostPort, err
}

func (r *Reconciler) clearBackoff(id string) {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	delete(r.backoffs, id)
}

func (r *Reconciler) lastError(id string) string {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	if b, ok := r.backoffs[id]; ok {
		return b.lastError
	}
	return ""
}

func (r *Reconciler) backoffElapsed(id string) bool {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	b, ok := r.backoffs[id]
	return !ok || !time.Now().Before(b.nextAllowedAt)
}

// recordFailure increments attempts and schedules the next try with delay min(2s * 2^(attempts-1), 60s).
func (r *Reconciler) recordFailure(id string, err error) {
	r.backoffMu.Lock()
	defer r.backoffMu.Unlock()
	b, ok := r.backoffs[id]
	if !ok {
		b = &backoffState{}
		r.backoffs[id] = b
	}
	b.attempts++
	delay := backoffMax
	if b.attempts < 7 { // 2s * 2^6 already exceeds the cap
		delay = min(backoffBase*time.Duration(1<<(b.attempts-1)), backoffMax)
	}
	b.nextAllowedAt = time.Now().Add(delay)
	b.lastError = err.Error()
}

func (r *Reconciler) removeContainer(ctx context.Context, containerID string) bool {
	if err := r.rt.StopAndRemoveContainer(ctx, containerID); err != nil {
		log.Printf("failed to stop and remove container %s: %v", containerID, err)
		return false
	}
	return true
}

func (r *Reconciler) removeAll(ctx context.Context, containers []runtime.ManagedContainer) bool {
	ok := true
	for _, c := range containers {
		if !r.removeContainer(ctx, c.ContainerID) {
			ok = false
		}
	}
	return ok
}

func firstRunning(containers []runtime.ManagedContainer) *runtime.ManagedContainer {
	for i := range containers {
		if containers[i].State == "running" {
			return &containers[i]
		}
	}
	return nil
}

func targetFor(p *pb.Placement, hostPort uint32, containerIP string) health.Target {
	return health.Target{PlacementId: p.PlacementId, HostPort: hostPort, HealthPath: p.Spec.HealthPath,
		HealthProtocol: p.Spec.HealthProtocol, ProbeHost: containerIP, ProbePort: p.Spec.HealthPort}
}
