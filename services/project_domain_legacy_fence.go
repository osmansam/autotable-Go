package services

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"net/url"
	"strings"
)

func workflowSourceContainerID(payload workflowExecutionPayload) primitive.ObjectID {
	if payload.Container != nil && !payload.Container.ID.IsZero() {
		return payload.Container.ID
	}
	return payload.SourceContainerID
}
func legacyDomainPayload(payload workflowExecutionPayload, credential string) models.DomainLegacyDispatch {
	t, _ := primitive.ObjectIDFromHex(payload.TenantID)
	p, _ := primitive.ObjectIDFromHex(payload.ProjectID)
	c, _ := primitive.ObjectIDFromHex(credential)
	host, _ := payload.Record["hostname"].(string)
	return models.DomainLegacyDispatch{TenantID: t, ProjectID: p, SchemaID: workflowSourceContainerID(payload), SchemaName: payload.SchemaName, CredentialID: c, OutboxEventID: payload.OutboxEventID, Hostname: host}
}
func checkLegacyDomainAdmission(ctx context.Context, payload workflowExecutionPayload, credential string) error {
	r := repositories.ConfiguredDomainAuthorityRepository()
	if r == nil {
		return nil
	}
	return r.CheckLegacyDomainAdmission(ctx, legacyDomainPayload(payload, credential))
}
func guardLegacyDomainWrite(ctx context.Context, tenantID, projectID string, container *models.ContainerModel, schemaName string) error {
	r := repositories.ConfiguredDomainAuthorityRepository()
	if r == nil {
		return nil
	}
	payload := workflowExecutionPayload{TenantID: tenantID, ProjectID: projectID, Container: container, SchemaName: schemaName}
	return r.CheckLegacyDomainWrite(ctx, legacyDomainPayload(payload, ""))
}

// Classify only Vercel domain endpoints. An unbound mutation with an ambiguous
// project alias/account scope cannot race a future native claim unnoticed.
// Explicit unrelated provider project IDs remain independent workloads.
func DomainLegacyProviderScope(in models.DomainLegacyDispatch, method, rawURL string, body interface{}) models.DomainLegacyDispatch {
	in.Method = strings.ToUpper(method)
	u, err := url.Parse(rawURL)
	if err != nil || !strings.EqualFold(strings.TrimSuffix(u.Hostname(), "."), "api.vercel.com") {
		return in
	}
	if in.Method == "GET" || in.Method == "HEAD" || in.Method == "OPTIONS" {
		return in
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	domainIndex := -1
	for i, part := range parts {
		if strings.EqualFold(part, "domains") {
			domainIndex = i
			break
		}
	}
	if domainIndex < 0 {
		return in
	}
	in.ProviderDomainRequest = true
	for i := 0; i+1 < domainIndex; i++ {
		if strings.EqualFold(parts[i], "projects") && strings.HasPrefix(parts[i+1], "prj_") {
			in.ProviderProjectID = parts[i+1]
			break
		}
	}
	if domainIndex+1 < len(parts) {
		in.Hostname = parts[domainIndex+1]
	} else if doc, ok := body.(map[string]interface{}); ok {
		in.Hostname, _ = doc["name"].(string)
	}
	if in.ProviderProjectID == "" && in.Method != "GET" && in.Method != "HEAD" && in.Method != "OPTIONS" {
		in.AmbiguousProviderScope = true
	}
	return in
}
