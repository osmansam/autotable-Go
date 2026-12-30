package models

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
	"time"
)

const (
	TenantMFAOff    = "off"
	TenantMFAAdmins = "admins"
	TenantMFAAll    = "all"
)

// TenantSecurityPolicy is hidden from generic tenant serialization. Only the
// dedicated management endpoint returns its public configuration.
type TenantSecurityPolicy struct {
	Version   int64              `bson:"version" json:"version"`
	MFAMode   string             `bson:"mfaMode" json:"mfaMode"`
	UpdatedBy primitive.ObjectID `bson:"updatedBy,omitempty" json:"updatedBy,omitempty"`
	UpdatedAt time.Time          `bson:"updatedAt,omitempty" json:"updatedAt,omitempty"`
}

// Policy history stores only bounded configuration metadata and actor IDs.
// Passwords, factor codes, recovery codes and request bodies never enter it.
type TenantSecurityEvent struct {
	ID         primitive.ObjectID `bson:"_id" json:"id"`
	TenantID   primitive.ObjectID `bson:"tenantId" json:"-"`
	ActorID    primitive.ObjectID `bson:"actorId" json:"actorId"`
	Action     string             `bson:"action" json:"action"`
	Version    int64              `bson:"version" json:"version"`
	BeforeMode string             `bson:"beforeMode" json:"beforeMode"`
	AfterMode  string             `bson:"afterMode" json:"afterMode"`
	CreatedAt  time.Time          `bson:"createdAt" json:"createdAt"`
}
