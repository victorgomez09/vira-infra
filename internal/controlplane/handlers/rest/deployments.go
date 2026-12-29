package rest

import (
	"fmt"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
)

func (a API) createDeployment(c *gin.Context) {
	var input struct {
		AppID string `json:"app_id"`
		Build bool   `json:"build"`
	}
	const invalid = "expected app_id and optional build boolean"
	if err := decodeJSON(c, maxBodySize, &input); err != nil {
		rejectBody(c, err, "request body exceeds 1 MiB", invalid)
		return
	}
	if !validation.Identifier.MatchString(input.AppID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": invalid})
		return
	}
	deployment, err := a.Deployments.Request(c.Request.Context(), input.AppID, input.Build)
	if err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", fmt.Sprintf("/api/v1/deployments/%s", deployment.ID))
	c.JSON(http.StatusAccepted, gin.H{"id": deployment.ID, "app_id": deployment.AppID, "status": deployment.Status})
}

func (a API) getDeployment(c *gin.Context) {
	deployment, err := a.Deployments.Get(c.Request.Context(), c.Param("buildID"))
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": deployment.ID, "status": deployment.Status, "image": deployment.Image,
		"error": deployment.Error, "app_id": deployment.AppID, "build": deployment.Build})
}

func (a API) listDeployments(c *gin.Context) {
	appID := c.Query("app_id")
	if !validation.Identifier.MatchString(appID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "app_id is required"})
		return
	}
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	deployments, err := a.Deployments.List(c.Request.Context(), appID, limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	items := []gin.H{}
	for _, d := range deployments {
		item := gin.H{"id": d.ID, "app_id": appID, "status": d.Status, "image": d.Image,
			"error": d.Error, "build": d.Build, "created_at": d.CreatedAt}
		if d.PublishedAt != nil {
			item["published_at"] = *d.PublishedAt
		}
		items = append(items, item)
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "limit": limit, "offset": offset})
}
