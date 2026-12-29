package rest

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

func (a API) listApps(c *gin.Context) {
	apps, err := a.Apps.List(c.Request.Context())
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, apps)
}

func (a API) getApp(c *gin.Context) {
	app, err := a.Apps.Get(c.Request.Context(), c.Param("appID"))
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (a API) createApp(c *gin.Context) {
	input, ok := readAppInput(c)
	if !ok {
		return
	}
	app, err := a.Apps.Register(c.Request.Context(), input)
	if err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/apps/"+app.ID)
	c.JSON(http.StatusCreated, app)
}

func (a API) updateApp(c *gin.Context) {
	input, ok := readAppInput(c)
	if !ok {
		return
	}
	app, err := a.Apps.Reconfigure(c.Request.Context(), c.Param("appID"), input)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (a API) deleteApp(c *gin.Context) {
	pending, err := a.Apps.Delete(c.Request.Context(), c.Param("appID"))
	if err != nil {
		apiError(c, err)
		return
	}
	if pending {
		c.Status(http.StatusAccepted)
		return
	}
	c.Status(http.StatusNoContent)
}

func readAppInput(c *gin.Context) (services.AppInput, bool) {
	var input services.AppInput
	if err := decodeJSON(c, maxBodySize, &input); err != nil {
		rejectBody(c, err, "request body exceeds 1 MiB", "expected a single application JSON object")
		return services.AppInput{}, false
	}
	return input, true
}
