package models

import (
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ManagementPasswordReset is the single reset record of one panel account. It
// holds the current link (as a hash) and the email waiting to be delivered.
// A newer request replaces both, so only the latest link works.
type ManagementPasswordReset struct {
	UserID           primitive.ObjectID `bson:"_id"`
	NormalizedEmail  string             `bson:"normalizedEmail"`
	AccountVersion   int64              `bson:"accountVersion"`
	TokenHash        string             `bson:"tokenHash,omitempty"`
	ExpiresAt        time.Time          `bson:"expiresAt"`
	RequestedAt      time.Time          `bson:"requestedAt"`
	WindowStartedAt  time.Time          `bson:"windowStartedAt"`
	WindowRequests   int                `bson:"windowRequests"`
	MailID           string             `bson:"mailId"`
	MailStatus       string             `bson:"mailStatus"`
	EncryptedPayload string             `bson:"encryptedPayload,omitempty"`
	Attempts         int                `bson:"attempts"`
	NextAttemptAt    time.Time          `bson:"nextAttemptAt"`
	LeaseKey         string             `bson:"leaseKey,omitempty"`
	LeaseUntil       time.Time          `bson:"leaseUntil,omitempty"`
	PurgeAt          time.Time          `bson:"purgeAt"`
}
