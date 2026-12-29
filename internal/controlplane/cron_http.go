package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func pagination(c *gin.Context) (int, int, bool) {
	limit, offset := 50, 0
	var err error
	if value := c.Query("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be between 1 and 100"})
			return 0, 0, false
		}
	}
	if value := c.Query("offset"); value != "" {
		offset, err = strconv.Atoi(value)
		if err != nil || offset < 0 || offset > 1000000 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "invalid offset"})
			return 0, 0, false
		}
	}
	return limit, offset, true
}

func (s *Server) createCronJob(c *gin.Context) {
	if !s.requireNodeTokens {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "cron jobs require gRPC TLS and individual node tokens"})
		return
	}
	var input struct {
		models.JobSpec
		Schedule string               `json:"schedule"`
		Secrets  []models.SecretInput `json:"secrets"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
	}
	if err != io.EOF {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 1 MiB"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "expected a single cron job JSON object"})
		}
		return
	}
	defer func() {
		for i := range input.Secrets {
			clear(input.Secrets[i].Content)
		}
	}()
	schedule, err := services.ParseCron(input.Schedule)
	now := time.Now().UTC()
	if err != nil || !services.ValidJobSpec(input.JobSpec) || !services.ValidJobSecretMounts(input.Volumes, input.Secrets) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid cron schedule or job specification"})
		return
	}
	next := schedule.Next(now)
	if next.IsZero() {
		c.JSON(http.StatusBadRequest, gin.H{"error": "cron schedule has no future occurrence"})
		return
	}
	id := uuid.New().String()
	sealed, err := s.secrets.Seal("cron:"+id, input.Secrets)
	if err != nil {
		apiError(c, err)
		return
	}
	job := models.CronJob{ID: id, Schedule: input.Schedule, Spec: input.JobSpec, NextAt: next, CreatedAt: now}
	if err := s.store.CreateCron(c.Request.Context(), job, sealed); err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/cron-jobs/"+id)
	job, err = s.store.GetCron(c.Request.Context(), id)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusCreated, job)
}

func (s *Server) getCronJob(c *gin.Context) {
	job, err := s.store.GetCron(c.Request.Context(), c.Param("cronID"))
	if errors.Is(err, repository.ErrCronNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "cron job not found"})
		return
	}
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, job)
}

func (s *Server) listCronJobs(c *gin.Context) {
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	jobs, err := s.store.ListCron(c.Request.Context(), limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": jobs, "limit": limit, "offset": offset})
}

func (s *Server) deleteCronJob(c *gin.Context) {
	err := s.store.DeleteCron(c.Request.Context(), c.Param("cronID"))
	if errors.Is(err, repository.ErrCronNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "cron job not found"})
		return
	}
	if err != nil {
		apiError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func (s *Server) listJobRuns(c *gin.Context) {
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	runs, err := s.store.ListJobRuns(c.Request.Context(), c.Query("cron_id"), limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": runs, "limit": limit, "offset": offset})
}
