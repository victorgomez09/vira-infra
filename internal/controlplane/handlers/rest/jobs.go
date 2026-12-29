package rest

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func (a API) createJobRun(c *gin.Context) {
	if err := a.Jobs.CheckJobs(); err != nil {
		apiError(c, err)
		return
	}
	var input services.JobRequest
	err := decodeJSON(c, maxBodySize, &input)
	defer clearSecrets(input.Secrets)
	if err != nil {
		rejectBody(c, err, "request body exceeds 1 MiB", "expected a single job JSON object")
		return
	}
	id, err := a.Jobs.Enqueue(c.Request.Context(), input)
	if err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/job-runs/"+id)
	c.JSON(http.StatusAccepted, gin.H{"run_id": id, "status": "queued"})
}

func (a API) getJobRun(c *gin.Context) {
	run, err := a.Jobs.Get(c.Request.Context(), c.Param("runID"))
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, run)
}

func (a API) listJobRuns(c *gin.Context) {
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	runs, err := a.Jobs.List(c.Request.Context(), c.Query("cron_id"), limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": runs, "limit": limit, "offset": offset})
}

func (a API) resolveJobRun(c *gin.Context) {
	var input struct {
		ExitCode    *int   `json:"exit_code"`
		Explanation string `json:"explanation"`
		Confirmed   bool   `json:"confirmed"`
	}
	const invalid = "exit_code, explanation and confirmed=true are required"
	if err := decodeJSON(c, 4096, &input); err != nil {
		rejectBody(c, err, "request body exceeds 4 KiB", invalid)
		return
	}
	if input.ExitCode == nil || !input.Confirmed || !services.ValidResolution(input.Explanation) {
		c.JSON(http.StatusBadRequest, gin.H{"error": invalid})
		return
	}
	run, err := a.Jobs.Resolve(c.Request.Context(), c.Param("runID"), *input.ExitCode, input.Explanation)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, run)
}

func (a API) createCronJob(c *gin.Context) {
	if err := a.Jobs.CheckCron(); err != nil {
		apiError(c, err)
		return
	}
	var input struct {
		models.JobSpec
		Schedule string               `json:"schedule"`
		Secrets  []models.SecretInput `json:"secrets"`
	}
	err := decodeJSON(c, maxBodySize, &input)
	defer clearSecrets(input.Secrets)
	if err != nil {
		rejectBody(c, err, "request body exceeds 1 MiB", "expected a single cron job JSON object")
		return
	}
	job, err := a.Jobs.CreateCron(c.Request.Context(), input.Schedule,
		services.JobRequest{JobSpec: input.JobSpec, Secrets: input.Secrets})
	if err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/cron-jobs/"+job.ID)
	c.JSON(http.StatusCreated, job)
}

func (a API) getCronJob(c *gin.Context) {
	job, err := a.Jobs.Cron(c.Request.Context(), c.Param("cronID"))
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, job)
}

func (a API) listCronJobs(c *gin.Context) {
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	jobs, err := a.Jobs.ListCron(c.Request.Context(), limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": jobs, "limit": limit, "offset": offset})
}

func (a API) deleteCronJob(c *gin.Context) {
	if err := a.Jobs.DeleteCron(c.Request.Context(), c.Param("cronID")); err != nil {
		apiError(c, err)
		return
	}
	c.Status(http.StatusNoContent)
}

func clearSecrets(secrets []models.SecretInput) {
	for i := range secrets {
		clear(secrets[i].Content)
	}
}
