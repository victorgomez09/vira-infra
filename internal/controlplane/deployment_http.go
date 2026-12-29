package controlplane

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
	"uuid"

	"github.com/distribution/reference"
	"github.com/gin-gonic/gin"
	"github.com/victorgomez09/vira-infra/internal/controlplane/models"
	"github.com/victorgomez09/vira-infra/internal/controlplane/services"
	"github.com/victorgomez09/vira-infra/internal/controlplane/validation"
	"modernc.org/sqlite"
	sqlitecodes "modernc.org/sqlite/lib"
)

type deploymentManifest struct {
	Source models.AppBuild `json:"source"`
}

func (s *Server) createDeployment(c *gin.Context) {
	var input struct {
		AppID string `json:"app_id"`
		Build bool   `json:"build"`
	}
	decoder := json.NewDecoder(http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&input)
	if err == nil {
		err = decoder.Decode(new(json.RawMessage))
	}
	if err != io.EOF || !validation.Identifier.MatchString(input.AppID) {
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			c.JSON(http.StatusRequestEntityTooLarge, gin.H{"error": "request body exceeds 1 MiB"})
		} else {
			c.JSON(http.StatusBadRequest, gin.H{"error": "expected app_id and optional build boolean"})
		}
		return
	}
	tx, err := s.store.db.BeginTx(c.Request.Context(), nil)
	if err != nil {
		apiError(c, err)
		return
	}
	defer tx.Rollback()
	var raw []byte
	var version uint32
	var automatic, deleting bool
	err = tx.QueryRowContext(c.Request.Context(), `SELECT config,config_version,
		EXISTS(SELECT 1 FROM app_scheduling WHERE app_id=apps.app_id),
		EXISTS(SELECT 1 FROM route_deletions WHERE app_id=apps.app_id)
		FROM apps WHERE app_id=?`, input.AppID).Scan(&raw, &version, &automatic, &deleting)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "application not found"})
		return
	}
	if err != nil {
		apiError(c, err)
		return
	}
	if deleting {
		c.JSON(http.StatusConflict, gin.H{"error": "application is being deleted"})
		return
	}
	var active bool
	if err := tx.QueryRowContext(c.Request.Context(), `SELECT EXISTS(SELECT 1 FROM builds
		WHERE app_id=? AND status IN ('queued','building','published'))`, input.AppID).Scan(&active); err != nil {
		apiError(c, err)
		return
	}
	if active {
		c.JSON(http.StatusConflict, gin.H{"error": "a deployment for this application is already active"})
		return
	}
	var app models.AppConfig
	if err := json.Unmarshal(raw, &app); err != nil {
		apiError(c, err)
		return
	}
	if len(app.MigrationCommand) != 0 && !s.requireNodeTokens {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "migrations require gRPC TLS and individual node tokens"})
		return
	}
	if !automatic {
		var unsupported bool
		if err := tx.QueryRowContext(c.Request.Context(), `SELECT EXISTS(SELECT 1 FROM placements p
			JOIN nodes n ON n.node_id=p.node_id WHERE p.managed_app_id=? AND n.image_pull=0
			UNION ALL SELECT 1 FROM pending_app_replicas p JOIN nodes n ON n.node_id=p.node_id
			WHERE p.app_id=? AND n.image_pull=0)`,
			input.AppID, input.AppID).Scan(&unsupported); err != nil {
			apiError(c, err)
			return
		}
		if unsupported {
			c.JSON(http.StatusConflict, gin.H{"error": "all assigned agents must support image refresh"})
			return
		}
	}
	manifest := deploymentManifest{}
	state, image, registry, artifact := "published", app.Image, "", app.Image
	if !input.Build && app.Build != nil {
		var latest string
		err := tx.QueryRowContext(c.Request.Context(), `SELECT artifact FROM builds
			WHERE app_id=? AND build_requested=1 AND image=? AND published_at IS NOT NULL
			AND artifact IS NOT NULL AND artifact<>''
			ORDER BY published_at DESC,rowid DESC LIMIT 1`, input.AppID, app.Build.Image).Scan(&latest)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			apiError(c, err)
			return
		}
		if err == nil {
			image, artifact = latest, latest
		} else {
			input.Build = true
		}
	}
	if input.Build {
		if !s.requireNodeTokens {
			c.JSON(http.StatusServiceUnavailable, gin.H{"error": "builds require gRPC TLS and individual node tokens"})
			return
		}
		if app.Build == nil || !services.ValidAppBuild(app.Build) || (app.TargetArch != "amd64" && app.TargetArch != "arm64") {
			c.JSON(http.StatusBadRequest, gin.H{"error": "application requires build configuration and target_arch"})
			return
		}
		manifest.Source = *app.Build
		named, err := reference.ParseNormalizedNamed(app.Build.Image)
		if err != nil {
			apiError(c, err)
			return
		}
		state, image, registry, artifact = "queued", app.Build.Image, reference.Domain(named), ""
	} else if image == "" {
		c.JSON(http.StatusConflict, gin.H{"error": "application has no image to deploy"})
		return
	}
	data, err := json.Marshal(manifest)
	if err != nil {
		apiError(c, err)
		return
	}
	id := uuid.New().String()
	_, err = tx.ExecContext(c.Request.Context(), `INSERT INTO builds
		(build_id,slug,manifest,repository,revision,image,registry,arch,status,app_id,expected_version,created_at,artifact,build_requested)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		id, app.Slug, data, manifest.Source.Repository, manifest.Source.Revision, image, registry,
		app.TargetArch, state, input.AppID, version, time.Now().UnixMilli(), artifact, input.Build)
	if err != nil {
		var dbErr *sqlite.Error
		if errors.As(err, &dbErr) && dbErr.Code() == sqlitecodes.SQLITE_CONSTRAINT_UNIQUE {
			c.JSON(http.StatusConflict, gin.H{"error": "a deployment for this application is already active"})
		} else {
			apiError(c, err)
		}
		return
	}
	if err := tx.Commit(); err != nil {
		apiError(c, err)
		return
	}
	if state == "published" {
		s.notifyDeployments()
	}
	c.Header("Location", fmt.Sprintf("/api/v1/deployments/%s", id))
	c.JSON(http.StatusAccepted, gin.H{"id": id, "app_id": input.AppID, "status": state})
}

func (s *Server) getDeployment(c *gin.Context) {
	var state, image string
	var failure, appID sql.NullString
	var build bool
	err := s.store.db.QueryRowContext(c.Request.Context(),
		`SELECT status,COALESCE(artifact,''),error,app_id,build_requested FROM builds WHERE build_id=?`, c.Param("buildID")).
		Scan(&state, &image, &failure, &appID, &build)
	if errors.Is(err, sql.ErrNoRows) {
		c.JSON(http.StatusNotFound, gin.H{"error": "deployment not found"})
		return
	}
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"id": c.Param("buildID"), "status": state, "image": image,
		"error": failure.String, "app_id": appID.String, "build": build})
}

func (s *Server) listDeployments(c *gin.Context) {
	appID := c.Query("app_id")
	if !validation.Identifier.MatchString(appID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "app_id is required"})
		return
	}
	limit, offset, ok := pagination(c)
	if !ok {
		return
	}
	rows, err := s.store.db.QueryContext(c.Request.Context(), `SELECT build_id,status,COALESCE(artifact,''),COALESCE(error,''),build_requested,created_at,published_at
		FROM builds WHERE app_id=? ORDER BY created_at DESC,build_id DESC LIMIT ? OFFSET ?`, appID, limit, offset)
	if err != nil {
		apiError(c, err)
		return
	}
	defer rows.Close()
	items := []gin.H{}
	for rows.Next() {
		var id, state, image, failure string
		var build bool
		var created int64
		var published sql.NullInt64
		if err := rows.Scan(&id, &state, &image, &failure, &build, &created, &published); err != nil {
			apiError(c, err)
			return
		}
		item := gin.H{"id": id, "app_id": appID, "status": state, "image": image,
			"error": failure, "build": build, "created_at": time.UnixMilli(created).UTC()}
		if published.Valid {
			item["published_at"] = time.UnixMilli(published.Int64).UTC()
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "limit": limit, "offset": offset})
}
