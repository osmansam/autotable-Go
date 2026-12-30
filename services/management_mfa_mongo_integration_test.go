//go:build integration

package services

import (
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestMFAMongoLifecycleInvalidatesAccessAndRefresh(t *testing.T) {
	f := testmongo.New(t)
	id, tenant := primitive.NewObjectID(), primitive.NewObjectID()
	if _, err := f.DB.Collection("users").InsertOne(f.Ctx, bson.M{"_id": id, "email": "owner@example.test", "isActive": true}); err != nil {
		t.Fatal(err)
	}
	repo := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
	sessions := NewAuthSessionService(repo)
	start := func(family, token string, evidence models.ManagementAuthEvidence) error {
		return sessions.Start(f.Ctx, AuthSessionStart{ManagementAuthEvidence: evidence, Identity: "management", FamilyID: family, RefreshTokenID: token, Scope: "tenant", UserID: id.Hex(), TenantID: tenant.Hex(), ExpiresAt: time.Now().Add(time.Hour)})
	}
	principal := func(family string) models.ManagementPrincipal {
		return models.ManagementPrincipal{UserID: id.Hex(), TenantID: tenant.Hex(), FamilyID: family, Scope: "tenant"}
	}
	if err := start("before-mfa", "before-token", models.ManagementAuthEvidence{}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ValidateManagementFamily(f.Ctx, principal("before-mfa"), time.Now()); err != nil {
		t.Fatal(err)
	}
	svc := NewManagementMFAService(repositories.NewManagementMFARepository(f.DB), base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	enrollment, err := svc.Begin(f.Ctx, id, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(enrollment.Secret, time.Now())
	codes, err := svc.Confirm(f.Ctx, id, enrollment.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ValidateManagementFamily(f.Ctx, principal("before-mfa"), time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("old access remained valid: %v", err)
	}
	if err := sessions.RotateManagement(f.Ctx, "before-mfa", "before-token", "next", time.Now().Add(time.Hour)); !errors.Is(err, ErrRefreshReuse) {
		t.Fatalf("old refresh upgraded evidence: %v", err)
	}
	if err := start("password-only", "bad-token", models.ManagementAuthEvidence{MFAVersion: 1}); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("password-only session issued: %v", err)
	}
	if err := start("after-mfa", "after-token", models.ManagementAuthEvidence{MFAVersion: 1, MFAVerified: true}); err != nil {
		t.Fatal(err)
	}
	if err := repo.ValidateManagementFamily(f.Ctx, principal("after-mfa"), time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := sessions.RotateManagement(f.Ctx, "after-mfa", "after-token", "after-next", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Disable(f.Ctx, id, codes.RecoveryCodes[0]); err != nil {
		t.Fatal(err)
	}
	if err := repo.ValidateManagementFamily(f.Ctx, principal("after-mfa"), time.Now()); !errors.Is(err, repositories.ErrManagementSessionInvalid) {
		t.Fatalf("disable retained old generation: %v", err)
	}
	if err := start("after-disable", "final-token", models.ManagementAuthEvidence{MFAVersion: 2}); err != nil {
		t.Fatal(err)
	}
}

func TestMFAMongoRecoveryCodeConsumptionIsAtomic(t *testing.T) {
	f := testmongo.New(t)
	id := primitive.NewObjectID()
	if _, err := f.DB.Collection("users").InsertOne(f.Ctx, models.User{ID: id, Email: "owner@example.test", IsActive: true}); err != nil {
		t.Fatal(err)
	}
	svc := NewManagementMFAService(repositories.NewManagementMFARepository(f.DB), base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	enrollment, err := svc.Begin(f.Ctx, id, "owner@example.test")
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(enrollment.Secret, time.Now())
	codes, err := svc.Confirm(f.Ctx, id, enrollment.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	results := make(chan error, 2)
	start := make(chan struct{})
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := svc.Verify(f.Ctx, id, codes.RecoveryCodes[0])
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	successes := 0
	for err := range results {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("concurrent recovery succeeded %d times", successes)
	}
}

func TestRecordHistoryMongoScopeAndStablePagination(t *testing.T) {
	f := testmongo.New(t)
	tenant, project, id, other := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	collection := f.DB.Collection("project_history")
	stamp := primitive.NewDateTimeFromTime(time.Now())
	for i := 0; i < 5; i++ {
		event := models.AuditLog{ID: primitive.NewObjectID(), TenantID: tenant.Hex(), ProjectID: project.Hex(), SchemaName: "customers", DocumentIDs: []primitive.ObjectID{id}, Action: "update", Timestamp: stamp, After: bson.M{"_id": id, "name": i}}
		if i == 3 {
			event.ProjectID = primitive.NewObjectID().Hex()
		}
		if i == 4 {
			event.DocumentIDs = []primitive.ObjectID{other}
		}
		if _, err := collection.InsertOne(f.Ctx, event); err != nil {
			t.Fatal(err)
		}
	}
	svc := NewRecordHistoryService(repositories.NewRecordHistoryRepository(collection))
	q := RecordHistoryQuery{TenantID: tenant.Hex(), ProjectID: project.Hex(), Schema: "customers", RecordID: id.Hex(), Page: 1, Limit: 2}
	first, err := svc.List(f.Ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	q.Page = 2
	second, err := svc.List(f.Ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	if first.TotalItems != 3 || first.TotalPages != 2 || len(first.Items) != 2 || len(second.Items) != 1 {
		t.Fatalf("scope/pagination = %+v, %+v", first, second)
	}
	if first.Items[0].ID <= first.Items[1].ID || first.Items[1].ID <= second.Items[0].ID {
		t.Fatal("equal timestamps did not have stable descending ID order")
	}
}

func TestMFAMongoInvitationProofRequiresCurrentFactor(t *testing.T) {
	identity, handle, assertUnchanged, email := invitationIdentityFixture(t)
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", key)
	var user models.User
	if err := identity.db.Collection("users").FindOne(t.Context(), bson.M{"normalizedEmail": email}).Decode(&user); err != nil {
		t.Fatal(err)
	}
	svc := NewManagementMFAService(repositories.NewManagementMFARepository(identity.db), key)
	enrollment, err := svc.Begin(t.Context(), user.ID, email)
	if err != nil {
		t.Fatal(err)
	}
	code, _ := totp.GenerateCode(enrollment.Secret, time.Now())
	codes, err := svc.Confirm(t.Context(), user.ID, enrollment.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := identity.Reauthenticate(t.Context(), handle, email, []byte("existing-account-password")); !errors.Is(err, ErrMFARequired) {
		t.Fatalf("invitation bypassed factor: %v", err)
	}
	newHandle, proof, err := identity.Reauthenticate(t.Context(), handle, email, []byte("existing-account-password"), codes.RecoveryCodes[0])
	if err != nil {
		t.Fatal(err)
	}
	if !proof.MFAEvidence.MFAVerified || proof.MFAEvidence.MFAVersion != 1 {
		t.Fatal("invitation proof lost factor evidence")
	}
	if _, err := identity.ProofForHandle(t.Context(), newHandle); err != nil {
		t.Fatal(err)
	}
	assertUnchanged()
	if _, err := svc.RegenerateRecoveryCodes(t.Context(), user.ID, codes.RecoveryCodes[1]); err != nil {
		t.Fatal(err)
	}
	if _, err := identity.ProofForHandle(t.Context(), newHandle); err == nil {
		t.Fatal("old invitation proof survived a security-generation change")
	}
}
