package middlewares

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"testing"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
)

type accountTestAuthorizer func(context.Context, services.ManagementAuthorizationSubject, services.ManagementAuthorizationTarget, services.ManagementPermission) error

func (f accountTestAuthorizer) Authorize(ctx context.Context, s services.ManagementAuthorizationSubject, target services.ManagementAuthorizationTarget, p services.ManagementPermission) error {
	return f(ctx, s, target, p)
}

func TestAccountOperationsRequireWritePermissionUnlessExplicitlyReadOnly(t *testing.T) {
	for _, operation := range []string{"ExecuteWorkflow", "ExecuteDynamicAPI", "GetTableSource", "GetPipeline", "CreateDynamicModelItem", "unknown future operation"} {
		if permission := accountOperationPermission(operation); permission != services.PermissionProjectSchemaWrite {
			t.Errorf("%s permits execution with read permission: %s", operation, permission)
		}
	}
	for _, operation := range []string{"GetAllDynamicModelItems", "GetDynamicModelItem", "ExportDynamicModelItems"} {
		if permission := accountOperationPermission(operation); permission != services.PermissionProjectConfigRead {
			t.Errorf("%s cannot be read by management readers: %s", operation, permission)
		}
	}
}

func TestAccountExecutionPreservesActivationChecks(t *testing.T) {
	for _, test := range []struct {
		operation, url string
		active         bool
	}{
		{"ExecuteDynamicAPI", "/?apiName=selected", false},
		{"ExecuteDynamicAPI", "/?apiName=selected", true},
		{"GetPipeline", "/?pipelineName=selected", false},
		{"GetPipeline", "/?pipelineName=selected", true},
		{"GetTableSource", "/?sourceType=workflow&workflowName=selected", false},
		{"GetTableSource", "/?sourceType=pipeline&pipelineName=selected", false},
		{"ExecuteWorkflow", "/?workflowName=selected", false},
	} {
		t.Run(test.operation+test.url+fmt.Sprint(test.active), func(t *testing.T) {
			container := &models.ContainerModel{DynamicApis: []models.DynamicApiModel{{Name: "selected", IsActive: test.active}}, Pipelines: []models.PipelineStage{{Name: "selected", IsActive: test.active}}, Workflows: []models.DynamicWorkflow{{Name: "selected", IsActive: test.active}}}
			app := fiber.New()
			app.Get("/", func(c *fiber.Ctx) error {
				if accountOperationEnabled(c, test.operation, container) {
					return c.SendStatus(204)
				}
				return c.SendStatus(403)
			})
			response, err := app.Test(httptest.NewRequest("GET", test.url, nil))
			if err != nil {
				t.Fatal(err)
			}
			if (response.StatusCode == 204) != test.active {
				t.Fatalf("status=%d active=%v", response.StatusCode, test.active)
			}
		})
	}
}

func TestAccountManagementBoundary(t *testing.T) {
	t.Cleanup(OverrideManagementSessionValidator(func(context.Context, models.ManagementPrincipal) error { return nil }))
	t.Setenv("JWT_SECRET", "project-test-secret")
	t.Setenv("TENANT_JWT_SECRET", "management-test-secret")
	management, err := utils.GenerateTenantTokens("operator", "a@b.com", "tenant", "project", []string{models.ProjectRoleAdmin}, string(models.RoleScopeProject))
	if err != nil {
		t.Fatal(err)
	}
	endUser, err := utils.GenerateTokens("person", "admin", "tenant", "project", "tenant", "project")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, token string
		denied      bool
		disabled    bool
		status      int
	}{
		{name: "anonymous", status: 401}, {name: "application token", token: endUser.AccessToken, status: 401},
		{name: "management", token: management.AccessToken, status: 204}, {name: "revoked membership", token: management.AccessToken, denied: true, status: 403},
		{name: "disabled operation", token: management.AccessToken, disabled: true, status: 403},
	} {
		t.Run(test.name, func(t *testing.T) {
			authorizer := accountTestAuthorizer(func(_ context.Context, _ services.ManagementAuthorizationSubject, target services.ManagementAuthorizationTarget, p services.ManagementPermission) error {
				if target.TenantID != "tenant" || target.ProjectID != "project" || p != services.PermissionProjectSchemaWrite {
					t.Fatalf("wrong target/permission: %#v %s", target, p)
				}
				if test.denied {
					return services.ErrManagementForbidden
				}
				return nil
			})
			app := fiber.New()
			app.Post("/", func(c *fiber.Ctx) error {
				return requireAccountManagement(c, "tenant", "project", services.PermissionProjectSchemaWrite, authorizer, !test.disabled)
			}, func(c *fiber.Ctx) error { return c.SendStatus(204) })
			request := httptest.NewRequest("POST", "/", nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			response, err := app.Test(request)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != test.status {
				t.Fatalf("status=%d want %d", response.StatusCode, test.status)
			}
		})
	}
	if !isProtectedAccountContainer(&models.ContainerModel{IsAuthContainer: true}) || !isProtectedAccountContainer(&models.ContainerModel{SchemaName: "role"}) || isProtectedAccountContainer(&models.ContainerModel{SchemaName: "products"}) {
		t.Fatal("incorrect protected collection selection")
	}
}

// A policy denial on account data must preserve the same machine-readable
// contract as strict management routes, regardless of credential transport.
func TestAccountManagementMFAEnrollmentResponse(t *testing.T) {
	t.Cleanup(OverrideManagementSessionValidator(func(context.Context, models.ManagementPrincipal) error { return nil }))
	t.Setenv("TENANT_JWT_SECRET", "account-policy-management-secret")
	t.Setenv("NODE_ENV", "development")
	token, err := utils.GenerateTenantTokens("operator", "owner@example.test", "tenant", "project", []string{models.ProjectRoleAdmin}, "project")
	if err != nil {
		t.Fatal(err)
	}
	for _, cookie := range []bool{false, true} {
		t.Run(fmt.Sprintf("cookie=%v", cookie), func(t *testing.T) {
			for _, permission := range []services.ManagementPermission{services.PermissionProjectConfigRead, services.PermissionProjectSchemaWrite} {
				snapshot := models.ManagementMembershipSnapshot{UserActive: true, TenantActive: true, ProjectActive: true, TenantSecurityPolicy: models.TenantSecurityPolicy{MFAMode: "all"}, TenantMembership: &models.TenantMembership{Status: models.MembershipStatusActive, Roles: []string{models.TenantRoleMember}}, ProjectMembership: &models.ProjectMembership{Status: models.MembershipStatusActive, Roles: []string{models.ProjectRoleAdmin}}}
				authorizer := accountTestAuthorizer(func(_ context.Context, subject services.ManagementAuthorizationSubject, target services.ManagementAuthorizationTarget, p services.ManagementPermission) error {
					return fmt.Errorf("account data authorization: %w", services.AuthorizeManagementSnapshot(subject, target, p, snapshot))
				})
				app := fiber.New()
				app.Get("/api/v1/:tenantSlug/:projectSlug/dynamic/auth", func(c *fiber.Ctx) error {
					return requireAccountManagement(c, "tenant", "project", permission, authorizer, true)
				}, func(c *fiber.Ctx) error {
					t.Error("policy denial reached protected data handler")
					return c.SendStatus(204)
				})
				request := httptest.NewRequest("GET", "/api/v1/acme/inventory/dynamic/auth", nil)
				if cookie {
					request.Header.Set("Cookie", utils.ManagementProjectAuthCookieName("acme", "inventory", "access")+"="+token.AccessToken)
				} else {
					request.Header.Set("Authorization", "Bearer "+token.AccessToken)
				}
				response, err := app.Test(request)
				if err != nil {
					t.Fatal(err)
				}
				var body struct {
					Status int
					Data   struct{ Code string }
				}
				err = json.NewDecoder(response.Body).Decode(&body)
				response.Body.Close()
				if err != nil || response.StatusCode != 403 || body.Status != 403 || body.Data.Code != "mfa_enrollment_required" || response.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("%s: status=%d cache=%q body=%+v decode=%v", permission, response.StatusCode, response.Header.Get("Cache-Control"), body, err)
				}
			}
		})
	}
}
