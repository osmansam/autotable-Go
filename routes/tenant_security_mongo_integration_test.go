//go:build integration

package routes

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/cookiejar"
	"strings"
	"testing"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"golang.org/x/crypto/bcrypt"
)

func TestTenantSecurityHTTPRestrictedAccountCanEnroll(t *testing.T) {
	f := newSSOHTTPFixture(t)
	ProjectRoutes(f.app)
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32)))
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", key)
	secret, err := utils.EncryptMFASecret("JBSWY3DPEHPK3PXP", key, f.user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	codes, hashes, err := utils.GenerateMFARecoveryCodes(f.user.Hex())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.mongo.DB.Collection("users").UpdateOne(f.mongo.Ctx, bson.M{"_id": f.user}, bson.M{"$set": bson.M{"mfa": models.ManagementMFAState{Enabled: true, Version: 1, Secret: secret, RecoveryHashes: hashes}}}); err != nil {
		t.Fatal(err)
	}
	if err := repositories.EnsureTenantSecurityIndexes(f.mongo.Ctx, f.mongo.DB); err != nil {
		t.Fatal(err)
	}
	member, project := primitive.NewObjectID(), primitive.NewObjectID()
	t.Cleanup(middlewares.OverrideManagementProjectResolver(func(c *fiber.Ctx) (string, string, error) {
		if c.Params("tenantSlug") != "company" || c.Params("projectSlug") != "inventory" {
			return "", "", fiber.ErrNotFound
		}
		return f.tenant.Hex(), project.Hex(), nil
	}))
	password, _ := bcrypt.GenerateFromPassword([]byte("member-password"), bcrypt.MinCost)
	for _, item := range []struct {
		collection string
		doc        any
	}{
		{"users", bson.M{"_id": member, "email": "member@example.test", "normalizedEmail": "member@example.test", "password": string(password), "isActive": true}},
		{"tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: f.tenant, UserID: member, Roles: []string{models.TenantRoleMember}, Status: models.MembershipStatusActive}},
		{"projects", models.Project{ID: project, TenantID: f.tenant, TenantSlug: "company", Slug: "inventory", Name: "Inventory", IsActive: true}},
		{"project_memberships", models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: f.tenant, ProjectID: project, UserID: member, Roles: []string{models.ProjectRoleViewer}, Status: models.MembershipStatusActive, Version: 1}},
	} {
		if _, err := f.mongo.DB.Collection(item.collection).InsertOne(f.mongo.Ctx, item.doc); err != nil {
			t.Fatal(err)
		}
	}
	newClient := func() *http.Client {
		jar, _ := cookiejar.New(nil)
		return &http.Client{Jar: jar, Timeout: 10 * time.Second}
	}
	owner, memberBrowser := newClient(), newClient()
	call := func(client *http.Client, method, path string, body any) (*http.Response, []byte) {
		t.Helper()
		content := ""
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			content = string(raw)
		}
		return f.call(t, client, method, path, content)
	}
	response, data := call(owner, "POST", "/api/v1/tenant/auth/login", bson.M{"email": "owner@example.test", "password": "current-password", "mfaCode": codes[0], "tenantId": f.tenant.Hex()})
	if response.StatusCode != 200 {
		t.Fatalf("owner login %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "POST", "/api/v1/tenant/auth/login", bson.M{"email": "member@example.test", "password": "member-password", "tenantId": f.tenant.Hex()})
	if response.StatusCode != 200 {
		t.Fatalf("member login %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "POST", "/api/v1/tenant/auth/switch-project", bson.M{"projectId": project.Hex()})
	if response.StatusCode != 200 {
		t.Fatalf("project session %d: %s", response.StatusCode, data)
	}
	response, data = call(owner, "PUT", "/api/v1/tenant/auth/security-policy", bson.M{"mfaMode": "all", "version": 0, "password": "current-password", "code": codes[1]})
	if response.StatusCode != 200 {
		t.Fatalf("policy save %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "GET", "/api/v1/tenant/auth/session", nil)
	if response.StatusCode != 200 || !strings.Contains(string(data), `"mfaEnrollmentRequired":true`) {
		t.Fatalf("restricted session %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "GET", "/api/v1/tenant/auth/me", nil)
	if response.StatusCode != 200 {
		t.Fatalf("restricted account %d: %s", response.StatusCode, data)
	}
	for _, path := range []string{"/api/v1/tenant/projects/", "/api/v1/company/inventory/tenant-auth/session"} {
		response, data = call(memberBrowser, "GET", path, nil)
		if response.StatusCode != 403 || !strings.Contains(string(data), "mfa_enrollment_required") {
			t.Fatalf("business gate %s %d: %s", path, response.StatusCode, data)
		}
	}
	response, data = call(memberBrowser, "GET", "/api/v1/tenant/auth/mfa", nil)
	if response.StatusCode != 200 {
		t.Fatalf("bootstrap status %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "POST", "/api/v1/tenant/auth/mfa/enroll", bson.M{"password": "member-password"})
	if response.StatusCode != 200 {
		t.Fatalf("enroll %d: %s", response.StatusCode, data)
	}
	var enrollment struct{ Data struct{ ID, Secret string } }
	if err := json.Unmarshal(data, &enrollment); err != nil {
		t.Fatal(err)
	}
	code, err := totp.GenerateCode(enrollment.Data.Secret, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	response, data = call(memberBrowser, "POST", "/api/v1/tenant/auth/mfa/confirm", bson.M{"enrollmentId": enrollment.Data.ID, "code": code})
	if response.StatusCode != 200 {
		t.Fatalf("confirm %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "GET", "/api/v1/tenant/auth/session", nil)
	if response.StatusCode != 200 || !strings.Contains(string(data), `"mfaEnrollmentRequired":false`) {
		t.Fatalf("enrolled session %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "POST", "/api/v1/tenant/auth/switch-project", bson.M{"projectId": project.Hex()})
	if response.StatusCode != 200 {
		t.Fatalf("enrolled project session %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "GET", "/api/v1/company/inventory/tenant-auth/session", nil)
	if response.StatusCode != 200 {
		t.Fatalf("enrolled project %d: %s", response.StatusCode, data)
	}
	response, data = call(memberBrowser, "GET", "/api/v1/tenant/auth/security-policy/history", nil)
	if response.StatusCode != 403 {
		t.Fatalf("member read owner history %d: %s", response.StatusCode, data)
	}
	response, data = call(owner, "PUT", "/api/v1/tenant/auth/security-policy", bson.M{"mfaMode": "off", "version": 1, "password": "current-password", "code": ""})
	if response.StatusCode != 401 || !strings.Contains(string(data), "mfa_required") {
		t.Fatalf("policy weakening skipped fresh factor %d: %s", response.StatusCode, data)
	}
	response, data = call(owner, "GET", "/api/v1/tenant/auth/security-policy/history", nil)
	if response.StatusCode != 200 || !strings.Contains(string(data), "mfa_policy_changed") || strings.Contains(string(data), "current-password") || strings.Contains(string(data), codes[1]) {
		t.Fatalf("history %d: %s", response.StatusCode, data)
	}
	// Loss of the enrollment key must block new requirements while preserving a
	// recovery-code path for an enrolled administrator to remove the requirement.
	t.Setenv("MANAGEMENT_MFA_ENCRYPTION_KEY", "")
	response, data = call(owner, "PUT", "/api/v1/tenant/auth/security-policy", bson.M{"mfaMode": "admins", "version": 1, "password": "current-password", "code": codes[2]})
	if response.StatusCode != 503 || !strings.Contains(string(data), "security_enrollment_unavailable") {
		t.Fatalf("missing key allowed requirement %d: %s", response.StatusCode, data)
	}
	response, data = call(owner, "PUT", "/api/v1/tenant/auth/security-policy", bson.M{"mfaMode": "off", "version": 1, "password": "current-password", "code": codes[3]})
	if response.StatusCode != 200 || !strings.Contains(string(data), `"mfaMode":"off"`) {
		t.Fatalf("recovery could not remove requirement without key %d: %s", response.StatusCode, data)
	}

}
