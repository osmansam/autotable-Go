//go:build integration

package services

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/internal/testmongo"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestTenantSecurityMongoPolicyAuditAndLiveEnforcement(t *testing.T) {
	f := testmongo.New(t)
	t.Setenv("TENANT_JWT_SECRET", strings.Repeat("policy-test-key", 4))
	owner, member, tenant, other, project := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	service := NewTenantSecurityService(f.DB, key)
	for _, item := range []struct {
		collection string
		doc        any
	}{
		{"users", models.User{ID: owner, Email: "owner@example.test", IsActive: true, MFA: models.ManagementMFAState{Enabled: true, Version: 3}}},
		{"users", models.User{ID: member, Email: "member@example.test", IsActive: true}},
		{"tenants", models.Tenant{ID: tenant, Slug: "company", Plan: models.PlanPro, IsActive: true}},
		{"tenants", models.Tenant{ID: other, Slug: "other", IsActive: true}},
		{"tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: owner, Roles: []string{models.TenantRoleOwner}, Status: models.MembershipStatusActive}},
		{"tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: member, Roles: []string{models.TenantRoleMember}, Status: models.MembershipStatusActive}},
		{"projects", models.Project{ID: project, TenantID: tenant, IsActive: true}},
		{"project_memberships", models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, UserID: member, Roles: []string{models.ProjectRoleViewer}, Status: models.MembershipStatusActive}},
	} {
		if _, err := f.DB.Collection(item.collection).InsertOne(f.Ctx, item.doc); err != nil {
			t.Fatal(err)
		}
	}
	if err := repositories.EnsureTenantSecurityIndexes(f.Ctx, f.DB); err != nil {
		t.Fatal(err)
	}
	sessions := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
	if err := sessions.EnsureIndexes(f.Ctx); err != nil {
		t.Fatal(err)
	}
	proof := models.ManagementAuthEvidence{MFAVersion: 3, MFAVerified: true}
	tokens, err := utils.GenerateTenantTokens(owner.Hex(), "owner@example.test", tenant.Hex(), "", []string{models.TenantRoleOwner}, "tenant", proof)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := utils.ParseTenantRefreshToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	principal := utils.ManagementPrincipalFromClaims(claims)
	if err := NewAuthSessionService(sessions).Start(f.Ctx, AuthSessionStart{ManagementAuthEvidence: proof, Identity: "management", FamilyID: claims.FamilyID, RefreshTokenID: claims.ID, Scope: claims.Scope, UserID: claims.UserID, TenantID: claims.TenantID, ExpiresAt: time.Unix(tokens.RTExpires, 0)}); err != nil {
		t.Fatal(err)
	}
	policy, _, err := service.Get(f.Ctx, principal)
	if err != nil || policy.MFAMode != "off" || policy.Version != 0 {
		t.Fatalf("default %+v %v", policy, err)
	}
	if _, err := service.Save(f.Ctx, principal, models.ManagementAuthEvidence{}, 0, TenantSecurityPolicyInput{MFAMode: "all"}); !errors.Is(err, ErrTenantSecurityReauthentication) {
		t.Fatalf("password-only policy change: %v", err)
	}
	policy, err = service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "admins", Version: 0})
	if err != nil || policy.Version != 1 {
		t.Fatalf("admins %+v %v", policy, err)
	}
	memberships := repositories.NewManagementMembershipRepositoryWithDatabase(f.DB)
	actor := models.ManagementAuthorizationSubject{UserID: member.Hex(), TenantID: tenant.Hex(), TokenRoles: []string{models.TenantRoleOwner}}
	target := models.ManagementAuthorizationTarget{TenantID: tenant.Hex(), ProjectID: project.Hex()}
	authorizer := NewManagementAuthorizationService(memberships)
	if err := authorizer.Authorize(f.Ctx, actor, target, PermissionProjectConfigRead); err != nil {
		t.Fatalf("member affected by admins-only mode: %v", err)
	}
	// A live role change, rather than the token's owner role, decides applicability.
	if _, err := f.DB.Collection("tenant_memberships").UpdateOne(f.Ctx, bson.M{"userId": member, "tenantId": tenant}, bson.M{"$set": bson.M{"roles": bson.A{models.TenantRoleAdmin}}}); err != nil {
		t.Fatal(err)
	}
	if err := authorizer.Authorize(f.Ctx, actor, target, PermissionProjectConfigRead); !errors.Is(err, ErrTenantMFAEnrollmentRequired) {
		t.Fatalf("new admin bypassed MFA: %v", err)
	}
	policy, err = service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "all", Version: 1})
	if err != nil || policy.Version != 2 {
		t.Fatalf("all %+v %v", policy, err)
	}
	if _, err := service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "off", Version: 1}); !errors.Is(err, ErrTenantSecurityConflict) {
		t.Fatalf("stale update: %v", err)
	}
	if err := authorizer.Authorize(f.Ctx, actor, target, PermissionTenantAccountRead); err != nil {
		t.Fatalf("enrollment bootstrap blocked: %v", err)
	}
	if _, err := f.DB.Collection("users").UpdateOne(f.Ctx, bson.M{"_id": member}, bson.M{"$set": bson.M{"mfa.enabled": true}}); err != nil {
		t.Fatal(err)
	}
	if err := authorizer.Authorize(f.Ctx, actor, target, PermissionProjectConfigRead); err != nil {
		t.Fatalf("enrolled member denied: %v", err)
	}
	// A rejected event insert must roll back the policy and its version.
	if err := f.DB.RunCommand(f.Ctx, bson.D{{Key: "collMod", Value: "tenant_security_events"}, {Key: "validator", Value: bson.M{"mustRejectThisTestEvent": true}}}).Err(); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "off", Version: 2}); err == nil {
		t.Fatal("policy committed without audit history")
	}
	if err := f.DB.RunCommand(f.Ctx, bson.D{{Key: "collMod", Value: "tenant_security_events"}, {Key: "validator", Value: bson.M{}}}).Err(); err != nil {
		t.Fatal(err)
	}
	policy, _, err = service.Get(f.Ctx, principal)
	if err != nil || policy.Version != 2 || policy.MFAMode != "all" {
		t.Fatalf("audit rollback %+v %v", policy, err)
	}
	// Concurrent edits from the same base version have exactly one winner/event.
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for _, mode := range []string{"off", "admins"} {
		wg.Add(1)
		go func(mode string) {
			defer wg.Done()
			_, err := service.Save(context.Background(), principal, proof, 0, TenantSecurityPolicyInput{MFAMode: mode, Version: 2})
			outcomes <- err
		}(mode)
	}
	wg.Wait()
	close(outcomes)
	winners := 0
	for err := range outcomes {
		if err == nil {
			winners++
		} else if !errors.Is(err, ErrTenantSecurityConflict) {
			t.Fatalf("concurrent save: %v", err)
		}
	}
	if winners != 1 {
		t.Fatalf("winners %d", winners)
	}
	if _, err := f.DB.Collection("tenant_security_events").InsertOne(f.Ctx, models.TenantSecurityEvent{ID: primitive.NewObjectID(), TenantID: other, ActorID: owner, Version: 99, AfterMode: "all"}); err != nil {
		t.Fatal(err)
	}
	history, err := service.History(f.Ctx, principal, "")
	if err != nil || len(history.Items) != 3 {
		t.Fatalf("history %+v %v", history, err)
	}
	for _, event := range history.Items {
		if event.TenantID != tenant || event.ActorID != owner || event.Action != "mfa_policy_changed" {
			t.Fatalf("unscoped history %+v", event)
		}
	}
	if _, err := service.History(f.Ctx, principal, "invalid"); !errors.Is(err, ErrTenantSecurityInvalid) {
		t.Fatalf("invalid cursor: %v", err)
	}
}

func TestTenantSecurityMongoPlanGatesRequirement(t *testing.T) {
	f := testmongo.New(t)
	t.Setenv("TENANT_JWT_SECRET", strings.Repeat("policy-test-key", 4))
	owner, tenant := primitive.NewObjectID(), primitive.NewObjectID()
	service := NewTenantSecurityService(f.DB, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	for collection, doc := range map[string]any{
		"users":              models.User{ID: owner, Email: "owner@example.test", IsActive: true, MFA: models.ManagementMFAState{Enabled: true, Version: 3}},
		"tenants":            models.Tenant{ID: tenant, Slug: "company", IsActive: true},
		"tenant_memberships": models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: owner, Roles: []string{models.TenantRoleOwner}, Status: models.MembershipStatusActive},
	} {
		if _, err := f.DB.Collection(collection).InsertOne(f.Ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
	proof := models.ManagementAuthEvidence{MFAVersion: 3, MFAVerified: true}
	tokens, err := utils.GenerateTenantTokens(owner.Hex(), "owner@example.test", tenant.Hex(), "", []string{models.TenantRoleOwner}, "tenant", proof)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := utils.ParseTenantRefreshToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	principal := utils.ManagementPrincipalFromClaims(claims)
	sessions := repositories.NewAuthSessionRepositoryWithCollection(f.DB.Collection("auth_sessions"))
	if err := NewAuthSessionService(sessions).Start(f.Ctx, AuthSessionStart{ManagementAuthEvidence: proof, Identity: "management", FamilyID: claims.FamilyID, RefreshTokenID: claims.ID, Scope: claims.Scope, UserID: claims.UserID, TenantID: claims.TenantID, ExpiresAt: time.Unix(tokens.RTExpires, 0)}); err != nil {
		t.Fatal(err)
	}
	setPlan := func(plan string) {
		t.Helper()
		if _, err := f.DB.Collection("tenants").UpdateOne(f.Ctx, bson.M{"_id": tenant}, bson.M{"$set": bson.M{"plan": plan}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "all"}); !errors.Is(err, ErrPlanUpgradeRequired) {
		t.Fatalf("starter enabled a requirement: %v", err)
	}
	setPlan(models.PlanPro)
	if _, err := service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "all"}); err != nil {
		t.Fatal(err)
	}
	// A downgrade keeps protection on, rejects changing it, and allows turning it off.
	setPlan(models.PlanStarter)
	policy, plan, err := service.Get(f.Ctx, principal)
	if err != nil || policy.MFAMode != "all" || plan.Key != models.PlanStarter {
		t.Fatalf("after downgrade %+v %+v %v", policy, plan, err)
	}
	if _, err := service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "admins", Version: 1}); !errors.Is(err, ErrPlanUpgradeRequired) {
		t.Fatalf("starter changed a requirement: %v", err)
	}
	if policy, err = service.Save(f.Ctx, principal, proof, 0, TenantSecurityPolicyInput{MFAMode: "off", Version: 1}); err != nil || policy.MFAMode != "off" {
		t.Fatalf("starter could not turn off: %+v %v", policy, err)
	}
}
