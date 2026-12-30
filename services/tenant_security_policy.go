package services

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

var (
	ErrTenantMFAEnrollmentRequired    = errors.New("workspace requires MFA enrollment")
	ErrTenantSecurityInvalid          = errors.New("invalid tenant security policy request")
	ErrTenantSecurityConflict         = errors.New("tenant security policy changed")
	ErrTenantSecurityReauthentication = errors.New("fresh local MFA required to change tenant security policy")
	ErrTenantSecurityUnavailable      = errors.New("MFA enrollment is unavailable")
)

func normalizedTenantMFAMode(mode string) string {
	if mode == "" {
		return models.TenantMFAOff
	}
	return mode
}
func validTenantMFAMode(mode string) bool {
	return mode == models.TenantMFAOff || mode == models.TenantMFAAdmins || mode == models.TenantMFAAll
}
func RequiresTenantMFAEnrollment(snapshot models.ManagementMembershipSnapshot) bool {
	if snapshot.UserMFAEnabled {
		return false
	}
	switch normalizedTenantMFAMode(snapshot.TenantSecurityPolicy.MFAMode) {
	case models.TenantMFAOff:
		return false
	case models.TenantMFAAdmins:
		return snapshot.TenantMembership != nil && containsAnyRole(snapshot.TenantMembership.Roles, []string{models.TenantRoleOwner, models.TenantRoleAdmin})
	default:
		return true // Invalid persisted modes fail closed for unenrolled users.
	}
}

type TenantSecurityService struct {
	db            *mongo.Database
	encryptionKey string
}

func NewTenantSecurityService(db *mongo.Database, key string) *TenantSecurityService {
	return &TenantSecurityService{db: db, encryptionKey: key}
}
func (s *TenantSecurityService) EnrollmentAvailable() bool {
	return utils.ValidateMFAEncryptionKey(s.encryptionKey) == nil
}
func tenantSecurityScope(p models.ManagementPrincipal) (models.ManagementAuthorizationSubject, models.ManagementAuthorizationTarget, primitive.ObjectID, primitive.ObjectID, error) {
	user, e1 := primitive.ObjectIDFromHex(p.UserID)
	tenant, e2 := primitive.ObjectIDFromHex(p.TenantID)
	if e1 != nil || e2 != nil || p.Scope != "tenant" || p.ProjectID != "" {
		return models.ManagementAuthorizationSubject{}, models.ManagementAuthorizationTarget{}, user, tenant, ErrManagementForbidden
	}
	return models.ManagementAuthorizationSubject{UserID: p.UserID, TenantID: p.TenantID}, models.ManagementAuthorizationTarget{TenantID: p.TenantID}, user, tenant, nil
}
func (s *TenantSecurityService) Get(ctx context.Context, p models.ManagementPrincipal) (models.TenantSecurityPolicy, models.Plan, error) {
	actor, target, _, tenant, err := tenantSecurityScope(p)
	if err != nil {
		return models.TenantSecurityPolicy{}, models.Plan{}, err
	}
	auth := NewManagementAuthorizationService(repositories.NewManagementMembershipRepositoryWithDatabase(s.db))
	if err := auth.Authorize(ctx, actor, target, PermissionTenantSecurityRead); err != nil {
		return models.TenantSecurityPolicy{}, models.Plan{}, err
	}
	var row models.Tenant
	if err := s.db.Collection("tenants").FindOne(ctx, bson.M{"_id": tenant, "isActive": true}).Decode(&row); err != nil {
		return models.TenantSecurityPolicy{}, models.Plan{}, err
	}
	policy := row.SecurityPolicy
	policy.MFAMode = normalizedTenantMFAMode(policy.MFAMode)
	return policy, models.PlanFor(row.Plan), nil
}

type TenantSecurityPolicyInput struct {
	MFAMode string `json:"mfaMode"`
	Version int64  `json:"version"`
}

func (s *TenantSecurityService) Save(ctx context.Context, p models.ManagementPrincipal, proof models.ManagementAuthEvidence, accountVersion int64, input TenantSecurityPolicyInput) (models.TenantSecurityPolicy, error) {
	var result models.TenantSecurityPolicy
	if !validTenantMFAMode(input.MFAMode) || input.Version < 0 || input.Version == math.MaxInt64 {
		return result, ErrTenantSecurityInvalid
	}
	if !proof.MFAVerified || !p.MFAVerified || proof.MFAVersion != p.MFAVersion {
		return result, ErrTenantSecurityReauthentication
	}
	if input.MFAMode != models.TenantMFAOff && !s.EnrollmentAvailable() {
		return result, ErrTenantSecurityUnavailable
	}
	actor, target, user, tenant, err := tenantSecurityScope(p)
	if err != nil {
		return result, err
	}
	eventID := primitive.NewObjectID()
	err = repositories.NewManagementCollaborationRepository(s.db).WithAuthorizationTransaction(ctx, actor, target, func(tx context.Context, snapshot models.ManagementMembershipSnapshot) error {
		if err := AuthorizeManagementSnapshot(actor, target, PermissionTenantSecurityManage, snapshot); err != nil {
			return err
		}
		if err := repositories.NewAuthSessionRepositoryWithCollection(s.db.Collection("auth_sessions")).ValidateManagementFamily(tx, p, time.Now()); err != nil {
			return err
		}
		account, err := repositories.NewManagementAccountRepository(s.db).GetByID(tx, user)
		if err != nil {
			return err
		}
		if account.AccountVersion != accountVersion || !account.MFA.Enabled || account.MFA.Version != proof.MFAVersion {
			return ErrTenantSecurityReauthentication
		}
		current := snapshot.TenantSecurityPolicy
		current.MFAMode = normalizedTenantMFAMode(current.MFAMode)
		if current.Version != input.Version {
			return ErrTenantSecurityConflict
		}
		if current.MFAMode == input.MFAMode {
			result = current
			return nil
		}
		// Turning a requirement off always works, including after a downgrade.
		if input.MFAMode != models.TenantMFAOff && !models.PlanFor(snapshot.TenantPlan).MFA {
			return ErrPlanUpgradeRequired
		}
		result = models.TenantSecurityPolicy{Version: current.Version + 1, MFAMode: input.MFAMode, UpdatedBy: user, UpdatedAt: time.Now().UTC()}
		filter := bson.M{"_id": tenant, "isActive": true, "securityPolicy.version": input.Version}
		if input.Version == 0 {
			filter["securityPolicy.version"] = bson.M{"$in": bson.A{int64(0), nil}}
		}
		changed, err := s.db.Collection("tenants").UpdateOne(tx, filter, bson.M{"$set": bson.M{"securityPolicy": result, "updatedAt": result.UpdatedAt}})
		if err != nil {
			return err
		}
		if changed.MatchedCount != 1 {
			return ErrTenantSecurityConflict
		}
		event := models.TenantSecurityEvent{ID: eventID, TenantID: tenant, ActorID: user, Action: "mfa_policy_changed", Version: result.Version, BeforeMode: current.MFAMode, AfterMode: result.MFAMode, CreatedAt: result.UpdatedAt}
		_, err = s.db.Collection("tenant_security_events").InsertOne(tx, event)
		return err
	})
	return result, err
}

type TenantSecurityHistory struct {
	Items      []models.TenantSecurityEvent `json:"items"`
	NextCursor string                       `json:"nextCursor,omitempty"`
}

func (s *TenantSecurityService) History(ctx context.Context, p models.ManagementPrincipal, cursor string) (TenantSecurityHistory, error) {
	result := TenantSecurityHistory{Items: []models.TenantSecurityEvent{}}
	actor, target, _, tenant, err := tenantSecurityScope(p)
	if err != nil {
		return result, err
	}
	auth := NewManagementAuthorizationService(repositories.NewManagementMembershipRepositoryWithDatabase(s.db))
	if err := auth.Authorize(ctx, actor, target, PermissionTenantSecurityRead); err != nil {
		return result, err
	}
	filter := bson.M{"tenantId": tenant}
	if cursor != "" {
		id, err := primitive.ObjectIDFromHex(cursor)
		if err != nil {
			return result, ErrTenantSecurityInvalid
		}
		filter["_id"] = bson.M{"$lt": id}
	}
	rows, err := s.db.Collection("tenant_security_events").Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: -1}}).SetLimit(51))
	if err != nil {
		return result, err
	}
	defer rows.Close(ctx)
	if err := rows.All(ctx, &result.Items); err != nil {
		return result, err
	}
	if len(result.Items) > 50 {
		result.Items = result.Items[:50]
		result.NextCursor = result.Items[49].ID.Hex()
	}
	return result, nil
}
