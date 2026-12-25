package domainmigration

import (
	"context"
	"fmt"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"strings"
)

func legacyOutboxBelongsToAuthority(event models.DynamicOutboxEvent, authority models.DomainAuthority) bool {
	tenant, _ := primitive.ObjectIDFromHex(event.TenantID)
	project, _ := primitive.ObjectIDFromHex(event.ProjectID)
	for _, source := range authority.Sources {
		if source.TenantID != tenant || source.ProjectID != project {
			continue
		}
		if !event.Payload.SourceContainerID.IsZero() {
			if event.Payload.SourceContainerID == source.SchemaID {
				return true
			}
			continue
		}
		for _, name := range source.SchemaNames {
			if name == event.SchemaName {
				return true
			}
		}
	}
	found := false
	target := strings.TrimPrefix(authority.ProviderTargetKey, "vercel:")
	visit := func(step models.DynamicWorkflowStep) {
		id, _ := step.Config["credentialId"].(string)
		for _, credential := range authority.CredentialIDs {
			if id == credential.Hex() {
				found = true
			}
		}
		if step.Type != "call_api" {
			return
		}
		method, _ := step.Config["method"].(string)
		if method == "" {
			method = "POST"
		}
		raw, _ := step.Config["url"].(string)
		scope := services.DomainLegacyProviderScope(models.DomainLegacyDispatch{}, method, raw, step.Config["body"])
		if scope.ProviderProjectID != "" && scope.ProviderProjectID == target {
			found = true
		}
		if scope.AmbiguousProviderScope {
			for _, source := range authority.Sources {
				if source.TenantID == tenant {
					found = true
				}
			}
		}
	}
	visitSteps([]models.DynamicWorkflowStep{{Type: event.Payload.StepType, Config: event.Payload.Config, Steps: event.Payload.Steps, ElseSteps: event.Payload.ElseSteps, Branches: event.Payload.Branches}}, visit)
	if event.Payload.CronWorkflow != nil {
		visitSteps(event.Payload.CronWorkflow.Steps, visit)
	}
	for _, workflow := range event.Payload.CronWorkflows {
		visitSteps(workflow.Steps, visit)
	}
	return found
}

// Inventory every related provider workflow before staging, including renamed
// containers. An omitted writer must not disappear merely because one source
// project was successfully imported.
func unboundProviderSources(ctx context.Context, db *mongo.Database, input MigrationInput) ([]string, error) {
	bound := map[string]bool{}
	for _, source := range input.Sources {
		bound[sourceKey(source)] = true
	}
	filter := bson.M{"tenantId": bson.M{"$in": input.Target.TenantIDs}}
	if input.Target.AllTenants {
		filter = bson.M{}
	}
	cur, err := db.Collection("projects").Find(ctx, filter)
	if err != nil {
		return nil, err
	}
	var projects []models.Project
	err = cur.All(ctx, &projects)
	_ = cur.Close(ctx)
	if err != nil {
		return nil, err
	}
	conflicts := []string{}
	inspect := func(name string, tenant, project primitive.ObjectID) error {
		cur, err := db.Collection(name).Find(ctx, bson.M{})
		if err != nil {
			return err
		}
		var containers []models.ContainerModel
		err = cur.All(ctx, &containers)
		_ = cur.Close(ctx)
		if err != nil {
			return err
		}
		for _, container := range containers {
			if bound[sourceKey(models.DomainLegacySource{TenantID: tenant, ProjectID: project, SchemaID: container.ID})] {
				continue
			}
			for _, workflow := range container.Workflows {
				visitSteps(workflow.Steps, func(step models.DynamicWorkflowStep) {
					if step.Type != "call_api" {
						return
					}
					raw, _ := step.Config["url"].(string)
					method, _ := step.Config["method"].(string)
					if method == "" {
						method = "POST"
					}
					scope := services.DomainLegacyProviderScope(models.DomainLegacyDispatch{}, method, raw, step.Config["body"])
					if scope.ProviderProjectID == input.Target.ProjectID || scope.AmbiguousProviderScope {
						conflicts = append(conflicts, fmt.Sprintf("related legacy provider source must be inventoried or separated: %s/%s", name, container.ID.Hex()))
					}
				})
			}
		}
		return nil
	}
	for _, project := range projects {
		if err = inspect(utils.GetProjectCollectionName(project.TenantID.Hex(), project.ID.Hex(), "containers"), project.TenantID, project.ID); err != nil {
			return nil, err
		}
	}
	if err = inspect("containers", primitive.NilObjectID, primitive.NilObjectID); err != nil {
		return nil, err
	}
	return conflicts, nil
}
