package services

import (
	"errors"
	"github.com/osmansam/autotableGo/models"
	"testing"
)

func TestTenantMFAPolicyUsesLiveTenantRoles(t *testing.T) {
	for _, tc := range []struct {
		mode              string
		roles             []string
		enabled, required bool
	}{
		{"", []string{models.TenantRoleOwner}, false, false},
		{"off", []string{models.TenantRoleOwner}, false, false},
		{"admins", []string{models.TenantRoleOwner}, false, true},
		{"admins", []string{models.TenantRoleAdmin}, false, true},
		{"admins", []string{models.TenantRoleMember}, false, false},
		{"all", []string{models.TenantRoleMember}, false, true},
		{"all", []string{models.TenantRoleAuditor}, true, false},
		{"invalid-stored-mode", []string{models.TenantRoleMember}, false, true},
	} {
		snapshot := models.ManagementMembershipSnapshot{UserActive: true, TenantActive: true, UserMFAEnabled: tc.enabled, TenantSecurityPolicy: models.TenantSecurityPolicy{MFAMode: tc.mode}, TenantMembership: &models.TenantMembership{Status: models.MembershipStatusActive, Roles: tc.roles}}
		if got := RequiresTenantMFAEnrollment(snapshot); got != tc.required {
			t.Errorf("mode=%q roles=%v enabled=%v required=%v", tc.mode, tc.roles, tc.enabled, got)
		}
	}
}
func TestRequiredTenantMFAKeepsEnrollmentAccessibleButBlocksBusinessPermissions(t *testing.T) {
	actor := models.ManagementAuthorizationSubject{UserID: "user", TenantID: "tenant", TokenRoles: []string{models.TenantRoleOwner}}
	target := models.ManagementAuthorizationTarget{TenantID: "tenant", ProjectID: "project"}
	snapshot := models.ManagementMembershipSnapshot{UserActive: true, TenantActive: true, ProjectActive: true, TenantSecurityPolicy: models.TenantSecurityPolicy{MFAMode: "all"}, TenantMembership: &models.TenantMembership{Status: models.MembershipStatusActive, Roles: []string{models.TenantRoleMember}}, ProjectMembership: &models.ProjectMembership{Status: models.MembershipStatusActive, Roles: []string{models.ProjectRoleViewer}}}
	if err := AuthorizeManagementSnapshot(actor, target, PermissionTenantAccountRead, snapshot); err != nil {
		t.Fatalf("bootstrap denied: %v", err)
	}
	for _, permission := range []ManagementPermission{PermissionTenantProjectsDiscover, PermissionProjectConfigRead} {
		if err := AuthorizeManagementSnapshot(actor, target, permission, snapshot); !errors.Is(err, ErrTenantMFAEnrollmentRequired) {
			t.Fatalf("business access %s = %v", permission, err)
		}
	}
	// Lack of a role still yields ordinary forbidden rather than an enrollment hint.
	if err := AuthorizeManagementSnapshot(actor, target, PermissionTenantProjectsDelete, snapshot); !errors.Is(err, ErrManagementForbidden) {
		t.Fatalf("stale token roles granted access: %v", err)
	}
	snapshot.UserMFAEnabled = true
	if err := AuthorizeManagementSnapshot(actor, target, PermissionProjectConfigRead, snapshot); err != nil {
		t.Fatalf("enrolled user denied: %v", err)
	}
	snapshot.TenantMembership.Status = models.MembershipStatusDisabled
	if err := AuthorizeManagementSnapshot(actor, target, PermissionTenantAccountRead, snapshot); !errors.Is(err, ErrManagementForbidden) {
		t.Fatalf("disabled member reached bootstrap: %v", err)
	}
}
