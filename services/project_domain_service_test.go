package services

import (
	"context"
	"errors"
	"testing"

	"github.com/osmansam/autotableGo/models"
)

func TestDomainManagementRoleMatrix(t *testing.T) {
	actor := models.ManagementAuthorizationSubject{UserID: "user", TenantID: "tenant", TokenRoles: []string{models.ProjectRoleAdmin}}
	target := models.ManagementAuthorizationTarget{TenantID: "tenant", ProjectID: "project"}
	for _, role := range []string{models.ProjectRoleAdmin, models.ProjectRoleDeveloper, models.ProjectRoleEditor, models.ProjectRoleViewer, models.ProjectRoleSupport, "unknown"} {
		for _, permission := range []ManagementPermission{PermissionProjectDomainsRead, PermissionProjectDomainsManage} {
			snapshot := activeCollaborationSnapshot([]string{models.TenantRoleOwner}, []string{role})
			err := AuthorizeManagementSnapshot(actor, target, permission, snapshot)
			want := role != "unknown" && (permission == PermissionProjectDomainsRead || role == models.ProjectRoleAdmin)
			if (err == nil) != want {
				t.Errorf("role=%s permission=%s err=%v", role, permission, err)
			}
			snapshot.ProjectMembership.Status = models.MembershipStatusDisabled
			if err = AuthorizeManagementSnapshot(actor, target, permission, snapshot); !errors.Is(err, ErrManagementForbidden) {
				t.Fatal("disabled membership authorized domain operation")
			}
		}
	}
	if err := AuthorizeManagementSnapshot(actor, target, PermissionProjectDomainsManage, activeCollaborationSnapshot([]string{models.TenantRoleOwner}, nil)); !errors.Is(err, ErrManagementForbidden) {
		t.Fatal("tenant role substituted for project domain permission")
	}
}

func TestDomainManagementServiceRejectsBeforePersistence(t *testing.T) {
	a := NewManagementAuthorizationService(collaborationSnapshotRepository{activeCollaborationSnapshot([]string{models.TenantRoleMember}, []string{models.ProjectRoleAdmin})})
	config := models.ProjectDomainConfig{Enabled: true, Policy: models.DefaultDomainPolicy()}
	s := NewProjectDomainService(nil, a, ConfiguredDomainAllowance{Policy: config.Policy}, config)
	actor := models.ManagementAuthorizationSubject{UserID: "507f1f77bcf86cd799439010", TenantID: "507f1f77bcf86cd799439011"}
	target := models.ManagementAuthorizationTarget{TenantID: actor.TenantID, ProjectID: "507f1f77bcf86cd799439012"}
	if _, err := s.Add(context.Background(), actor, target, "https://example.com"); !errors.Is(err, ErrDomainInvalid) {
		t.Fatalf("invalid hostname reached persistence: %v", err)
	}
	target.TenantID = "507f1f77bcf86cd799439013"
	if _, err := s.Add(context.Background(), actor, target, "example.com"); !errors.Is(err, ErrManagementForbidden) {
		t.Fatalf("cross-tenant subject accepted: %v", err)
	}
}
