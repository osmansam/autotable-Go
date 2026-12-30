package controllers

import (
	"context"
	"errors"
	"log"
	"net/http"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/responses"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/crypto/bcrypt"
)

func usersCollection() *mongo.Collection {
	return collaborationDatabase().Collection("users")
}

func tenantsCollection() *mongo.Collection {
	return collaborationDatabase().Collection("tenants")
}

func tenantMembershipsCollection() *mongo.Collection {
	return collaborationDatabase().Collection("tenant_memberships")
}

func projectMembershipsCollection() *mongo.Collection {
	return collaborationDatabase().Collection("project_memberships")
}

func projectsCollection() *mongo.Collection {
	return collaborationDatabase().Collection("projects")
}

// TenantRegisterInput represents the registration payload
type TenantRegisterInput struct {
	Email      string `json:"email" validate:"required,email"`
	Password   string `json:"password" validate:"required,min=8"`
	Name       string `json:"name" validate:"required"`
	TenantName string `json:"tenantName" validate:"required"`
	TenantSlug string `json:"tenantSlug" validate:"required"`
}

// TenantLoginInput represents the login payload
type TenantLoginInput struct {
	MFACode  string `json:"mfaCode,omitempty"`
	Email    string `json:"email" validate:"required,email"`
	Password string `json:"password" validate:"required"`
	TenantID string `json:"tenantId,omitempty"` // Optional: specify which tenant to login to
}

// ProjectSwitchInput represents switching to a project context
type ProjectSwitchInput struct {
	ProjectID string `json:"projectId" validate:"required"`
}

// TenantRegister creates a new user and tenant (organization)
func TenantRegister(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var input TenantRegisterInput
	if err := c.BodyParser(&input); err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Invalid request body",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	input.Email = models.NormalizeManagementEmail(input.Email)
	// Validate input
	if err := utils.ValidateStruct(input); err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Validation failed",
			Data:    &fiber.Map{"error": err},
		})
	}

	// Check if user already exists
	var existingUser models.User
	err := usersCollection().FindOne(ctx, managementEmailFilter(input.Email)).Decode(&existingUser)
	if err == nil {
		return c.Status(http.StatusConflict).JSON(responses.GeneralResponse{
			Status:  http.StatusConflict,
			Message: "User with this email already exists",
			Data:    nil,
		})
	}

	// Check if tenant slug is already taken
	var existingTenant models.Tenant
	err = tenantsCollection().FindOne(ctx, bson.M{"slug": input.TenantSlug}).Decode(&existingTenant)
	if err == nil {
		return c.Status(http.StatusConflict).JSON(responses.GeneralResponse{
			Status:  http.StatusConflict,
			Message: "Tenant slug already taken",
			Data:    nil,
		})
	}

	// Hash password
	hashedPassword, err := bcrypt.GenerateFromPassword([]byte(input.Password), bcrypt.DefaultCost)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to hash password",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	// Create user
	newUser := models.User{
		ID:        primitive.NewObjectID(),
		Email:     input.Email,
		Name:      input.Name,
		IsActive:  true,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	// Store user with hashed password (we'll add password field to the document)
	userDoc := bson.M{
		"_id":             newUser.ID,
		"email":           newUser.Email,
		"normalizedEmail": models.NormalizeManagementEmail(newUser.Email),
		"name":            newUser.Name,
		"password":        string(hashedPassword),
		"isActive":        newUser.IsActive,
		"createdAt":       newUser.CreatedAt,
		"updatedAt":       newUser.UpdatedAt,
	}

	_, err = usersCollection().InsertOne(ctx, userDoc)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to create user",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	// Create tenant
	newTenant := models.Tenant{
		ID:          primitive.NewObjectID(),
		Name:        input.TenantName,
		Slug:        input.TenantSlug,
		OwnerUserID: newUser.ID,
		IsActive:    true,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}

	_, err = tenantsCollection().InsertOne(ctx, newTenant)
	if err != nil {
		// Rollback: delete the user
		usersCollection().DeleteOne(ctx, bson.M{"_id": newUser.ID})
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to create tenant",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	// Create tenant membership with owner role
	tenantMembership := models.TenantMembership{
		ID:        primitive.NewObjectID(),
		TenantID:  newTenant.ID,
		UserID:    newUser.ID,
		Roles:     []string{models.TenantRoleOwner},
		Status:    models.MembershipStatusActive,
		CreatedBy: newUser.ID,
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}

	_, err = tenantMembershipsCollection().InsertOne(ctx, tenantMembership)
	if err != nil {
		// Rollback: delete tenant and user
		tenantsCollection().DeleteOne(ctx, bson.M{"_id": newTenant.ID})
		usersCollection().DeleteOne(ctx, bson.M{"_id": newUser.ID})
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to create tenant membership",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	// Generate tokens
	tokens, err := utils.GenerateTenantTokens(
		newUser.ID.Hex(),
		newUser.Email,
		newTenant.ID.Hex(),
		"", // No project yet
		[]string{models.TenantRoleOwner},
		string(models.RoleScopeTenant),
	)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to generate tokens",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}
	if err := startTenantAuthSession(ctx, tokens); err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status: http.StatusInternalServerError, Message: "Failed to create login session",
		})
	}

	return sendScopedAuthResponse(c, http.StatusCreated, "User and tenant created successfully", utils.TokenScopeTenant, tenantCookieTokens(tokens), &fiber.Map{
		"user": newUser, "tenant": newTenant, "roles": []string{models.TenantRoleOwner}, "allTenants": []models.Tenant{newTenant},
	})
}

// TenantLogin authenticates a user and provides tenant-scoped tokens
func TenantLogin(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var input TenantLoginInput
	if err := c.BodyParser(&input); err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Invalid request body",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	input.Email = models.NormalizeManagementEmail(input.Email)
	account, err := repositories.NewManagementAccountRepository(usersCollection().Database()).AuthenticatePassword(ctx, input.Email, []byte(input.Password))
	if err != nil {
		if errors.Is(err, repositories.ErrManagementAccountDisabled) {
			return c.Status(403).JSON(responses.GeneralResponse{Status: 403, Message: "User account is disabled"})
		}
		return c.Status(401).JSON(responses.GeneralResponse{Status: 401, Message: "Invalid credentials"})
	}
	userID, email := account.ID, account.Email
	evidence := models.ManagementAuthEvidence{MFAVersion: account.MFA.Version}
	if account.MFA.Enabled {
		evidence, err = managementMFAService().Verify(ctx, account.ID, input.MFACode)
		if err != nil {
			return managementMFAError(c, err)
		}
	}
	userDoc := bson.M{"name": account.Name}

	// Find user's tenant memberships
	cursor, err := tenantMembershipsCollection().Find(ctx, bson.M{
		"userId": userID,
		"status": models.MembershipStatusActive,
	})
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to fetch memberships",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}
	defer cursor.Close(ctx)

	var memberships []models.TenantMembership
	if err = cursor.All(ctx, &memberships); err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to decode memberships",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	if len(memberships) == 0 {
		return c.Status(http.StatusForbidden).JSON(responses.GeneralResponse{
			Status:  http.StatusForbidden,
			Message: "User has no active tenant memberships",
			Data:    nil,
		})
	}

	// If tenantID is specified, use that; otherwise use the first membership
	var selectedMembership models.TenantMembership
	if input.TenantID != "" {
		tenantOID, err := primitive.ObjectIDFromHex(input.TenantID)
		if err != nil {
			return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
				Status:  http.StatusBadRequest,
				Message: "Invalid tenant ID",
				Data:    &fiber.Map{"error": err.Error()},
			})
		}

		found := false
		for _, m := range memberships {
			if m.TenantID == tenantOID {
				selectedMembership = m
				found = true
				break
			}
		}

		if !found {
			return c.Status(http.StatusForbidden).JSON(responses.GeneralResponse{
				Status:  http.StatusForbidden,
				Message: "User is not a member of the specified tenant",
				Data:    nil,
			})
		}
	} else {
		selectedMembership = memberships[0]
	}

	// Get tenant details
	var tenant models.Tenant
	err = tenantsCollection().FindOne(ctx, bson.M{"_id": selectedMembership.TenantID}).Decode(&tenant)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to fetch tenant",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	if !tenant.IsActive {
		return c.Status(http.StatusForbidden).JSON(responses.GeneralResponse{
			Status:  http.StatusForbidden,
			Message: "Tenant is disabled",
			Data:    nil,
		})
	}

	// Generate tokens with tenant scope
	tokens, err := utils.GenerateTenantTokens(
		userID.Hex(),
		email,
		tenant.ID.Hex(),
		"", // No project context yet
		selectedMembership.Roles,
		string(models.RoleScopeTenant),
		evidence,
	)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to generate tokens",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}
	if err := startTenantAuthSession(ctx, tokens); err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status: http.StatusInternalServerError, Message: "Failed to create login session",
		})
	}

	// Get all tenants the user belongs to
	var tenantIDs []primitive.ObjectID
	for _, m := range memberships {
		tenantIDs = append(tenantIDs, m.TenantID)
	}

	var userTenants []models.Tenant
	tenantCursor, err := tenantsCollection().Find(ctx, bson.M{"_id": bson.M{"$in": tenantIDs}})
	if err == nil {
		tenantCursor.All(ctx, &userTenants)
		tenantCursor.Close(ctx)
	}

	return sendScopedAuthResponse(c, http.StatusOK, "Login successful", utils.TokenScopeTenant, tenantCookieTokens(tokens), &fiber.Map{
		"user": fiber.Map{
			"id":    userID.Hex(),
			"email": email,
			"name":  userDoc["name"],
		},
		"tenant":                tenant,
		"roles":                 selectedMembership.Roles,
		"allTenants":            userTenants,
		"mfaEnrollmentRequired": services.RequiresTenantMFAEnrollment(models.ManagementMembershipSnapshot{UserMFAEnabled: account.MFA.Enabled, TenantSecurityPolicy: tenant.SecurityPolicy, TenantMembership: &selectedMembership}),
	})
}

// SwitchToProject switches the user's context to a specific project
func SwitchToProject(c *fiber.Ctx) error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	var input ProjectSwitchInput
	if err := c.BodyParser(&input); err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Invalid request body",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	// Get current user from context (set by middleware)
	userID := c.Locals("tenantUserID").(string)
	tenantID := c.Locals("tenantID").(string)

	projectOID, err := primitive.ObjectIDFromHex(input.ProjectID)
	if err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Invalid project ID",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}

	userOID, _ := primitive.ObjectIDFromHex(userID)
	tenantOID, _ := primitive.ObjectIDFromHex(tenantID)

	// Verify project belongs to tenant
	var project models.Project
	err = projectsCollection().FindOne(ctx, bson.M{
		"_id":      projectOID,
		"tenantId": tenantOID,
	}).Decode(&project)
	if err != nil {
		return c.Status(http.StatusNotFound).JSON(responses.GeneralResponse{
			Status:  http.StatusNotFound,
			Message: "Project not found or does not belong to tenant",
			Data:    nil,
		})
	}

	if !project.IsActive {
		return c.Status(http.StatusForbidden).JSON(responses.GeneralResponse{
			Status:  http.StatusForbidden,
			Message: "Project is disabled",
			Data:    nil,
		})
	}

	// Check user's project membership
	var projectMembership models.ProjectMembership
	err = projectMembershipsCollection().FindOne(ctx, bson.M{
		"userId":    userOID,
		"projectId": projectOID,
		"status":    models.MembershipStatusActive,
	}).Decode(&projectMembership)
	if err != nil {
		return c.Status(http.StatusForbidden).JSON(responses.GeneralResponse{
			Status:  http.StatusForbidden,
			Message: "User is not a member of this project",
			Data:    nil,
		})
	}

	email := c.Locals("email").(string)
	principal, _ := middlewares.ManagementPrincipalFromContext(c)

	// Generate new tokens with project scope
	tokens, err := utils.GenerateTenantTokens(
		userID,
		email,
		tenantID,
		input.ProjectID,
		projectMembership.Roles,
		string(models.RoleScopeProject),
		principal.ManagementAuthEvidence,
	)
	if err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{
			Status:  http.StatusInternalServerError,
			Message: "Failed to generate tokens",
			Data:    &fiber.Map{"error": err.Error()},
		})
	}
	if err := startTenantAuthSession(ctx, tokens); err != nil {
		return c.Status(http.StatusInternalServerError).JSON(responses.GeneralResponse{Status: http.StatusInternalServerError, Message: "Failed to create project session"})
	}
	return sendProjectAuthResponse(c, http.StatusOK, "Switched to project context", project.TenantSlug, project.Slug, tenantCookieTokens(tokens), &fiber.Map{"project": project, "roles": projectMembership.Roles})
}

// TenantRefreshToken refreshes the access token using a valid refresh token
func TenantRefreshToken(c *fiber.Ctx) error {
	if !enforceAuthMutationOrigin(c) {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, tokens, err := rotateTenantCookieSession(c, ctx)
	if err != nil {
		utils.ClearAuthCookies(c, utils.TokenScopeTenant)
		return refreshErrorResponse(c, err)
	}
	return sendScopedAuthResponse(c, http.StatusOK, "Session refreshed successfully", utils.TokenScopeTenant, tenantCookieTokens(tokens), nil)
}

// TenantLogout logs out the user (client should discard tokens)
func TenantLogout(c *fiber.Ctx) error {
	if !enforceAuthMutationOrigin(c) {
		return nil
	}
	utils.ClearSSOCookie(c, "browser")
	utils.ClearSSOCookie(c, "completion")
	// In a stateless JWT system, logout is handled client-side by removing tokens
	// Here we can log the logout event for audit purposes
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	userID, _ := c.Locals("tenantUserID").(string)
	email, _ := c.Locals("email").(string)

	userOID, _ := primitive.ObjectIDFromHex(userID)

	auditUser := &models.AuditUser{
		ID:    userOID,
		Email: email,
	}

	ip := c.IP()
	userAgent := c.Get("User-Agent")

	// Tenant logout doesn't use project-specific audit logs (uses global tenant audit)
	if err := utils.LogLogout(ctx, "", "", auditUser, ip, userAgent); err != nil {
		log.Printf("Failed to log logout: %v", err)
	}
	if token := c.Cookies(utils.AuthCookieName(utils.TokenScopeTenant, "refresh")); token != "" {
		if claims, err := utils.ParseTenantRefreshToken(token); err == nil {
			_ = services.NewAuthSessionService(repositories.NewAuthSessionRepository()).RevokeFamily(ctx, claims.FamilyID)
		}
	}
	utils.ClearAuthCookies(c, utils.TokenScopeTenant)
	setAuthNoStoreHeaders(c)

	return c.Status(http.StatusOK).JSON(responses.GeneralResponse{
		Status:  http.StatusOK,
		Message: "Logged out successfully",
		Data:    nil,
	})
}

// GetCurrentUser returns the current authenticated tenant user's info
func GetCurrentUser(c *fiber.Ctx) error {
	setAuthNoStoreHeaders(c)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	userID := c.Locals("tenantUserID").(string)
	userOID, err := primitive.ObjectIDFromHex(userID)
	if err != nil {
		return c.Status(http.StatusBadRequest).JSON(responses.GeneralResponse{
			Status:  http.StatusBadRequest,
			Message: "Invalid user ID",
			Data:    nil,
		})
	}

	var user models.User
	err = usersCollection().FindOne(ctx, bson.M{"_id": userOID}).Decode(&user)
	if err != nil {
		return c.Status(http.StatusNotFound).JSON(responses.GeneralResponse{
			Status:  http.StatusNotFound,
			Message: "User not found",
			Data:    nil,
		})
	}

	tenantID, _ := c.Locals("tenantID").(string)
	projectID, _ := c.Locals("projectID").(string)
	snapshot, loadErr := loadManagementMembership(ctx, models.ManagementAuthorizationSubject{UserID: userID, TenantID: tenantID}, models.ManagementAuthorizationTarget{TenantID: tenantID, ProjectID: projectID})
	if loadErr != nil {
		return c.Status(503).JSON(responses.GeneralResponse{Status: 503, Message: "Management authorization is temporarily unavailable"})
	}
	roles, roleErr := services.CurrentManagementSessionRoles(snapshot, projectID != "")
	if roleErr != nil {
		return c.SendStatus(403)
	}
	c.Locals("roles", roles)

	return c.Status(http.StatusOK).JSON(responses.GeneralResponse{
		Status:  http.StatusOK,
		Message: "User retrieved successfully",
		Data: &fiber.Map{
			"user":      user,
			"tenantID":  c.Locals("tenantID"),
			"projectID": c.Locals("projectID"),
			"roles":     c.Locals("roles"),
			"roleScope": c.Locals("roleScope"),
		},
	})
}

func managementEmailFilter(email string) bson.M { return repositories.ManagementEmailLookup(email) }
