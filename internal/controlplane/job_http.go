package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
	"uuid"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/repository"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func (s *Server) createJobRun(c *gin.Context) {
	if !s.requireNodeTokens {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "jobs require gRPC TLS and individual node tokens"})
		return
	}
	var input struct {
		models.JobSpec
		Secrets []models.SecretInput `json:"secrets"`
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
			c.JSON(http.StatusBadRequest, gin.H{"error": "expected a single job JSON object"})
		}
		return
	}
	defer func() {
		for i := range input.Secrets {
			clear(input.Secrets[i].Content)
		}
	}()
	if !services.ValidJobSpec(input.JobSpec) || !services.ValidJobSecretMounts(input.Volumes, input.Secrets) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job specification"})
		return
	}
	id := uuid.New().String()
	owner := "job:" + id
	sealed, err := s.secrets.Seal(owner, input.Secrets)
	if err != nil {
		apiError(c, err)
		return
	}
	run := models.JobRun{ID: id, Kind: "job", SecretOwner: owner, Spec: input.JobSpec}
	if err := s.store.EnqueueJob(c.Request.Context(), run, sealed, time.Now()); err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/job-runs/"+id)
	c.JSON(http.StatusAccepted, gin.H{"run_id": id, "status": "queued"})
}

func (s *Server) getJobRun(c *gin.Context) {
	run, err := s.store.GetJob(c.Request.Context(), c.Param("runID"))
	if errors.Is(err, repository.ErrJobNotFound) {
		c.JSON(http.StatusNotFound, gin.H{"error": "job run not found"})
		return
	}
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, run)
}

func (s *Server) resolveJobRun(c *gin.Context) {
	var input struct {
		ExitCode    *int   `json:"exit_code"`
		Explanation string `json:"explanation"`
		Confirmed   bool   `json:"confirmed"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 4096))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
	}
	if err != io.EOF || input.ExitCode == nil || !input.Confirmed ||
		strings.TrimSpace(input.Explanation) == "" || len(input.Explanation) > 1024 {
		var limit *http.MaxBytesError
		if errors.As(err, &limit) {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 4 KiB"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "exit_code, explanation and confirmed=true are required"})
		}
		return
	}
	id := c.Param("runID")
	if _, err := s.store.GetJob(c.Request.Context(), id); err != nil {
		if errors.Is(err, repository.ErrJobNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "job run not found"})
		} else {
			apiError(c, err)
		}
		return
	}
	if err := s.store.ResolveJob(c.Request.Context(), id, *input.ExitCode, input.Explanation, time.Now()); err != nil {
		if errors.Is(err, repository.ErrJobTransition) {
			c.JSON(http.StatusConflict, gin.H{"error": "only an uncertain run or a failed migration confirmed successful can be resolved"})
		} else {
			apiError(c, err)
		}
		return
	}
	s.getJobRun(c)
}
