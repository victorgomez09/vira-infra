package controlplane

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func (s *Server) Router() http.Handler {
	router := gin.New()
	router.Use(gin.Recovery())
	router.GET("/healthz", func(c *gin.Context) {
		if err := s.state.nodes.CheckHealth(c.Request.Context()); err != nil {
			log.Printf("SQLite health check: %v", err)
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "storage unavailable"})
			return
		}
		c.Status(http.StatusNoContent)
	})
	if s.proxy != nil && s.proxy.config.Provider == "traefik" {
		router.GET("/internal/traefik", gin.WrapF(s.proxy.TraefikHandler))
	}
	api := router.Group("/api/v1", s.authorize)
	api.GET("/nodes", s.listNodes)
	api.GET("/nodes/:nodeID/placements", s.getPlacements)
	api.PUT("/nodes/:nodeID/placements", s.putPlacements)
	api.GET("/apps", s.listApps)
	api.POST("/apps", s.createApp)
	api.POST("/deployments", s.createDeployment)
	api.GET("/deployments", s.listDeployments)
	api.GET("/deployments/:buildID", s.getDeployment)
	api.POST("/job-runs", s.createJobRun)
	api.GET("/job-runs", s.listJobRuns)
	api.GET("/job-runs/:runID", s.getJobRun)
	api.POST("/job-runs/:runID/resolve", s.resolveJobRun)
	api.POST("/cron-jobs", s.createCronJob)
	api.GET("/cron-jobs", s.listCronJobs)
	api.GET("/cron-jobs/:cronID", s.getCronJob)
	api.DELETE("/cron-jobs/:cronID", s.deleteCronJob)
	api.GET("/apps/:appID", s.getApp)
	api.PUT("/apps/:appID", s.updateApp)
	api.DELETE("/apps/:appID", s.deleteApp)
	return router
}

func (s *Server) authorize(c *gin.Context) {
	token, ok := strings.CutPrefix(c.GetHeader("Authorization"), "Bearer ")
	if !ok || !validation.MatchesToken(token, s.apiToken) {
		c.Header("WWW-Authenticate", "Bearer")
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "invalid API token"})
		return
	}
	c.Next()
}

func (s *Server) listNodes(c *gin.Context) {
	nodes, err := s.state.nodes.List(c.Request.Context())
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, nodes)
}

func (s *Server) getPlacements(c *gin.Context) {
	update, err := s.state.placements.Observed(c.Request.Context(), c.Param("nodeID"))
	if err != nil {
		apiError(c, err)
		return
	}
	data, err := (protojson.MarshalOptions{UseProtoNames: true, EmitDefaultValues: true}).Marshal(update)
	if err != nil {
		apiError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", data)
}

func (s *Server) putPlacements(c *gin.Context) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	if err != nil {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 1 MiB"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "could not read request body"})
		}
		return
	}
	var envelope struct {
		Placements json.RawMessage `json:"placements"`
	}
	update := &pb.DesiredStateUpdate{}
	if err := json.Unmarshal(body, &envelope); err != nil ||
		!bytes.HasPrefix(bytes.TrimSpace(envelope.Placements), []byte("[")) ||
		protojson.Unmarshal(body, update) != nil || update.Revision != 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "expected a placements array without a revision"})
		return
	}

	revision, err := s.state.placements.Replace(c.Request.Context(), c.Param("nodeID"), update.Placements)
	if err != nil {
		apiError(c, err)
		return
	}
	data, err := protojson.Marshal(&pb.DesiredStateUpdate{Revision: revision})
	if err != nil {
		apiError(c, err)
		return
	}
	c.Data(http.StatusOK, "application/json", data)
}

func apiError(c *gin.Context, err error) {
	switch {
	case errors.Is(err, errInvalidPlacements):
		c.JSON(http.StatusBadRequest, gin.H{"error": errInvalidPlacements.Error()})
	case errors.Is(err, errNodeNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": errNodeNotFound.Error()})
	case errors.Is(err, errPlacementTaken):
		c.JSON(http.StatusConflict, gin.H{"error": errPlacementTaken.Error()})
	case errors.Is(err, errInvalidApp), errors.Is(err, errInvalidSecret), errors.Is(err, errReplicaNode):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	case errors.Is(err, errAppNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": errAppNotFound.Error()})
	case errors.Is(err, errSlugTaken), errors.Is(err, models.ErrAppVersionConflict), errors.Is(err, models.ErrInternalNameTaken), errors.Is(err, errDomainTaken), errors.Is(err, models.ErrPublicPortTaken), errors.Is(err, models.ErrTransportChange), errors.Is(err, models.ErrL4Node), errors.Is(err, errRouteNode), errors.Is(err, errRouteChange), errors.Is(err, errAppDeleting), errors.Is(err, models.ErrAppMigrationActive), errors.Is(err, errSecretNode), errors.Is(err, errSchedulingMode):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, errSecretsUnavailable):
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": errSecretsUnavailable.Error()})
	default:
		log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "storage operation failed"})
	}
}
