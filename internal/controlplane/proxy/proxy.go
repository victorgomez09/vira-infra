// Package proxy publishes the application routes to Caddy or Traefik.
package proxy

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

// Routes provides the routes to publish and records the ones the proxy applied.
type Routes interface {
	Current(context.Context, time.Time) ([]models.Route, error)
	Approve(context.Context, []models.Route, time.Time) error
}

type Config struct {
	Provider            string
	APIURL              string
	APIToken            string
	ProviderToken       string
	CertificateResolver string
	EntryPoint          string
	CaddyServerID       string
}

type Controller struct {
	routes  Routes
	config  Config
	client  *http.Client
	token   [32]byte
	mu      sync.RWMutex
	traefik []byte
}

func NewController(routes Routes, config Config) (*Controller, error) {
	if config.Provider != "caddy" && config.Provider != "traefik" {
		return nil, errors.New("proxy provider must be caddy or traefik")
	}
	u, err := url.Parse(config.APIURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" ||
		(u.Scheme != "https" && !(u.Scheme == "http" && isLoopback(u.Hostname()))) {
		return nil, errors.New("proxy API URL must use HTTPS or loopback HTTP")
	}
	if !isLoopback(u.Hostname()) && config.APIToken == "" {
		return nil, errors.New("remote proxy API requires an authentication token")
	}
	if config.Provider == "caddy" && !validation.Identifier.MatchString(config.CaddyServerID) {
		return nil, errors.New("Caddy server ID must be configured")
	}
	if config.Provider == "traefik" && (len(config.ProviderToken) < 32 ||
		!validation.Identifier.MatchString(config.CertificateResolver) || !validation.Identifier.MatchString(config.EntryPoint)) {
		return nil, errors.New("Traefik requires a provider token, certificate resolver and entry point")
	}
	config.APIURL = strings.TrimRight(config.APIURL, "/")
	return &Controller{routes: routes, config: config, client: &http.Client{Timeout: 5 * time.Second},
		token: sha256.Sum256([]byte(config.ProviderToken))}, nil
}

func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

func (p *Controller) Run(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		if err := p.reconcile(ctx, time.Now()); err != nil && ctx.Err() == nil {
			log.Printf("proxy reconciliation failed: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// Provider reports which proxy this controller configures.
func (p *Controller) Provider() string {
	return p.config.Provider
}

func (p *Controller) reconcile(ctx context.Context, now time.Time) error {
	routes, err := p.routes.Current(ctx, now)
	if err != nil {
		return err
	}
	if p.config.Provider == "traefik" {
		data, err := p.traefikConfig(routes)
		if err != nil {
			return err
		}
		p.mu.Lock()
		p.traefik = data
		p.mu.Unlock()
		if err := p.verifyTraefik(ctx, routes); err != nil {
			return err
		}
	} else {
		for _, route := range routes {
			if route.PublicPort != 0 {
				return errors.New("public TCP/UDP requires Traefik")
			}
		}
		if err := p.applyCaddy(ctx, routes); err != nil {
			return err
		}
	}
	return p.routes.Approve(ctx, routes, time.Now())
}

func (p *Controller) TraefikHandler(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !validation.MatchesToken(token, p.token) {
		w.Header().Set("WWW-Authenticate", "Bearer")
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.traefik == nil {
		http.Error(w, "configuration not ready", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if _, err := w.Write(p.traefik); err != nil {
		log.Printf("write Traefik configuration: %v", err)
	}
}

func (p *Controller) traefikConfig(routes []models.Route) ([]byte, error) {
	type section struct {
		routers, services map[string]any
	}
	sections := map[string]*section{}
	for _, route := range routes {
		if route.Deleting {
			continue
		}
		name := "vira-" + route.ID
		kind := "http"
		if route.PublicPort != 0 {
			kind = route.Protocol
			if kind != "tcp" && kind != "udp" {
				return nil, fmt.Errorf("invalid public transport %q", kind)
			}
		}
		if sections[kind] == nil {
			sections[kind] = &section{routers: map[string]any{}, services: map[string]any{}}
		}
		servers := make([]map[string]string, 0, len(route.Backends))
		for _, backend := range route.Backends {
			if kind == "http" {
				servers = append(servers, map[string]string{"url": "http://" + backend.Address})
			} else {
				servers = append(servers, map[string]string{"address": backend.Address})
			}
		}
		if kind == "http" {
			sections[kind].routers[name] = map[string]any{
				"rule": "Host(`" + route.Domain + "`)", "service": name,
				"entryPoints": []string{p.config.EntryPoint}, "tls": map[string]string{"certResolver": p.config.CertificateResolver},
			}
		} else {
			router := map[string]any{"service": name, "entryPoints": []string{l4EntryPoint(route)}}
			if kind == "tcp" {
				router["rule"] = "HostSNI(`*`)"
			}
			sections[kind].routers[name] = router
		}
		sections[kind].services[name] = map[string]any{"loadBalancer": map[string]any{"servers": servers}}
	}
	result := map[string]any{}
	for kind, cfg := range sections {
		result[kind] = map[string]any{"routers": cfg.routers, "services": cfg.services}
	}
	return json.Marshal(result)
}

func l4EntryPoint(route models.Route) string {
	return fmt.Sprintf("vira-%s-%d", route.Protocol, route.PublicPort)
}

func (p *Controller) verifyTraefik(ctx context.Context, routes []models.Route) error {
	for _, route := range routes {
		if route.PublicPort != 0 {
			if err := p.verifyTraefikL4(ctx, route); err != nil {
				return err
			}
			continue
		}
		if route.Deleting {
			name := "vira-" + route.ID + "@http"
			_, err := p.request(ctx, http.MethodGet, "/api/http/routers/"+url.PathEscape(name), nil, "", nil)
			var statusErr *proxyStatusError
			if !errors.As(err, &statusErr) || statusErr.status != http.StatusNotFound {
				if err != nil {
					return err
				}
				return fmt.Errorf("Traefik still has router %s", name)
			}
			continue
		}
		needsApproval := len(route.Draining) != 0 || len(route.Withdrawals) != 0
		expected := []string{}
		for _, b := range route.Backends {
			expected = append(expected, "http://"+b.Address)
			needsApproval = needsApproval || b.Approve
		}
		if !needsApproval {
			continue
		}
		name := "vira-" + route.ID + "@http"
		var router struct {
			Status      string   `json:"status"`
			Rule        string   `json:"rule"`
			Service     string   `json:"service"`
			EntryPoints []string `json:"entryPoints"`
			TLS         struct {
				CertResolver string `json:"certResolver"`
			} `json:"tls"`
		}
		if _, err := p.request(ctx, http.MethodGet, "/api/http/routers/"+url.PathEscape(name), nil, "", &router); err != nil {
			return err
		}
		if router.Status != "enabled" || router.Rule != "Host(`"+route.Domain+"`)" ||
			(router.Service != name && router.Service != "vira-"+route.ID) || router.TLS.CertResolver != p.config.CertificateResolver ||
			len(router.EntryPoints) != 1 || router.EntryPoints[0] != p.config.EntryPoint {
			return fmt.Errorf("Traefik has not applied router %s (status=%q rule=%q service=%q resolver=%q)", name, router.Status, router.Rule, router.Service, router.TLS.CertResolver)
		}
		var service struct {
			Status       string `json:"status"`
			LoadBalancer struct {
				Servers []struct {
					URL string `json:"url"`
				} `json:"servers"`
			} `json:"loadBalancer"`
		}
		if _, err := p.request(ctx, http.MethodGet, "/api/http/services/"+url.PathEscape(name), nil, "", &service); err != nil {
			return err
		}
		actual := []string{}
		for _, server := range service.LoadBalancer.Servers {
			actual = append(actual, strings.TrimSuffix(server.URL, "/"))
		}
		sort.Strings(actual)
		sort.Strings(expected)
		if service.Status != "enabled" || !reflect.DeepEqual(actual, expected) {
			return fmt.Errorf("Traefik has not applied backends for %s", name)
		}
	}
	return nil
}

func (p *Controller) verifyTraefikL4(ctx context.Context, route models.Route) error {
	if route.Protocol != "tcp" && route.Protocol != "udp" {
		return fmt.Errorf("invalid public transport %q", route.Protocol)
	}
	name := "vira-" + route.ID + "@http"
	base := "/api/" + route.Protocol
	routerPath := base + "/routers/" + url.PathEscape(name)
	if route.Deleting {
		_, err := p.request(ctx, http.MethodGet, routerPath, nil, "", nil)
		var statusErr *proxyStatusError
		if errors.As(err, &statusErr) && statusErr.status == http.StatusNotFound {
			return nil
		}
		if err != nil {
			return err
		}
		return fmt.Errorf("Traefik still has router %s", name)
	}
	entry := l4EntryPoint(route)
	var point struct {
		Address string `json:"address"`
	}
	if _, err := p.request(ctx, http.MethodGet, "/api/entrypoints/"+url.PathEscape(entry), nil, "", &point); err != nil {
		return err
	}
	address, udp := strings.CutSuffix(point.Address, "/udp")
	if !udp {
		address = strings.TrimSuffix(address, "/tcp")
	}
	_, port, err := net.SplitHostPort(address)
	if err != nil || port != fmt.Sprint(route.PublicPort) || udp != (route.Protocol == "udp") {
		return fmt.Errorf("Traefik entry point %s has unexpected address %q", entry, point.Address)
	}
	var router struct {
		Status      string   `json:"status"`
		Rule        string   `json:"rule"`
		Service     string   `json:"service"`
		EntryPoints []string `json:"entryPoints"`
	}
	if _, err := p.request(ctx, http.MethodGet, routerPath, nil, "", &router); err != nil {
		return err
	}
	if router.Status != "enabled" || len(router.EntryPoints) != 1 || router.EntryPoints[0] != entry ||
		(router.Service != name && router.Service != "vira-"+route.ID) ||
		(route.Protocol == "tcp" && router.Rule != "HostSNI(`*`)") {
		return fmt.Errorf("Traefik has not applied router %s", name)
	}
	var service struct {
		Status       string `json:"status"`
		LoadBalancer struct {
			Servers []struct {
				Address string `json:"address"`
			} `json:"servers"`
		} `json:"loadBalancer"`
	}
	if _, err := p.request(ctx, http.MethodGet, base+"/services/"+url.PathEscape(name), nil, "", &service); err != nil {
		return err
	}
	actual, expected := []string{}, []string{}
	for _, server := range service.LoadBalancer.Servers {
		actual = append(actual, server.Address)
	}
	for _, backend := range route.Backends {
		expected = append(expected, backend.Address)
	}
	sort.Strings(actual)
	sort.Strings(expected)
	if service.Status != "enabled" || !reflect.DeepEqual(actual, expected) {
		return fmt.Errorf("Traefik has not applied backends for %s", name)
	}
	return nil
}

func (p *Controller) applyCaddy(ctx context.Context, routes []models.Route) error {
	path := "/id/" + url.PathEscape(p.config.CaddyServerID) + "/routes"
	var existing []json.RawMessage
	etag, err := p.request(ctx, http.MethodGet, path, nil, "", &existing)
	if err != nil {
		return err
	}
	if etag == "" {
		return errors.New("Caddy did not provide an ETag for its route configuration")
	}
	next := make([]json.RawMessage, 0, len(routes)+len(existing))
	owned := make(map[string]bool, len(routes))
	for _, route := range routes {
		owned["vira-"+route.ID] = true
		if route.Deleting {
			continue
		}
		var handler map[string]any
		if len(route.Backends) == 0 {
			handler = map[string]any{"handler": "static_response", "status_code": 503}
		} else {
			upstreams := make([]map[string]string, 0, len(route.Backends))
			for _, backend := range route.Backends {
				upstreams = append(upstreams, map[string]string{"dial": backend.Address})
			}
			handler = map[string]any{"handler": "reverse_proxy", "upstreams": upstreams}
		}
		data, err := json.Marshal(map[string]any{
			"@id": "vira-" + route.ID, "match": []any{map[string]any{"host": []string{route.Domain}}},
			"handle": []any{handler}, "terminal": true,
		})
		if err != nil {
			return err
		}
		next = append(next, data)
	}
	for _, raw := range existing {
		var item struct {
			ID    string `json:"@id"`
			Match []struct {
				Host []string `json:"host"`
			} `json:"match"`
		}
		if err := json.Unmarshal(raw, &item); err != nil {
			return err
		}
		if !owned[item.ID] {
			for _, matcher := range item.Match {
				for _, host := range matcher.Host {
					host = strings.ToLower(host)
					for _, route := range routes {
						if !route.Deleting && (host == route.Domain ||
							strings.HasPrefix(host, "*.") && strings.HasSuffix(route.Domain, host[1:])) {
							return fmt.Errorf("Caddy already has an unmanaged route for domain %s", route.Domain)
						}
					}
				}
			}
			next = append(next, raw)
		}
	}
	body, err := json.Marshal(next)
	if err != nil {
		return err
	}
	_, err = p.request(ctx, http.MethodPatch, path, body, etag, nil)
	return err
}

type proxyStatusError struct {
	method, path, statusText string
	status                   int
}

func (e *proxyStatusError) Error() string {
	return fmt.Sprintf("proxy API %s %s returned %s", e.method, e.path, e.statusText)
}

func (p *Controller) request(ctx context.Context, method, path string, body []byte, etag string, result any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, method, p.config.APIURL+path, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	if p.config.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+p.config.APIToken)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if etag != "" {
		req.Header.Set("If-Match", etag)
	}
	resp, err := p.client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", &proxyStatusError{method: method, path: path, statusText: resp.Status, status: resp.StatusCode}
	}
	if result != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(result); err != nil {
			return "", fmt.Errorf("decode proxy API response: %w", err)
		}
	}
	return resp.Header.Get("ETag"), nil
}
