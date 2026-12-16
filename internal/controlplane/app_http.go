package controlplane

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
)

func (s *Server) listApps(c *gin.Context) {
	apps, err := s.apps.List(c.Request.Context())
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, apps)
}

func (s *Server) getApp(c *gin.Context) {
	app, err := s.apps.Get(c.Request.Context(), c.Param("appID"))
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (s *Server) createApp(c *gin.Context) {
	input, ok := readAppInput(c)
	if !ok {
		return
	}
	app, err := s.apps.Create(c.Request.Context(), input)
	if err != nil {
		apiError(c, err)
		return
	}
	c.Header("Location", "/api/v1/apps/"+app.ID)
	c.JSON(http.StatusCreated, app)
}

func (s *Server) updateApp(c *gin.Context) {
	input, ok := readAppInput(c)
	if !ok {
		return
	}
	app, err := s.apps.Update(c.Request.Context(), c.Param("appID"), input)
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, app)
}

func (s *Server) deleteApp(c *gin.Context) {
	pending, err := s.apps.Delete(c.Request.Context(), c.Param("appID"))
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

func readAppInput(c *gin.Context) (appInput, bool) {
	var input appInput
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		if err = decoder.Decode(new(json.RawMessage)); errors.Is(err, io.EOF) {
			return input, true
		}
	}
	var limit *http.MaxBytesError
	if errors.As(err, &limit) {
		c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 1 MiB"})
	} else {
		c.JSON(http.StatusBadRequest, gin.H{"error": "expected a single application JSON object"})
	}
	return appInput{}, false
}
