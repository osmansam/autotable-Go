package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// MaxProjectDomainAliases bounds native routing responses independently of billing.
const MaxProjectDomainAliases = 10000

type DomainReadiness string

const (
	DomainUnknown DomainReadiness = "unknown"
	DomainPending DomainReadiness = "pending"
	DomainReady   DomainReadiness = "ready"
	DomainError   DomainReadiness = "error"
)

type DomainScope struct{ TenantID, ProjectID primitive.ObjectID }
type DomainAllowance struct {
	ProjectLimit int `json:"projectLimit"`
	TenantLimit  int `json:"tenantLimit"`
}
type DomainDNSRecord struct {
	Type  string `bson:"type" json:"type"`
	Name  string `bson:"name" json:"name"`
	Value string `bson:"value" json:"value"`
}
type DomainObservation struct {
	Status    DomainReadiness `bson:"status" json:"status"`
	CheckedAt time.Time       `bson:"checkedAt" json:"checkedAt"`
	Source    string          `bson:"source" json:"source,omitempty"`
	ErrorCode string          `bson:"errorCode,omitempty" json:"errorCode,omitempty"`
}
type ProviderDomainState struct {
	Ownership, DNS, TLS, Routing DomainObservation
	DNSRecords                   []DomainDNSRecord
	Attached                     bool
}
type ProjectDomain struct {
	ID                   primitive.ObjectID `bson:"_id" json:"id"`
	TenantID             primitive.ObjectID `bson:"tenantId" json:"tenantId"`
	ProjectID            primitive.ObjectID `bson:"projectId" json:"projectId"`
	Hostname             string             `bson:"hostname" json:"hostname"`
	DeploymentTargetID   string             `bson:"deploymentTargetId" json:"-"`
	AttachmentProvenance string             `bson:"attachmentProvenance" json:"-"`
	Status               string             `bson:"status" json:"status"`
	OperationState       string             `bson:"operationState" json:"operationState"`
	Version              int64              `bson:"version" json:"version"`
	Ownership            DomainObservation  `bson:"ownershipStatus" json:"ownershipStatus"`
	ProviderOwnership    DomainObservation  `bson:"providerOwnershipStatus" json:"providerOwnershipStatus"`
	DNS                  DomainObservation  `bson:"dnsStatus" json:"dnsStatus"`
	TLS                  DomainObservation  `bson:"tlsStatus" json:"tlsStatus"`
	Routing              DomainObservation  `bson:"routingStatus" json:"routingStatus"`
	Challenge            DomainDNSRecord    `bson:"challenge" json:"challenge"`
	DNSRecords           []DomainDNSRecord  `bson:"dnsRecords" json:"dnsRecords"`
	IsPrimary            bool               `bson:"-" json:"isPrimary"`
	CreatedAt            time.Time          `bson:"createdAt" json:"createdAt"`
	UpdatedAt            time.Time          `bson:"updatedAt" json:"updatedAt"`
	LastCheckedAt        *time.Time         `bson:"lastCheckedAt,omitempty" json:"lastCheckedAt,omitempty"`
	NextCheckAt          *time.Time         `bson:"nextCheckAt,omitempty" json:"nextCheckAt,omitempty"`
	NextAttemptAt        *time.Time         `bson:"nextAttemptAt,omitempty" json:"nextAttemptAt,omitempty"`
	VerifiedAt           *time.Time         `bson:"verifiedAt,omitempty" json:"verifiedAt,omitempty"`
	AutoCheckDeadline    time.Time          `bson:"autoCheckDeadline" json:"autoCheckDeadline"`
	AutoCheckCount       int                `bson:"autoCheckCount" json:"autoCheckCount"`
	ReservationExpiresAt time.Time          `bson:"reservationExpiresAt" json:"reservationExpiresAt"`
	LastErrorCode        string             `bson:"lastErrorCode,omitempty" json:"lastErrorCode,omitempty"`
	LastErrorMessage     string             `bson:"lastErrorMessage,omitempty" json:"error,omitempty"`
	Imported             bool               `bson:"imported,omitempty" json:"-"`
	MigrationSourceID    primitive.ObjectID `bson:"migrationSourceId,omitempty" json:"-"`
	MigrationRecordID    primitive.ObjectID `bson:"migrationRecordId,omitempty" json:"-"`
	MigrationPrimary     bool               `bson:"migrationPrimary,omitempty" json:"-"`
	ReconciledGeneration int64              `bson:"reconciledGeneration,omitempty" json:"-"`
	RecoveryID           primitive.ObjectID `bson:"recoveryId,omitempty" json:"-"`
	LastManualCheckAt    *time.Time         `bson:"lastManualCheckAt,omitempty" json:"-"`
}

type DomainPolicy struct {
	MaxUnverifiedProject, MaxUnverifiedTenant               int
	MaxDomainsProject, MaxDomainsTenant                     int
	CreateProjectHour, CreateTenantHour                     int
	VerifyProjectHour, VerifyTenantHour                     int
	ReservationLifetime, VerifyCooldown                     time.Duration
	InitialCheckInterval, MaxCheckInterval, AutoCheckWindow time.Duration
	MaxAutoChecks, ProviderConcurrency                      int
	MaxRemovalAttempts                                      int
}

func DefaultDomainPolicy() DomainPolicy {
	return DomainPolicy{5, 20, 10, 100, 10, 30, 20, 60,
		72 * time.Hour, time.Minute, 30 * time.Second, 30 * time.Minute, 72 * time.Hour, 160, 4, 10}
}

// Configuration-only types must never be returned as management/runtime DTOs.
type DomainDeploymentTarget struct {
	AllTenants  bool                 `json:"allTenants,omitempty"`
	ID          string               `json:"id"`
	Provider    string               `json:"provider"`
	ProjectID   string               `json:"projectId"`
	TeamID      string               `json:"teamId,omitempty"`
	TeamSlug    string               `json:"teamSlug,omitempty"`
	TokenEnv    string               `json:"tokenEnv"`
	TenantIDs   []primitive.ObjectID `json:"tenantIds"`
	BaseDomains []string             `json:"baseDomains"`
}
type DomainRuntimeCredential struct {
	AllTenants bool               `json:"allTenants,omitempty"`
	ID         string             `json:"id"`
	TargetID   string             `json:"targetId"`
	TenantID   primitive.ObjectID `json:"tenantId"`
	TokenEnv   string             `json:"tokenEnv"`
}
type ProjectDomainConfig struct {
	Enabled            bool
	WritePolicyInvalid bool
	Policy             DomainPolicy
	Targets            []DomainDeploymentTarget
	RuntimeCredentials []DomainRuntimeCredential
}
type DomainRuntimePrincipal struct {
	AllTenants bool
	TenantID   primitive.ObjectID
	TargetID   string
}
type DomainRouting struct {
	TenantID          primitive.ObjectID `json:"tenantId"`
	ProjectID         primitive.ObjectID `json:"projectId"`
	TenantSlug        string             `json:"tenantSlug"`
	ProjectSlug       string             `json:"projectSlug"`
	TargetID          string             `json:"targetId"`
	Hostname          string             `json:"hostname"`
	PrimaryHostname   string             `json:"primaryHostname,omitempty"`
	ActiveHostnames   []string           `json:"activeHostnames"`
	PlatformHostnames []string           `json:"platformHostnames"`
	Version           int64              `json:"version"`
}
type DomainPage struct {
	Items            []ProjectDomain `json:"items"`
	Total            int64           `json:"total"`
	Page             int             `json:"page"`
	Limit            int             `json:"limit"`
	Allowance        DomainAllowance `json:"allowance"`
	PlatformHostname string          `json:"platformHostname,omitempty"`
}

type DomainReservationInput struct {
	Operator      string
	Scope         DomainScope
	Hostname      string
	ActorID       primitive.ObjectID
	TargetID      string
	TargetBinding string
	RecoveryID    primitive.ObjectID
	Now           time.Time
	Policy        DomainPolicy
	Allowance     DomainAllowance
	Challenge     DomainDNSRecord
}
type DomainMutationInput struct {
	Operator        string
	Reason          string
	Scope           DomainScope
	DomainID        primitive.ObjectID
	ActorID         primitive.ObjectID
	ExpectedVersion int64
	Now             time.Time
	Policy          DomainPolicy
	TargetBinding   string
	RecoveryOnly    bool
}
type DomainJob struct {
	ProviderAttempts int                `bson:"providerAttempts,omitempty"`
	ID               primitive.ObjectID `bson:"_id"`
	DomainID         primitive.ObjectID `bson:"domainId"`
	TenantID         primitive.ObjectID `bson:"tenantId"`
	ProjectID        primitive.ObjectID `bson:"projectId"`
	Version          int64              `bson:"version"`
	Kind             string             `bson:"kind"`
	Status           string             `bson:"status"`
	DueAt            time.Time          `bson:"dueAt"`
	WorkerID         string             `bson:"workerId,omitempty"`
	LeaseID          primitive.ObjectID `bson:"leaseId,omitempty"`
	LeaseUntil       time.Time          `bson:"leaseUntil,omitempty"`
	Attempts         int                `bson:"attempts"`
	Recovered        bool               `bson:"-"`
	Manual           bool               `bson:"manual,omitempty"`
}
type DomainOperation struct {
	AuthorityGeneration int64              `bson:"authorityGeneration"`
	AuthorityRunID      primitive.ObjectID `bson:"authorityRunId,omitempty"`
	BindingHash         string             `bson:"bindingHash"`
	ID                  primitive.ObjectID `bson:"_id"`
	DomainID            primitive.ObjectID `bson:"domainId"`
	JobID               primitive.ObjectID `bson:"jobId"`
	LeaseID             primitive.ObjectID `bson:"leaseId"`
	TenantID            primitive.ObjectID `bson:"tenantId"`
	ProjectID           primitive.ObjectID `bson:"projectId"`
	Version             int64              `bson:"version"`
	TargetID            string             `bson:"targetId"`
	Hostname            string             `bson:"hostname"`
	Kind                string             `bson:"kind"`
	Outcome             string             `bson:"outcome"`
	DispatchedAt        time.Time          `bson:"dispatchedAt"`
	AcknowledgedAt      *time.Time         `bson:"acknowledgedAt,omitempty"`
	WorkerID            string             `bson:"workerId"`
}
type DomainOperationInput struct {
	AuthorityRunID      primitive.ObjectID
	Job                 DomainJob
	Kind                string
	Now                 time.Time
	MaxConcurrent       int
	TargetBinding       string
	AuthorityGeneration int64
}

type DomainCheckResult struct {
	Job            DomainJob
	State          ProviderDomainState
	Ownership      DomainObservation
	Now            time.Time
	NextCheckAt    *time.Time
	CountAutomatic bool
	FailureCode    string
	Permanent      bool
	Policy         DomainPolicy
}
type DomainProviderSlot struct {
	ID         string             `bson:"_id"`
	DomainID   primitive.ObjectID `bson:"domainId"`
	LeaseID    primitive.ObjectID `bson:"leaseId"`
	LeaseUntil time.Time          `bson:"leaseUntil"`
}
