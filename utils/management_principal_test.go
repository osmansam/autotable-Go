package utils

import (
	"github.com/golang-jwt/jwt/v5"
	"github.com/osmansam/autotableGo/models"
	"reflect"
	"testing"
)

func TestManagementPrincipalRetainsSignedEvidenceAndCopiesRoles(t *testing.T) {
	claims := &TenantTokenClaims{ManagementAuthEvidence: models.ManagementAuthEvidence{MFAVersion: 7, MFAVerified: true, SSOConnectionID: "connection", SSOConnectionVersion: 3, SSOIdentityID: "identity", SSOAccountVersion: 2}, UserID: "user", Email: "owner@example.test", TenantID: "tenant", ProjectID: "project", Scope: "project", RoleScope: "project", Roles: []string{"project_viewer"}, FamilyID: "family", RegisteredClaims: jwt.RegisteredClaims{ID: "token"}}
	principal := ManagementPrincipalFromClaims(claims)
	if principal.ManagementAuthEvidence != claims.ManagementAuthEvidence || principal.UserID != claims.UserID || principal.Email != claims.Email || principal.TenantID != claims.TenantID || principal.ProjectID != claims.ProjectID || principal.Scope != claims.Scope || principal.RoleScope != claims.RoleScope || principal.TokenID != claims.ID || principal.FamilyID != claims.FamilyID || !reflect.DeepEqual(principal.TokenRoles, claims.Roles) {
		t.Fatalf("principal dropped signed fields: %+v", principal)
	}
	principal.TokenRoles[0] = "project_admin"
	if claims.Roles[0] != "project_viewer" {
		t.Fatal("principal aliases mutable claims roles")
	}
}
