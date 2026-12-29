package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log"
	"mime"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/sshprobe"
	"github.com/victorgomez09/vira-infra/web"
)

type dashboard struct {
	store  *Store
	mu     sync.Mutex
	logins []time.Time
	hashes chan struct{}
	probes chan struct{}
}

func (s *Server) DashboardRouter(store *Store) http.Handler {
	d := &dashboard{store: store, hashes: make(chan struct{}, 2), probes: make(chan struct{}, 1)}
	r := gin.New()
	r.Use(gin.Recovery(), d.localOnly)
	r.GET("/api/setup", d.setupStatus)
	r.POST("/api/setup", d.registerInitialAdmin)
	r.POST("/api/login", d.login)
	r.POST("/api/logout", d.authorize, d.logout)
	r.GET("/api/session", d.authorize, d.session)
	api := r.Group("/api", d.authorize)
	api.POST("/users", d.admin, d.createUser)
	api.GET("/nodes", s.listNodes)
	api.GET("/nodes/:nodeID/placements", s.getPlacements)
	api.POST("/nodes/ssh-probe", d.admin, s.probeNodeSSH(d))
	api.GET("/apps", s.listApps)
	api.GET("/apps/:appID", s.getApp)
	api.POST("/apps", d.admin, s.createApp)
	api.PUT("/apps/:appID", d.admin, s.updateApp)
	api.DELETE("/apps/:appID", d.admin, s.deleteApp)
	assets, err := fs.Sub(web.Assets, "dist")
	if err != nil {
		panic(err)
	}
	r.NoRoute(gin.WrapH(http.FileServer(http.FS(assets))))
	return r
}

func (d *dashboard) setupStatus(c *gin.Context) {
	required, err := d.store.dashboardSetupRequired(c.Request.Context())
	if err != nil {
		log.Printf("dashboard setup status: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "setup status unavailable"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"required": required})
}

func (d *dashboard) registerInitialAdmin(c *gin.Context) {
	d.registerUser(c, true)
}

func (d *dashboard) createUser(c *gin.Context) {
	d.registerUser(c, false)
}

func (d *dashboard) registerUser(c *gin.Context, initial bool) {
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "expected JSON"})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		!dashboardUsername.MatchString(body.Username) || len(body.Password) < 12 || len(body.Password) > 1024 ||
		(initial && body.Role != "") || (!initial && body.Role != "admin" && body.Role != "viewer") {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid user registration"})
		return
	}
	if initial {
		body.Role = "admin"
	}
	select {
	case d.hashes <- struct{}{}:
		defer func() { <-d.hashes }()
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "registration busy, try again"})
		return
	}
	err = d.store.createDashboardUser(c.Request.Context(), body.Username, body.Role, []byte(body.Password), initial)
	switch {
	case errors.Is(err, errDashboardSetupComplete):
		c.JSON(http.StatusConflict, gin.H{"error": "dashboard setup already complete"})
	case errors.Is(err, errDashboardUserExists):
		c.JSON(http.StatusConflict, gin.H{"error": "dashboard user already exists"})
	case err != nil:
		log.Printf("dashboard registration: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "registration unavailable"})
	default:
		c.JSON(http.StatusCreated, gin.H{"username": body.Username, "role": body.Role})
	}
}

func (s *Server) probeNodeSSH(d *dashboard) gin.HandlerFunc {
	return func(c *gin.Context) {
		var target sshprobe.Target
		decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&target); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid SSH probe request"})
			return
		}
		select {
		case d.probes <- struct{}{}:
			defer func() { <-d.probes }()
		default:
			c.JSON(http.StatusTooManyRequests, gin.H{"error": "SSH probe already running"})
			return
		}
		result, err := sshprobe.Probe(c.Request.Context(), s.sshProbe, target)
		switch {
		case errors.Is(err, sshprobe.ErrInvalidTarget):
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		case errors.Is(err, sshprobe.ErrNotConfigured):
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": err.Error()})
		case err != nil:
			log.Printf("SSH probe failed for %q: %v", target.Host, err)
			c.JSON(http.StatusBadGateway, gin.H{"error": "SSH probe failed; check the control plane logs"})
		default:
			c.JSON(http.StatusOK, result)
		}
	}
}

func (d *dashboard) localOnly(c *gin.Context) {
	remote, _, err := net.SplitHostPort(c.Request.RemoteAddr)
	ip, parseErr := netip.ParseAddr(remote)
	host, _, hostErr := net.SplitHostPort(c.Request.Host)
	if hostErr != nil {
		host = c.Request.Host
	}
	hostIP, hostIPErr := netip.ParseAddr(strings.Trim(host, "[]"))
	if err != nil || parseErr != nil || !ip.IsLoopback() ||
		!(strings.EqualFold(host, "localhost") || (hostIPErr == nil && hostIP.IsLoopback())) {
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'none'")
	if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
		origin, err := url.Parse(c.GetHeader("Origin"))
		if err != nil || origin.Scheme != "http" || origin.Host != c.Request.Host || origin.User != nil || origin.Path != "" || origin.RawQuery != "" || origin.Fragment != "" {
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "invalid origin"})
			return
		}
	}
	c.Next()
}

func (d *dashboard) login(c *gin.Context) {
	d.mu.Lock()
	now := time.Now()
	recent := d.logins[:0]
	for _, entry := range d.logins {
		if now.Sub(entry) < time.Minute {
			recent = append(recent, entry)
		}
	}
	d.logins = recent
	if len(d.logins) >= 10 {
		d.mu.Unlock()
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "too many login attempts"})
		return
	}
	d.logins = append(d.logins, now)
	d.mu.Unlock()
	mediaType, _, err := mime.ParseMediaType(c.GetHeader("Content-Type"))
	if err != nil || mediaType != "application/json" {
		c.JSON(http.StatusUnsupportedMediaType, gin.H{"error": "expected JSON"})
		return
	}
	var body struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil || decoder.Decode(new(json.RawMessage)) != io.EOF ||
		!dashboardUsername.MatchString(body.Username) || len(body.Password) > 1024 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid login request"})
		return
	}
	select {
	case d.hashes <- struct{}{}:
		defer func() { <-d.hashes }()
	default:
		c.JSON(http.StatusTooManyRequests, gin.H{"error": "login busy, try again"})
		return
	}
	token, role, err := d.store.dashboardLogin(c.Request.Context(), body.Username, []byte(body.Password))
	if errors.Is(err, errDashboardCredentials) {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "invalid username or password"})
		return
	}
	if err != nil {
		log.Printf("dashboard login: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "login unavailable"})
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: "vira_session", Value: token, Path: "/", HttpOnly: true,
		SameSite: http.SameSiteStrictMode, MaxAge: int(dashboardSessionLifetime.Seconds())})
	c.JSON(http.StatusOK, gin.H{"username": body.Username, "role": role})
}

func (d *dashboard) authorize(c *gin.Context) {
	cookie, err := c.Request.Cookie("vira_session")
	if err != nil {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	username, role, err := d.store.dashboardSession(c.Request.Context(), cookie.Value)
	if errors.Is(err, errDashboardCredentials) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "authentication required"})
		return
	}
	if err != nil {
		log.Printf("dashboard session: %v", err)
		c.AbortWithStatusJSON(http.StatusInternalServerError, gin.H{"error": "session unavailable"})
		return
	}
	c.Set("dashboard.username", username)
	c.Set("dashboard.role", role)
	c.Next()
}

func (d *dashboard) admin(c *gin.Context) {
	if c.GetString("dashboard.role") != "admin" {
		c.AbortWithStatusJSON(http.StatusForbidden, gin.H{"error": "administrator required"})
		return
	}
	c.Next()
}

func (d *dashboard) session(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"username": c.GetString("dashboard.username"), "role": c.GetString("dashboard.role")})
}

func (d *dashboard) logout(c *gin.Context) {
	cookie, _ := c.Request.Cookie("vira_session")
	if err := d.store.dashboardLogout(c.Request.Context(), cookie.Value); err != nil {
		log.Printf("dashboard logout: %v", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "logout unavailable"})
		return
	}
	http.SetCookie(c.Writer, &http.Cookie{Name: "vira_session", Path: "/", HttpOnly: true, SameSite: http.SameSiteStrictMode, MaxAge: -1})
	c.Status(http.StatusNoContent)
}
