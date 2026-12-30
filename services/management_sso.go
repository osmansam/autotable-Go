package services

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

type ManagementSSOService struct {
	db                *mongo.Database
	settings          SSOSettings
	httpClientFactory func(ssoEndpointPolicy) (*http.Client, func())
}

func NewManagementSSOService(db *mongo.Database, settings SSOSettings) *ManagementSSOService {
	return &ManagementSSOService{db: db, settings: settings}
}
func (s *ManagementSSOService) Available() bool { return s.settings.Validate() == nil }
func (s *ManagementSSOService) Config(ctx context.Context, tenant primitive.ObjectID) (*models.ManagementSSOConnection, error) {
	var connection models.ManagementSSOConnection
	err := s.db.Collection("management_sso_connections").FindOne(ctx, bson.M{"tenantId": tenant}).Decode(&connection)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, nil
	}
	return &connection, err
}

type SSOConfigInput struct {
	Issuer       string `json:"issuer"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	Enabled      bool   `json:"enabled"`
	Version      int64  `json:"version"`
}

func (s *ManagementSSOService) withAccount(ctx context.Context, user, tenant primitive.ObjectID, permission ManagementPermission, fn func(context.Context, models.ManagementMembershipSnapshot) error) error {
	actor := models.ManagementAuthorizationSubject{UserID: user.Hex(), TenantID: tenant.Hex()}
	target := models.ManagementAuthorizationTarget{TenantID: tenant.Hex()}
	return repositories.NewManagementCollaborationRepository(s.db).WithAuthorizationTransaction(ctx, actor, target, func(tx context.Context, snapshot models.ManagementMembershipSnapshot) error {
		if err := AuthorizeManagementSnapshot(actor, target, permission, snapshot); err != nil {
			return err
		}
		return fn(tx, snapshot)
	})
}
func (s *ManagementSSOService) SaveConfig(ctx context.Context, user, tenant primitive.ObjectID, input SSOConfigInput) (*models.ManagementSSOConnection, error) {
	if !s.Available() {
		return nil, ErrSSOUnavailable
	}
	input.Issuer = strings.TrimSpace(input.Issuer)
	input.ClientID = strings.TrimSpace(input.ClientID)
	if input.Issuer == "" || len(input.Issuer) > 2048 || input.ClientID == "" || len(input.ClientID) > 512 || len(input.ClientSecret) > 8192 || input.Version < 0 {
		return nil, ErrSSOInvalid
	}
	old, err := s.Config(ctx, tenant)
	if err != nil {
		return nil, err
	}
	next := models.ManagementSSOConnection{ID: primitive.NewObjectID(), TenantID: tenant, Issuer: input.Issuer, ClientID: input.ClientID, Enabled: input.Enabled, Version: 1, UpdatedAt: time.Now().UTC()}
	if old != nil {
		if old.Version != input.Version || old.Issuer != input.Issuer || old.ClientID != input.ClientID {
			return nil, ErrSSOInvalid
		}
		next.ID = old.ID
		next.Version = old.Version + 1
		next.Secret = old.Secret
	} else if input.Version != 0 {
		return nil, ErrSSOInvalid
	}
	if input.ClientSecret != "" {
		next.Secret, err = sealSSO(input.ClientSecret, s.settings.EncryptionKey, "connection:"+next.ID.Hex())
		if err != nil {
			return nil, err
		}
	}
	if next.Secret == "" {
		return nil, ErrSSOInvalid
	}
	hosts := make(map[string]bool)
	for _, host := range s.settings.AllowedHosts {
		hosts[host] = true
	}
	if err := (ssoEndpointPolicy{hosts: hosts}).validate(next.Issuer); err != nil {
		return nil, err
	}
	if next.Enabled {
		_, cleanup, err := s.provider(ctx, &next)
		if err != nil {
			return nil, err
		}
		cleanup()
	}
	err = s.withAccount(ctx, user, tenant, PermissionTenantSSOManage, func(tx context.Context, _ models.ManagementMembershipSnapshot) error {
		if old == nil {
			_, err := s.db.Collection("management_sso_connections").InsertOne(tx, next)
			return err
		}
		result, err := s.db.Collection("management_sso_connections").ReplaceOne(tx, bson.M{"_id": old.ID, "tenantId": tenant, "version": input.Version}, next)
		if err != nil {
			return err
		}
		if result.MatchedCount != 1 {
			return ErrSSOInvalid
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return &next, nil
}
func (s *ManagementSSOService) RemoveConfig(ctx context.Context, user, tenant primitive.ObjectID) error {
	return s.withAccount(ctx, user, tenant, PermissionTenantSSOManage, func(tx context.Context, _ models.ManagementMembershipSnapshot) error {
		if _, err := s.db.Collection("management_sso_connections").DeleteOne(tx, bson.M{"tenantId": tenant}); err != nil {
			return err
		}
		_, err := s.db.Collection("management_sso_identities").DeleteMany(tx, bson.M{"tenantId": tenant})
		return err
	})
}
func (s *ManagementSSOService) Linked(ctx context.Context, user, tenant primitive.ObjectID) (bool, error) {
	err := s.db.Collection("management_sso_identities").FindOne(ctx, bson.M{"userId": user, "tenantId": tenant}).Err()
	if errors.Is(err, mongo.ErrNoDocuments) {
		return false, nil
	}
	return err == nil, err
}
func (s *ManagementSSOService) Unlink(ctx context.Context, user, tenant primitive.ObjectID, evidence models.ManagementAuthEvidence, accountVersion int64) error {
	return s.withAccount(ctx, user, tenant, PermissionTenantAccountRead, func(tx context.Context, _ models.ManagementMembershipSnapshot) error {
		if _, err := s.account(tx, user, evidence, accountVersion); err != nil {
			return err
		}
		_, err := s.db.Collection("management_sso_identities").DeleteOne(tx, bson.M{"tenantId": tenant, "userId": user})
		return err
	})
}
func (s *ManagementSSOService) provider(ctx context.Context, c *models.ManagementSSOConnection) (*ssoOIDC, func(), error) {
	if !s.Available() {
		return nil, func() {}, ErrSSOUnavailable
	}
	secret, err := openSSO(c.Secret, s.settings.EncryptionKey, "connection:"+c.ID.Hex())
	if err != nil {
		return nil, func() {}, err
	}
	hosts := make(map[string]bool)
	for _, host := range s.settings.AllowedHosts {
		hosts[host] = true
	}
	factory := s.httpClientFactory
	if factory == nil {
		factory = newSSOHTTPClient
	}
	client, cleanup := factory(ssoEndpointPolicy{hosts: hosts})
	provider, err := discoverSSOOIDC(ctx, s.settings, c.Issuer, c.ClientID, secret, client)
	if err != nil {
		cleanup()
		return nil, func() {}, err
	}
	return provider, cleanup, nil
}
func (s *ManagementSSOService) liveConnection(ctx context.Context, flow models.ManagementSSOFlow) (*models.ManagementSSOConnection, error) {
	var c models.ManagementSSOConnection
	err := s.db.Collection("management_sso_connections").FindOne(ctx, bson.M{"_id": flow.ConnectionID, "tenantId": flow.TenantID, "version": flow.ConnectionVersion, "enabled": true}).Decode(&c)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrSSOInvalid
	}
	return &c, err
}
func (s *ManagementSSOService) account(ctx context.Context, id primitive.ObjectID, e models.ManagementAuthEvidence, version int64) (*models.User, error) {
	user, err := repositories.NewManagementAccountRepository(s.db).GetByID(ctx, id)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, ErrSSOInvalid
	}
	if err != nil {
		return nil, err
	}
	if !user.IsActive || user.AccountVersion != version || user.MFA.Version != e.MFAVersion || user.MFA.Enabled != e.MFAVerified {
		return nil, ErrSSOInvalid
	}
	return user, nil
}
func (s *ManagementSSOService) linkedSessionValid(ctx context.Context, flow models.ManagementSSOFlow) error {
	user, err := s.account(ctx, flow.UserID, flow.Evidence, flow.AccountVersion)
	if err != nil {
		return err
	}
	return repositories.NewAuthSessionRepositoryWithCollection(s.db.Collection("auth_sessions")).ValidateManagementFamily(ctx, models.ManagementPrincipal{ManagementAuthEvidence: flow.Evidence, UserID: user.ID.Hex(), TenantID: flow.TenantID.Hex(), FamilyID: flow.FamilyID, Scope: "tenant"}, time.Now())
}

type SSOStartResult struct {
	AuthorizationURL string `json:"authorizationUrl"`
	Browser          string `json:"-"`
}

// Link proof comes only from a freshly reauthenticated management principal.
func (s *ManagementSSOService) Start(ctx context.Context, tenantSlug string, link *models.ManagementPrincipal, accountVersion int64) (SSOStartResult, error) {
	if !s.Available() {
		return SSOStartResult{}, ErrSSOUnavailable
	}
	var tenant models.Tenant
	if err := s.db.Collection("tenants").FindOne(ctx, bson.M{"slug": strings.TrimSpace(tenantSlug), "isActive": true}).Decode(&tenant); err != nil {
		return SSOStartResult{}, ErrSSOUnavailable
	}
	connection, err := s.Config(ctx, tenant.ID)
	if err != nil {
		return SSOStartResult{}, err
	}
	if connection == nil || !connection.Enabled {
		return SSOStartResult{}, ErrSSOUnavailable
	}
	state, err := ssoRandom()
	if err != nil {
		return SSOStartResult{}, err
	}
	browser, err := ssoRandom()
	if err != nil {
		return SSOStartResult{}, err
	}
	nonce, err := ssoRandom()
	if err != nil {
		return SSOStartResult{}, err
	}
	verifier, err := ssoRandom()
	if err != nil {
		return SSOStartResult{}, err
	}
	flow := models.ManagementSSOFlow{ID: ssoHash(state), BrowserHash: ssoHash(browser), Kind: "login", TenantID: tenant.ID, ConnectionID: connection.ID, ConnectionVersion: connection.Version, ExpiresAt: time.Now().Add(5 * time.Minute)}
	if link != nil {
		if link.TenantID != tenant.ID.Hex() || link.Scope != "tenant" || link.ProjectID != "" {
			return SSOStartResult{}, ErrSSOInvalid
		}
		flow.Kind = "link"
		flow.UserID, err = primitive.ObjectIDFromHex(link.UserID)
		if err != nil {
			return SSOStartResult{}, ErrSSOInvalid
		}
		flow.FamilyID = link.FamilyID
		flow.Evidence = link.ManagementAuthEvidence
		flow.AccountVersion = accountVersion
		if err := s.linkedSessionValid(ctx, flow); err != nil {
			return SSOStartResult{}, err
		}
	}
	plain, _ := json.Marshal(struct{ Nonce, Verifier string }{nonce, verifier})
	flow.Secrets, err = sealSSO(string(plain), s.settings.EncryptionKey, "flow:"+flow.ID)
	if err != nil {
		return SSOStartResult{}, err
	}
	provider, cleanup, err := s.provider(ctx, connection)
	if err != nil {
		return SSOStartResult{}, err
	}
	defer cleanup()
	if _, err := s.db.Collection("management_sso_flows").InsertOne(ctx, flow); err != nil {
		return SSOStartResult{}, err
	}
	return SSOStartResult{AuthorizationURL: provider.authorizationURL(state, nonce, verifier), Browser: browser}, nil
}
func validSSOHandle(value string) bool {
	return len(value) == 43 && !strings.ContainsAny(value, " /+=\r\n")
}
func (s *ManagementSSOService) Callback(ctx context.Context, state, browser, code string) (string, error) {
	if !s.Available() {
		return "", ErrSSOUnavailable
	}
	if !validSSOHandle(state) || !validSSOHandle(browser) {
		return "", ErrSSOInvalid
	}
	var flow models.ManagementSSOFlow
	// Consume before exchanging a code. Network failures require a new login, not a replay.
	err := s.db.Collection("management_sso_flows").FindOneAndDelete(ctx, bson.M{"_id": ssoHash(state), "browserHash": ssoHash(browser), "expiresAt": bson.M{"$gt": time.Now()}, "kind": bson.M{"$in": bson.A{"login", "link"}}}).Decode(&flow)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", ErrSSOInvalid
	}
	if err != nil {
		return "", err
	}
	connection, err := s.liveConnection(ctx, flow)
	if err != nil {
		return "", err
	}
	plain, err := openSSO(flow.Secrets, s.settings.EncryptionKey, "flow:"+flow.ID)
	if err != nil {
		return "", err
	}
	var secrets struct{ Nonce, Verifier string }
	if json.Unmarshal([]byte(plain), &secrets) != nil {
		return "", ErrSSOInvalid
	}
	provider, cleanup, err := s.provider(ctx, connection)
	if err != nil {
		return "", err
	}
	defer cleanup()
	subject, err := provider.verify(ctx, code, secrets.Nonce, secrets.Verifier)
	if err != nil {
		return "", err
	}
	if flow.Kind == "link" {
		err = s.withAccount(ctx, flow.UserID, flow.TenantID, PermissionTenantAccountRead, func(tx context.Context, _ models.ManagementMembershipSnapshot) error {
			if _, err := s.liveConnection(tx, flow); err != nil {
				return err
			}
			if err := s.linkedSessionValid(tx, flow); err != nil {
				return err
			}
			identity := models.ManagementSSOIdentity{ID: primitive.NewObjectID(), UserID: flow.UserID, TenantID: flow.TenantID, ConnectionID: flow.ConnectionID, Subject: subject, CreatedAt: time.Now().UTC()}
			if _, err := s.db.Collection("management_sso_identities").InsertOne(tx, identity); err != nil {
				return err
			}
			flow.IdentityID = identity.ID
			return nil
		})
		if mongo.IsDuplicateKeyError(err) {
			return "", ErrSSOInvalid
		}
		if err != nil {
			return "", err
		}
		flow.Kind = "linked"
	} else {
		var identity models.ManagementSSOIdentity
		err = s.db.Collection("management_sso_identities").FindOne(ctx, bson.M{"tenantId": flow.TenantID, "connectionId": flow.ConnectionID, "subject": subject}).Decode(&identity)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", ErrSSONotLinked
		}
		if err != nil {
			return "", err
		}
		user, err := repositories.NewManagementAccountRepository(s.db).GetByID(ctx, identity.UserID)
		if errors.Is(err, mongo.ErrNoDocuments) {
			return "", ErrSSONotLinked
		}
		if err != nil {
			return "", err
		}
		if !user.IsActive {
			return "", ErrSSONotLinked
		}
		flow.UserID = user.ID
		flow.AccountVersion = user.AccountVersion
		flow.IdentityID = identity.ID
		flow.Evidence = models.ManagementAuthEvidence{MFAVersion: user.MFA.Version, MFAVerified: user.MFA.Enabled}
		flow.Kind = "complete"
	}
	ticket, err := ssoRandom()
	if err != nil {
		return "", err
	}
	flow.ID = ssoHash(ticket)
	flow.Secrets = ""
	flow.ExpiresAt = time.Now().Add(5 * time.Minute)
	if _, err := s.db.Collection("management_sso_flows").InsertOne(ctx, flow); err != nil {
		return "", err
	}
	return ticket, nil
}

type SSOLoginResult struct {
	MFAEnrollmentRequired bool            `json:"mfaEnrollmentRequired"`
	Linked                bool            `json:"linked"`
	User                  *models.User    `json:"user,omitempty"`
	Tenant                models.Tenant   `json:"tenant"`
	AllTenants            []models.Tenant `json:"allTenants"`
	Roles                 []string        `json:"roles"`
}
type SSOSessionIssuer func(context.Context, *models.User, models.Tenant, []string, models.ManagementAuthEvidence) error

func (s *ManagementSSOService) Complete(ctx context.Context, ticket, browser, code string, issue SSOSessionIssuer) (SSOLoginResult, error) {
	var result SSOLoginResult
	if !s.Available() {
		return result, ErrSSOUnavailable
	}
	if !validSSOHandle(ticket) || !validSSOHandle(browser) {
		return result, ErrSSOInvalid
	}
	filter := bson.M{"_id": ssoHash(ticket), "browserHash": ssoHash(browser), "expiresAt": bson.M{"$gt": time.Now()}, "kind": bson.M{"$in": bson.A{"complete", "linked"}}}
	var flow models.ManagementSSOFlow
	if err := s.db.Collection("management_sso_flows").FindOne(ctx, filter).Decode(&flow); err != nil {
		if errors.Is(err, mongo.ErrNoDocuments) {
			return result, ErrSSOInvalid
		}
		return result, err
	}
	// Check captured versions before spending a one-time local factor.
	if _, err := s.account(ctx, flow.UserID, flow.Evidence, flow.AccountVersion); err != nil {
		return result, err
	}
	if _, err := s.liveConnection(ctx, flow); err != nil {
		return result, err
	}
	if flow.Kind == "complete" {
		actor := models.ManagementAuthorizationSubject{UserID: flow.UserID.Hex(), TenantID: flow.TenantID.Hex()}
		snapshot, err := repositories.NewManagementMembershipRepositoryWithDatabase(s.db).LoadManagementMembership(ctx, actor, models.ManagementAuthorizationTarget{TenantID: flow.TenantID.Hex()})
		if err != nil {
			return result, err
		}
		if _, err := CurrentManagementSessionRoles(snapshot, false); err != nil {
			return result, err
		}
		evidence, err := NewManagementMFAService(repositories.NewManagementMFARepository(s.db), ssoMFAKey()).Verify(ctx, flow.UserID, strings.TrimSpace(code))
		if err != nil {
			return result, err
		}
		if evidence.MFAVersion != flow.Evidence.MFAVersion || evidence.MFAVerified != flow.Evidence.MFAVerified {
			return result, ErrSSOInvalid
		}
	}
	err := s.withAccount(ctx, flow.UserID, flow.TenantID, PermissionTenantAccountRead, func(tx context.Context, snapshot models.ManagementMembershipSnapshot) error {
		user, err := s.account(tx, flow.UserID, flow.Evidence, flow.AccountVersion)
		if err != nil {
			return err
		}
		if _, err := s.liveConnection(tx, flow); err != nil {
			return err
		}
		if err := s.db.Collection("management_sso_identities").FindOne(tx, bson.M{"_id": flow.IdentityID, "tenantId": flow.TenantID, "connectionId": flow.ConnectionID, "userId": flow.UserID}).Err(); err != nil {
			return ErrSSOInvalid
		}
		var tenant models.Tenant
		if err := s.db.Collection("tenants").FindOne(tx, bson.M{"_id": flow.TenantID, "isActive": true}).Decode(&tenant); err != nil {
			return err
		}
		roles, err := CurrentManagementSessionRoles(snapshot, false)
		if err != nil {
			return err
		}
		filter["expiresAt"] = bson.M{"$gt": time.Now()}
		deleted, err := s.db.Collection("management_sso_flows").DeleteOne(tx, filter)
		if err != nil {
			return err
		}
		if deleted.DeletedCount != 1 {
			return ErrSSOInvalid
		}
		result = SSOLoginResult{Linked: flow.Kind == "linked", User: user, Tenant: tenant, AllTenants: []models.Tenant{tenant}, Roles: roles, MFAEnrollmentRequired: RequiresTenantMFAEnrollment(snapshot)}
		if result.Linked {
			return s.linkedSessionValid(tx, flow)
		}
		evidence := flow.Evidence
		evidence.SSOConnectionID = flow.ConnectionID.Hex()
		evidence.SSOConnectionVersion = flow.ConnectionVersion
		evidence.SSOIdentityID = flow.IdentityID.Hex()
		evidence.SSOAccountVersion = user.AccountVersion
		if issue == nil {
			return ErrSSOUnavailable
		}
		return issue(tx, user, tenant, roles, evidence)
	})
	return result, err
}

// Keep private key sourcing outside any serialized settings/config response.
// The existing MFA verifier retains its account-wide throttle and replay protection.

func ssoMFAKey() string { return os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY") }

// SSOSettingsFromEnvironment returns deployment configuration; never serialize it.
func SSOSettingsFromEnvironment() SSOSettings {
	hosts := strings.Split(os.Getenv("MANAGEMENT_SSO_ALLOWED_HOSTS"), ",")
	if len(hosts) == 1 && hosts[0] == "" {
		hosts = nil
	}
	for i := range hosts {
		hosts[i] = strings.ToLower(strings.TrimSpace(hosts[i]))
	}
	return SSOSettings{EncryptionKey: os.Getenv("MANAGEMENT_SSO_ENCRYPTION_KEY"), CallbackURL: os.Getenv("MANAGEMENT_SSO_CALLBACK_URL"), PanelURL: os.Getenv("MANAGEMENT_SSO_PANEL_URL"), AllowedHosts: hosts}
}
