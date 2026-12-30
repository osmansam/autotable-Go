package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

type ManagementSSOConnection struct {
	ID        primitive.ObjectID `bson:"_id" json:"id"`
	TenantID  primitive.ObjectID `bson:"tenantId" json:"-"`
	Issuer    string             `bson:"issuer" json:"issuer"`
	ClientID  string             `bson:"clientId" json:"clientId"`
	Secret    string             `bson:"secret" json:"-"`
	Enabled   bool               `bson:"enabled" json:"enabled"`
	Version   int64              `bson:"version" json:"version"`
	UpdatedAt time.Time          `bson:"updatedAt" json:"updatedAt"`
}

type ManagementSSOIdentity struct {
	ID           primitive.ObjectID `bson:"_id" json:"-"`
	TenantID     primitive.ObjectID `bson:"tenantId" json:"-"`
	ConnectionID primitive.ObjectID `bson:"connectionId" json:"-"`
	UserID       primitive.ObjectID `bson:"userId" json:"-"`
	Subject      string             `bson:"subject" json:"-"`
	CreatedAt    time.Time          `bson:"createdAt" json:"-"`
}

// Opaque state, browser bindings and completion handles are stored only as hashes.
// Secrets holds encrypted PKCE/nonce material; no provider tokens are retained.
type ManagementSSOFlow struct {
	ID                string                 `bson:"_id"`
	BrowserHash       string                 `bson:"browserHash"`
	Kind              string                 `bson:"kind"`
	ConnectionID      primitive.ObjectID     `bson:"connectionId"`
	ConnectionVersion int64                  `bson:"connectionVersion"`
	TenantID          primitive.ObjectID     `bson:"tenantId"`
	UserID            primitive.ObjectID     `bson:"userId,omitempty"`
	AccountVersion    int64                  `bson:"accountVersion"`
	Evidence          ManagementAuthEvidence `bson:"evidence"`
	FamilyID          string                 `bson:"familyId,omitempty"`
	IdentityID        primitive.ObjectID     `bson:"identityId,omitempty"`
	Secrets           string                 `bson:"secrets,omitempty"`
	ExpiresAt         time.Time              `bson:"expiresAt"`
}
