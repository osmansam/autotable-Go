package models

import (
	"errors"
	"time"
)

var ErrManagementMFAConflict = errors.New("MFA state changed; retry authentication")

// ManagementMFAState is never serialized to an account API response.
type ManagementMFAState struct {
	Revision         int64      `bson:"revision"`
	Version          int64      `bson:"version"`
	Enabled          bool       `bson:"enabled"`
	Secret           string     `bson:"secret,omitempty"`
	PendingSecret    string     `bson:"pendingSecret,omitempty"`
	PendingID        string     `bson:"pendingId,omitempty"`
	PendingExpiresAt *time.Time `bson:"pendingExpiresAt,omitempty"`
	LastUsedStep     int64      `bson:"lastUsedStep"`
	RecoveryHashes   []string   `bson:"recoveryHashes,omitempty"`
	Attempts         int        `bson:"attempts"`
	AttemptWindowAt  time.Time  `bson:"attemptWindowAt"`
}

// ManagementAuthEvidence travels only in signed tokens and server-side sessions.
type ManagementAuthEvidence struct {
	SSOConnectionID      string `json:"sso_connection_id,omitempty" bson:"ssoConnectionId,omitempty"`
	SSOConnectionVersion int64  `json:"sso_connection_version,omitempty" bson:"ssoConnectionVersion,omitempty"`
	SSOIdentityID        string `json:"sso_identity_id,omitempty" bson:"ssoIdentityId,omitempty"`
	SSOAccountVersion    int64  `json:"sso_account_version,omitempty" bson:"ssoAccountVersion,omitempty"`
	MFAVersion           int64  `json:"mfa_version,omitempty" bson:"mfaVersion,omitempty"`
	MFAVerified          bool   `json:"mfa_verified,omitempty" bson:"mfaVerified,omitempty"`
}
