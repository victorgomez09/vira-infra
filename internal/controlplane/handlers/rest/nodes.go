package rest

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"

	"github.com/gin-gonic/gin"
	pb "github.com/victorgomez09/vira-infra/pkg/pb/cluster/v1"
	"google.golang.org/protobuf/encoding/protojson"
)

func (a API) listNodes(c *gin.Context) {
	nodes, err := a.Nodes.List(c.Request.Context())
	if err != nil {
		apiError(c, err)
		return
	}
	c.JSON(http.StatusOK, nodes)
}

func (a API) getPlacements(c *gin.Context) {
	update, err := a.Placements.Observed(c.Request.Context(), c.Param("nodeID"))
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

func (a API) putPlacements(c *gin.Context) {
	body, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, maxBodySize))
	if err != nil {
		rejectBody(c, err, "request body exceeds 1 MiB", "could not read request body")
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

	revision, err := a.Placements.Replace(c.Request.Context(), c.Param("nodeID"), update.Placements)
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
