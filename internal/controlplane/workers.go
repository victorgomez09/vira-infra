package controlplane

import (
	"github.com/victorgomez09/vira-infra/internal/controlplane/proxy"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

type (
	Scheduler       = services.Scheduler
	ProxyConfig     = proxy.Config
	ProxyController = proxy.Controller
)

func NewScheduler(store *Store, secrets SecretService) *Scheduler {
	return services.NewScheduler(repository.NewSchedulerStore(store.db), secrets, store.events)
}

func NewProxyController(store *Store, config ProxyConfig) (*ProxyController, error) {
	// A nil store is accepted to validate the configuration alone.
	var routes proxy.Routes
	if store != nil {
		routes = store.routes()
	}
	return proxy.NewController(routes, config)
}
