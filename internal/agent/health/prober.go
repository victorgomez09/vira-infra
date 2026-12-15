package health

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"
)

const (
	StatusStarting  = "starting"
	StatusHealthy   = "healthy"
	StatusUnhealthy = "unhealthy"
)

type Target struct {
	PlacementId string
	HostPort    uint32
	HealthPath  string
}

type record struct {
	target           Target
	status           string
	consecutiveOk    int
	consecutiveFails int
}

type Prober struct {
	mu      sync.RWMutex
	records map[string]*record
	client  *http.Client
}

func NewProber() *Prober {
	return &Prober{
		records: make(map[string]*record),
		client:  &http.Client{},
	}
}

func (p *Prober) Register(target Target) {
	p.mu.Lock()
	defer p.mu.Unlock()

	key := target.PlacementId
	// Re-registering with a different port or path (e.g. rolling update) resets the probe state
	if rec, exists := p.records[key]; !exists || rec.target != target {
		p.records[key] = &record{
			target:           target,
			status:           StatusStarting,
			consecutiveOk:    0,
			consecutiveFails: 0,
		}
	}
}

func (p *Prober) Unregister(target Target) {
	p.mu.Lock()
	defer p.mu.Unlock()

	key := target.PlacementId
	delete(p.records, key)
}

func (p *Prober) GetStatus(target Target) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	key := target.PlacementId
	if rec, exists := p.records[key]; exists {
		return rec.status
	}
	return StatusStarting
}

func (p *Prober) Start(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.mu.RLock()
			for _, rec := range p.records {
				go p.probe(rec.target)
			}
			p.mu.RUnlock()
		}
	}
}

func (p *Prober) probe(target Target) {
	url := "http://" + fmt.Sprintf("%s:%d%s", "127.0.0.1", target.HostPort, target.HealthPath)
	resp, err := p.client.Get(url)
	p.mu.Lock()
	defer p.mu.Unlock()
	rec, exists := p.records[target.PlacementId]
	if !exists {
		return
	}
	if err != nil || resp.StatusCode != http.StatusOK {
		rec.consecutiveFails++
		rec.consecutiveOk = 0
		if rec.consecutiveFails >= 2 {
			rec.status = StatusUnhealthy
		}
	} else {
		rec.consecutiveOk++
		rec.consecutiveFails = 0
		if rec.consecutiveOk >= 2 {
			rec.status = StatusHealthy
		}
	}
}
