// Package websitestarter owns the versioned, clean web-template starter.
// It contains no source-tenant data, account credentials or provider claims.
package websitestarter

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"strings"
	"time"
)

//go:embed template.json
var templateJSON string

type Bundle struct {
	Containers []models.ContainerModel `json:"containers"`
	Records    map[string][]bson.M     `json:"records"`
}

func Build(project models.Project) (Bundle, error) {
	var bundle Bundle
	if project.ID.IsZero() || project.TenantID.IsZero() || project.Slug == "" || strings.TrimSpace(project.Name) == "" {
		return bundle, fmt.Errorf("website starter requires an owned project")
	}
	encode := func(s string) string { b, _ := json.Marshal(s); return string(b) }
	raw := strings.NewReplacer(`"__PROJECT_SLUG__"`, encode(project.Slug), `"__SITE_NAME__"`, encode(project.Name), `"__CREATED_AT__"`, encode(time.Now().UTC().Format(time.RFC3339))).Replace(templateJSON)
	if err := json.Unmarshal([]byte(raw), &bundle); err != nil {
		return bundle, err
	}
	for i := range bundle.Containers {
		c := &bundle.Containers[i]
		c.ID = primitive.NewObjectID()
		c.TenantID = &project.TenantID
		c.ProjectID = &project.ID
		c.CollectionName = utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), c.SchemaName)
	}
	for _, container := range bundle.Containers {
		for _, record := range bundle.Records[container.SchemaName] {
			if err := utils.ValidateContainerModel(map[string]interface{}(record), container); err != nil {
				return Bundle{}, fmt.Errorf("invalid %s starter record: %w", container.SchemaName, err)
			}
		}
	}

	return bundle, nil
}
