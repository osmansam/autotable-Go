package utils

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TenantTokenClaims represents the claims stored in a tenant user JWT
type TenantTokenClaims struct {
	models.ManagementAuthEvidence
	UserID    string   `json:"user_id"`
	Email     string   `json:"email"`
	TenantID  string   `json:"tenant_id"`
	ProjectID string   `json:"project_id,omitempty"` // Optional, for project-scoped operations
	Roles     []string `json:"roles"`                // Can be tenant or project roles
	RoleScope string   `json:"role_scope"`           // "tenant" or "project"
	TokenType string   `json:"token_type"`
	Scope     string   `json:"scope"`
	FamilyID  string   `json:"family_id"`
	jwt.RegisteredClaims
}

// ManagementPrincipalFromClaims copies all signed management authentication
// evidence. Call only after verifying token type, audience and endpoint scope.
func ManagementPrincipalFromClaims(claims *TenantTokenClaims) models.ManagementPrincipal {
	if claims == nil {
		return models.ManagementPrincipal{}
	}
	return models.ManagementPrincipal{
		ManagementAuthEvidence: claims.ManagementAuthEvidence,
		UserID:                 claims.UserID, Email: claims.Email, TenantID: claims.TenantID, ProjectID: claims.ProjectID,
		Scope: claims.Scope, RoleScope: claims.RoleScope, TokenRoles: append([]string(nil), claims.Roles...),
		TokenID: claims.ID, FamilyID: claims.FamilyID,
	}
}

const TenantTokenAudience = "autoapi-tenant"

func tenantJWTSecret() ([]byte, error) {
	value := os.Getenv("TENANT_JWT_SECRET")
	if strings.TrimSpace(value) == "" {
		return nil, errors.New("TENANT_JWT_SECRET not set in environment")
	}
	return []byte(value), nil
}

// TenantTokenDetails holds both access and refresh tokens for tenant users
type TenantTokenDetails struct {
	AccessToken  string
	RefreshToken string
	ATExpires    int64
	RTExpires    int64
}

// GenerateTenantTokens generates access and refresh tokens for a tenant user
// For tenant-level access, pass empty string for projectID
// For project-level access, pass the projectID
func GenerateTenantTokens(userID, email, tenantID, projectID string, roles []string, roleScope string, evidence ...models.ManagementAuthEvidence) (*TenantTokenDetails, error) {
	return GenerateTenantTokensForFamily(userID, email, tenantID, projectID, roles, roleScope, uuid.NewString(), evidence...)
}

func GenerateTenantTokensForFamily(userID, email, tenantID, projectID string, roles []string, roleScope, familyID string, evidence ...models.ManagementAuthEvidence) (*TenantTokenDetails, error) {
	authEvidence := models.ManagementAuthEvidence{}
	if len(evidence) > 0 {
		authEvidence = evidence[0]
	}
	secret, err := tenantJWTSecret()
	if err != nil {
		return nil, err
	}

	td := &TenantTokenDetails{}
	td.ATExpires = time.Now().Add(time.Hour * 24).Unix()     // 24 hours
	td.RTExpires = time.Now().Add(time.Hour * 24 * 7).Unix() // 7 days
	scope := TokenScopeTenant
	if roleScope == string(models.RoleScopeProject) {
		scope = TokenScopeProject
	}

	// Access Token
	atClaims := TenantTokenClaims{
		ManagementAuthEvidence: authEvidence,
		UserID:                 userID,
		Email:                  email,
		TenantID:               tenantID,
		ProjectID:              projectID,
		Roles:                  roles,
		RoleScope:              roleScope,
		TokenType:              TokenTypeAccess,
		Scope:                  scope,
		FamilyID:               familyID,
		RegisteredClaims: jwt.RegisteredClaims{
			Audience:  jwt.ClaimStrings{TenantTokenAudience},
			ExpiresAt: jwt.NewNumericDate(time.Unix(td.ATExpires, 0)),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	at := jwt.NewWithClaims(jwt.SigningMethodHS256, atClaims)
	accessToken, err := at.SignedString(secret)
	if err != nil {
		return nil, err
	}
	td.AccessToken = accessToken

	// Refresh Token
	rtClaims := TenantTokenClaims{
		ManagementAuthEvidence: authEvidence,
		UserID:                 userID,
		Email:                  email,
		TenantID:               tenantID,
		ProjectID:              projectID,
		Roles:                  roles,
		RoleScope:              roleScope,
		TokenType:              TokenTypeRefresh,
		Scope:                  scope,
		FamilyID:               familyID,
		RegisteredClaims: jwt.RegisteredClaims{
			Audience:  jwt.ClaimStrings{TenantTokenAudience},
			ExpiresAt: jwt.NewNumericDate(time.Unix(td.RTExpires, 0)),
			ID:        uuid.NewString(),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	rt := jwt.NewWithClaims(jwt.SigningMethodHS256, rtClaims)
	refreshToken, err := rt.SignedString(secret)
	if err != nil {
		return nil, err
	}
	td.RefreshToken = refreshToken

	return td, nil
}

// ParseTenantToken validates and parses a tenant user JWT token
func ParseTenantToken(tokenString string) (*TenantTokenClaims, error) {
	return parseTenantToken(tokenString, TokenTypeAccess)
}

func ParseTenantRefreshToken(tokenString string) (*TenantTokenClaims, error) {
	return parseTenantToken(tokenString, TokenTypeRefresh)
}

func parseTenantToken(tokenString, expectedType string) (*TenantTokenClaims, error) {
	secret, err := tenantJWTSecret()
	if err != nil {
		return nil, err
	}

	token, err := jwt.ParseWithClaims(tokenString, &TenantTokenClaims{}, func(token *jwt.Token) (interface{}, error) {
		// Verify signing method
		if token.Method != jwt.SigningMethodHS256 {
			return nil, errors.New("unexpected signing method")
		}
		return secret, nil
	}, jwt.WithValidMethods([]string{"HS256"}), jwt.WithExpirationRequired(), jwt.WithIssuedAt(), jwt.WithAudience(TenantTokenAudience))

	if err != nil {
		return nil, err
	}

	claims, ok := token.Claims.(*TenantTokenClaims)
	if !ok || !token.Valid {
		return nil, errors.New("invalid token")
	}
	if claims.TokenType != expectedType {
		return nil, errors.New("invalid token type")
	}
	if claims.Scope != TokenScopeTenant && claims.Scope != TokenScopeProject {
		return nil, errors.New("invalid token scope")
	}
	if len(claims.Audience) != 1 || claims.Audience[0] != TenantTokenAudience {
		return nil, errors.New("invalid token audience")
	}
	if claims.ID == "" || claims.FamilyID == "" {
		return nil, errors.New("token identifiers are missing")
	}

	return claims, nil
}

// ValidateTenantMembership checks if user has active membership in the tenant
func ValidateTenantMembership(userID, tenantID primitive.ObjectID) ([]string, error) {
	// This will query the TenantMembership collection
	// Returns the user's roles in the tenant
	// Implementation will be in the controller
	return nil, errors.New("not implemented - use in controller")
}

// ValidateProjectMembership checks if user has active membership in the project
func ValidateProjectMembership(userID, tenantID, projectID primitive.ObjectID) ([]string, error) {
	// This will query the ProjectMembership collection
	// Returns the user's roles in the project
	// Implementation will be in the controller
	return nil, errors.New("not implemented - use in controller")
}

// MarshalJSON preserves the original string aud claim for existing consumers.
func (c TenantTokenClaims) MarshalJSON() ([]byte, error) {
	type wireClaims TenantTokenClaims
	audience := ""
	if len(c.Audience) == 1 {
		audience = c.Audience[0]
	}
	return json.Marshal(struct {
		wireClaims
		Audience string `json:"aud,omitempty"`
	}{wireClaims: wireClaims(c), Audience: audience})
}
