package models

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"sort"
	"time"
)

// Binding excludes rotatable secret references/values. A logical target cannot
// later direct old claims or cleanup at a different physical provider target.
func DomainTargetBinding(target DomainDeploymentTarget) string {
	bases := append([]string{}, target.BaseDomains...)
	sort.Strings(bases)
	raw, _ := json.Marshal([]interface{}{target.Provider, target.ProjectID, target.TeamID, target.TeamSlug, bases})
	hash := sha256.Sum256(raw)
	return hex.EncodeToString(hash[:])
}

type DomainLegacySource struct {
	TenantID    primitive.ObjectID `bson:"tenantId" json:"tenantId"`
	ProjectID   primitive.ObjectID `bson:"projectId" json:"projectId"`
	SchemaID    primitive.ObjectID `bson:"schemaId" json:"schemaId"`
	SchemaName  string             `bson:"schemaName" json:"schemaName,omitempty"`
	SchemaNames []string           `bson:"schemaNames" json:"schemaNames,omitempty"`
}
type DomainAuthority struct {
	ReconcileRunID              primitive.ObjectID   `bson:"reconcileRunId,omitempty" json:"-"`
	ID                          string               `bson:"_id" json:"targetId"`
	BindingHash                 string               `bson:"bindingHash" json:"bindingHash"`
	ProviderTargetKey           string               `bson:"providerTargetKey" json:"providerTargetKey"`
	Mode                        string               `bson:"mode" json:"mode"`
	Generation                  int64                `bson:"generation" json:"generation"`
	Revision                    int64                `bson:"revision" json:"revision"`
	Sources                     []DomainLegacySource `bson:"sources" json:"sources"`
	CredentialIDs               []primitive.ObjectID `bson:"credentialIds" json:"credentialIds"`
	StagedAt                    time.Time            `bson:"stagedAt" json:"stagedAt"`
	FencedAt                    *time.Time           `bson:"fencedAt,omitempty" json:"fencedAt,omitempty"`
	CredentialsRetired          bool                 `bson:"credentialsRetired" json:"credentialsRetired"`
	ProviderRevocationReference string               `bson:"providerRevocationReference,omitempty" json:"providerRevocationReference,omitempty"`
	DeploymentDrainReference    string               `bson:"deploymentDrainReference,omitempty" json:"deploymentDrainReference,omitempty"`
	FinalGeneration             int64                `bson:"finalGeneration,omitempty" json:"finalGeneration,omitempty"`
	FinalDomainVersions         map[string]int64     `bson:"finalDomainVersions,omitempty" json:"finalDomainVersions,omitempty"`
	FinalSourceHash             string               `bson:"finalSourceHash,omitempty" json:"finalSourceHash,omitempty"`
	FinalReconciledAt           *time.Time           `bson:"finalReconciledAt,omitempty" json:"finalReconciledAt,omitempty"`
}
type DomainLegacyDispatch struct {
	ProviderDomainRequest                       bool
	TenantID, ProjectID, SchemaID, CredentialID primitive.ObjectID
	SchemaName, Hostname, Method                string
	OutboxEventID                               primitive.ObjectID
	ProviderProjectID                           string
	AmbiguousProviderScope                      bool
}
type DomainLegacyOperation struct {
	ID               primitive.ObjectID `bson:"_id" json:"id"`
	TargetID         string             `bson:"targetId" json:"targetId"`
	Generation       int64              `bson:"generation" json:"generation"`
	TenantID         primitive.ObjectID `bson:"tenantId" json:"tenantId"`
	ProjectID        primitive.ObjectID `bson:"projectId" json:"projectId"`
	SchemaID         primitive.ObjectID `bson:"schemaId" json:"schemaId"`
	CredentialID     primitive.ObjectID `bson:"credentialId" json:"credentialId"`
	OutboxEventID    primitive.ObjectID `bson:"outboxEventId,omitempty" json:"outboxEventId,omitempty"`
	Hostname         string             `bson:"hostname,omitempty" json:"hostname,omitempty"`
	Method           string             `bson:"method" json:"method"`
	Outcome          string             `bson:"outcome" json:"outcome"`
	DispatchedAt     time.Time          `bson:"dispatchedAt" json:"dispatchedAt"`
	SettledAt        *time.Time         `bson:"settledAt,omitempty" json:"settledAt,omitempty"`
	TerminalEvidence string             `bson:"terminalEvidence,omitempty" json:"terminalEvidence,omitempty"`
}
