package services

import (
	"context"
	"errors"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

var ErrPlanUpgradeRequired = errors.New("the workspace plan does not include this feature")

// LoadActiveTenant reads the live tenant so plan changes apply immediately.
func LoadActiveTenant(ctx context.Context, db *mongo.Database, tenantID string) (models.Tenant, error) {
	var tenant models.Tenant
	id, err := primitive.ObjectIDFromHex(tenantID)
	if err != nil {
		return tenant, err
	}
	err = db.Collection("tenants").FindOne(ctx, bson.M{"_id": id, "isActive": true}).Decode(&tenant)
	return tenant, err
}

// MFAEnrollmentAllowed also permits enrollment while a workspace requirement is
// on. After a downgrade the requirement stays enforced, so blocking enrollment
// would lock members out.
func MFAEnrollmentAllowed(tenant models.Tenant) bool {
	return models.PlanFor(tenant.Plan).MFA || normalizedTenantMFAMode(tenant.SecurityPolicy.MFAMode) != models.TenantMFAOff
}
