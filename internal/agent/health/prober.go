package health

import (
	"context"
	"net"
	"net/http"
	"strconv"
	"sync"
	"time"
)

const (
	StatusStarting  = "starting"
	StatusHealthy   = "healthy"
	StatusUnhealthy = "unhealthy"
)

type Target struct {
	PlacementId    string
	HostPort       uint32
	HealthPath     string
	HealthProtocol string
	ProbeHost      string
	ProbePort      uint32
}

type record struct {
	target           Target
	status           string
	consecutiveOk    int
	consecutiveFails int
}

type targetKey struct {
	placement string
	port      uint32
}

type Prober struct {
	mu      sync.RWMutex
	records map[targetKey]*record
	client  *http.Client
	host    string
}

func NewProber() *Prober {
	return &Prober{
		records: make(map[targetKey]*record),
		client:  &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{}},
		host:    "127.0.0.1",
	}
}

// SetHost must be called before Start.
func (p *Prober) SetHost(host string) {
	p.host = host
}

func (p *Prober) Register(target Target) {
	p.mu.Lock()
	defer p.mu.Unlock()

	key := targetKey{target.PlacementId, target.HostPort}
	if rec, exists := p.records[key]; !exists || rec.target != target {
		p.records[key] = &record{
			target:           target,
			status:           StatusStarting,
			consecutiveOk:    0,
			consecutiveFails: 0,
		}
	}
}

func (p *Prober) RegisterIfAbsent(target Target) {
	p.mu.Lock()
	defer p.mu.Unlock()
	key := targetKey{target.PlacementId, target.HostPort}
	if _, ok := p.records[key]; !ok {
		p.records[key] = &record{target: target, status: StatusStarting}
	}
}

func (p *Prober) Unregister(target Target) {
	p.mu.Lock()
	defer p.mu.Unlock()

	if target.HostPort != 0 {
		delete(p.records, targetKey{target.PlacementId, target.HostPort})
		return
	}
	for key := range p.records {
		if key.placement == target.PlacementId {
			delete(p.records, key)
		}
	}
}

func (p *Prober) GetStatus(target Target) string {
	p.mu.RLock()
	defer p.mu.RUnlock()

	key := targetKey{target.PlacementId, target.HostPort}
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
				go p.probe(rec)
			}
			p.mu.RUnlock()
		}
	}
}

func (p *Prober) probe(rec *record) {
	target := rec.target
	host, port := p.host, target.HostPort
	if target.ProbePort != 0 {
		host, port = target.ProbeHost, target.ProbePort
	}
	address := net.JoinHostPort(host, strconv.FormatUint(uint64(port), 10))
	healthy := false
	if host == "" {
		healthy = false
	} else if target.HealthProtocol == "tcp" {
		conn, err := net.DialTimeout("tcp", address, 2*time.Second)
		if err == nil {
			healthy = true
			_ = conn.Close()
		}
	} else if target.HealthProtocol == "" || target.HealthProtocol == "http" {
		resp, err := p.client.Get("http://" + address + target.HealthPath)
		if resp != nil {
			defer resp.Body.Close()
			healthy = err == nil && resp.StatusCode == http.StatusOK
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.records[targetKey{target.PlacementId, target.HostPort}] != rec {
		return
	}
	if !healthy {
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
