// Package events signals in-process state changes to the scheduler and to the
// connected agent streams.
package events

import "sync"

type Hub struct {
	reconcile chan struct{}
	watchMu   sync.Mutex
	watchers  map[chan struct{}]struct{}
}

func NewHub() *Hub {
	return &Hub{reconcile: make(chan struct{}, 1), watchers: make(map[chan struct{}]struct{})}
}

// NotifyChange wakes both the scheduler and the agents.
func (h *Hub) NotifyChange() {
	h.NotifyScheduler()
	h.NotifyAgents()
}

func (h *Hub) NotifyScheduler() {
	select {
	case h.reconcile <- struct{}{}:
	default:
	}
}

func (h *Hub) SchedulerSignal() <-chan struct{} {
	return h.reconcile
}

func (h *Hub) NotifyAgents() {
	h.watchMu.Lock()
	defer h.watchMu.Unlock()
	for watcher := range h.watchers {
		select {
		case watcher <- struct{}{}:
		default:
		}
	}
}

func (h *Hub) WatchChanges() (<-chan struct{}, func()) {
	watcher := make(chan struct{}, 1)
	h.watchMu.Lock()
	h.watchers[watcher] = struct{}{}
	h.watchMu.Unlock()
	return watcher, func() {
		h.watchMu.Lock()
		delete(h.watchers, watcher)
		h.watchMu.Unlock()
	}
}
