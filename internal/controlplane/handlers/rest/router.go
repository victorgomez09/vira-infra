// Package rest is the HTTP adapter of the control plane: it decodes requests,
// calls the services and translates their results and errors into responses.
package rest

import (
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

type API struct {
	Nodes       services.Nodes
	Placements  services.Placements
	Apps        services.AppCatalog
	Deployments *services.Deployments
	Jobs        services.JobRuns
	Token       [32]byte
	// Traefik serves the dynamic proxy configuration; nil disables the endpoint.
	Traefik http.HandlerFunc
}

// Router serves the token-authenticated public API.
func (a API) Router() http.Handler {
	router := gin.New()
	router.Use(gin.Recovery())
	router.GET("/healthz", a.health)
	if a.Traefik != nil {
		router.GET("/internal/traefik", gin.WrapF(a.Traefik))
	}
	api := router.Group("/api/v1", a.authorize)
	api.GET("/nodes", a.listNodes)
	api.GET("/nodes/:nodeID/placements", a.getPlacements)
	api.PUT("/nodes/:nodeID/placements", a.putPlacements)
	api.GET("/apps", a.listApps)
	api.POST("/apps", a.createApp)
	api.POST("/deployments", a.createDeployment)
	api.GET("/deployments", a.listDeployments)
	api.GET("/deployments/:buildID", a.getDeployment)
	api.POST("/job-runs", a.createJobRun)
	api.GET("/job-runs", a.listJobRuns)
	api.GET("/job-runs/:runID", a.getJobRun)
	api.POST("/job-runs/:runID/resolve", a.resolveJobRun)
	api.POST("/cron-jobs", a.createCronJob)
	api.GET("/cron-jobs", a.listCronJobs)
	api.GET("/cron-jobs/:cronID", a.getCronJob)
	api.DELETE("/cron-jobs/:cronID", a.deleteCronJob)
	api.GET("/apps/:appID", a.getApp)
	api.PUT("/apps/:appID", a.updateApp)
	api.DELETE("/apps/:appID", a.deleteApp)
	return router
}

func (a API) health(c *gin.Context) {
	if err := a.Nodes.CheckHealth(c.Request.Context()); err != nil {
		log.Printf("SQLite health check: %v", err)
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "storage unavailable"})
		return
	}
	c.Status(http.StatusNoContent)
}

func (a API) authorize(c *gin.Context) {
	token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok || !validation.MatchesToken(token, a.Token) {
		c.Header("WWW-Authenticate", "Bearer")
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid API token"})
		return
	}
	c.Next()
}
