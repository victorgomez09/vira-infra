package rest

import (
	"errors"
	"log"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
)

var errorStatuses = []struct {
	err    error
	status int
}{
	{services.ErrInvalidPlacements, http.StatusBadRequest},
	{models.ErrNodeNotFound, http.StatusNotFound},
	{models.ErrAppNotFound, http.StatusNotFound},
	{models.ErrDeploymentNotFound, http.StatusNotFound},
	{models.ErrJobNotFound, http.StatusNotFound},
	{models.ErrCronNotFound, http.StatusNotFound},
	{models.ErrPlacementTaken, http.StatusConflict},
	{models.ErrDeploymentActive, http.StatusConflict},
	{models.ErrSecretsUnavailable, http.StatusServiceUnavailable},
}

// Errors whose message may carry details about the offending input.
var detailedErrorStatuses = []struct {
	err    error
	status int
}{
	{models.ErrInvalidApp, http.StatusBadRequest},
	{models.ErrInvalidSecret, http.StatusBadRequest},
	{models.ErrReplicaNode, http.StatusBadRequest},
	{models.ErrSlugTaken, http.StatusConflict},
	{models.ErrAppVersionConflict, http.StatusConflict},
	{models.ErrInternalNameTaken, http.StatusConflict},
	{models.ErrDomainTaken, http.StatusConflict},
	{models.ErrPublicPortTaken, http.StatusConflict},
	{models.ErrTransportChange, http.StatusConflict},
	{models.ErrL4Node, http.StatusConflict},
	{models.ErrRouteNode, http.StatusConflict},
	{models.ErrRouteChange, http.StatusConflict},
	{models.ErrAppDeleting, http.StatusConflict},
	{models.ErrAppMigrationActive, http.StatusConflict},
	{models.ErrSecretNode, http.StatusConflict},
	{models.ErrSchedulingMode, http.StatusConflict},
}

var kindStatuses = map[models.ErrorKind]int{
	models.KindInvalid:     http.StatusBadRequest,
	models.KindNotFound:    http.StatusNotFound,
	models.KindConflict:    http.StatusConflict,
	models.KindUnavailable: http.StatusServiceUnavailable,
}

func apiError(c *gin.Context, err error) {
	if rule, ok := errors.AsType[*models.Error](err); ok {
		if status, ok := kindStatuses[rule.Kind]; ok {
			c.JSON(status, gin.H{"error": rule.Message})
			return
		}
	}
	for _, known := range errorStatuses {
		if errors.Is(err, known.err) {
			c.JSON(known.status, gin.H{"error": known.err.Error()})
			return
		}
	}
	for _, known := range detailedErrorStatuses {
		if errors.Is(err, known.err) {
			c.JSON(known.status, gin.H{"error": err.Error()})
			return
		}
	}
	log.Printf("%s %s: %v", c.Request.Method, c.FullPath(), err)
	c.JSON(http.StatusInternalServerError, gin.H{"error": "storage operation failed"})
}
