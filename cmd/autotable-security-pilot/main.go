//go:build integration

// A task-owned HTTPS browser pilot backend. It cannot be built normally, accepts
// only loopback infrastructure and a generated database, and never loads .env.
package main

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"regexp"
	"syscall"
	"time"

	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/routes"
	"github.com/osmansam/autotableGo/services"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
	"golang.org/x/crypto/bcrypt"
)

func must(err error) {
	if err != nil {
		panic(err)
	}
}
func main() {
	name := os.Getenv("COLLECTION_NAME")
	uri, err := url.Parse(os.Getenv("PILOT_MONGO_URI"))
	must(err)
	if !regexp.MustCompile(`^autotable_pilot_[a-f0-9]{24}$`).MatchString(name) || uri.Scheme != "mongodb" || uri.Hostname() != "127.0.0.1" || uri.Query().Get("replicaSet") == "" || len(os.Getenv("PILOT_CONTROL_KEY")) < 32 || len(os.Getenv("PILOT_REDIS_PASSWORD")) < 32 || os.Getenv("NODE_ENV") != "production" {
		log.Fatal("Refusing non-disposable pilot infrastructure")
	}
	for _, address := range []string{os.Getenv("PILOT_REDIS_ADDRESS"), os.Getenv("PILOT_LISTEN"), os.Getenv("PILOT_TLS_ADDRESS")} {
		host, _, err := net.SplitHostPort(address)
		if err != nil || host != "127.0.0.1" {
			log.Fatal("Pilot requires loopback listeners")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri.String()))
	must(err)
	must(client.Ping(ctx, nil))
	db := client.Database(name)
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = db.Drop(ctx)
		_ = client.Disconnect(ctx)
	}()
	defer configs.OverrideIntegrationDatabase(db)()
	configs.DB = client
	configs.RedisClient = redis.NewClient(&redis.Options{Addr: os.Getenv("PILOT_REDIS_ADDRESS"), Password: os.Getenv("PILOT_REDIS_PASSWORD")})
	defer configs.RedisClient.Close()
	must(configs.RedisClient.Ping(ctx).Err())
	ca, err := os.ReadFile(os.Getenv("PILOT_TLS_CA"))
	must(err)
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		log.Fatal("Invalid pilot CA")
	}
	service, err := services.NewLoopbackPilotSSOService(db, services.SSOSettingsFromEnvironment(), os.Getenv("PILOT_TLS_ADDRESS"), roots)
	must(err)
	defer controllers.OverridePilotSSOService(func() *services.ManagementSSOService { return service })()
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	app.Use(middlewares.SecurityHeaders())
	app.Get("/health", func(c *fiber.Ctx) error { return c.SendString("ready") })
	app.Use("/__pilot", func(c *fiber.Ctx) error {
		if c.Get("X-Pilot-Key") != os.Getenv("PILOT_CONTROL_KEY") {
			return c.SendStatus(403)
		}
		return c.Next()
	})
	var owner, tenant, otherTenant, project primitive.ObjectID
	app.Post("/__pilot/reset", func(c *fiber.Ctx) error {
		ctx, cancel := context.WithTimeout(c.UserContext(), 15*time.Second)
		defer cancel()
		must(db.Drop(ctx))
		must(configs.RedisClient.FlushDB(ctx).Err())
		owner, tenant, otherTenant, project = primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
		member := primitive.NewObjectID()
		now := time.Now().UTC()
		password, err := bcrypt.GenerateFromPassword([]byte(os.Getenv("PILOT_LOCAL_PASSWORD")), bcrypt.MinCost)
		must(err)
		insert := func(collection string, value any) {
			_, err := db.Collection(collection).InsertOne(ctx, value)
			must(err)
		}
		insert("users", bson.M{"_id": owner, "email": "owner@pilot.test", "normalizedEmail": "owner@pilot.test", "name": "Pilot Owner", "password": string(password), "isActive": true, "emailVerifiedAt": now, "createdAt": now, "updatedAt": now})
		insert("users", bson.M{"_id": member, "email": "member@pilot.test", "normalizedEmail": "member@pilot.test", "name": "Pilot Member", "password": string(password), "isActive": true, "emailVerifiedAt": now, "createdAt": now, "updatedAt": now})
		insert("tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: member, Roles: []string{models.TenantRoleMember}, Status: models.MembershipStatusActive, CreatedAt: now, UpdatedAt: now})
		insert("tenants", models.Tenant{ID: tenant, Name: "Security Pilot", Slug: "pilot", Plan: models.PlanEnterprise, OwnerUserID: owner, IsActive: true, CreatedAt: now, UpdatedAt: now})
		insert("tenants", models.Tenant{ID: otherTenant, Name: "Other Pilot", Slug: "other", Plan: models.PlanEnterprise, OwnerUserID: owner, IsActive: true, CreatedAt: now, UpdatedAt: now})
		for _, id := range []primitive.ObjectID{tenant, otherTenant} {
			insert("tenant_memberships", models.TenantMembership{ID: primitive.NewObjectID(), TenantID: id, UserID: owner, Roles: []string{models.TenantRoleOwner}, Status: models.MembershipStatusActive, CreatedAt: now, UpdatedAt: now})
		}
		insert("projects", models.Project{ID: project, TenantID: tenant, TenantSlug: "pilot", Name: "Pilot Inventory", Slug: "inventory", IsActive: true, CreatedAt: now, UpdatedAt: now})
		insert("project_memberships", models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, UserID: owner, Roles: []string{models.ProjectRoleAdmin}, Status: models.MembershipStatusActive, Version: 1, CreatedAt: now, UpdatedAt: now})
		insert("project_memberships", models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, UserID: member, Roles: []string{models.ProjectRoleViewer}, Status: models.MembershipStatusActive, Version: 1, CreatedAt: now, UpdatedAt: now})
		insert("management_collaboration_migrations", bson.M{"_id": "schema", "ready": true, "version": 1})
		must(repositories.EnsureCollaborationIndexes(ctx, db))
		must(repositories.EnsureManagementSSOIndexes(ctx, db))
		must(repositories.EnsureTenantSecurityIndexes(ctx, db))
		must(repositories.NewAuthSessionRepositoryWithCollection(db.Collection("auth_sessions")).EnsureIndexes(ctx))
		return c.JSON(fiber.Map{"userId": owner.Hex(), "tenantId": tenant.Hex(), "otherTenantId": otherTenant.Hex(), "projectId": project.Hex()})
	})
	app.Post("/__pilot/otp", func(c *fiber.Ctx) error {
		var body struct {
			Secret string `json:"secret"`
		}
		if c.BodyParser(&body) != nil || len(body.Secret) > 128 {
			return c.SendStatus(400)
		}
		code, err := totp.GenerateCode(body.Secret, time.Now())
		if err != nil {
			return c.SendStatus(400)
		}
		return c.JSON(fiber.Map{"code": code})
	})
	app.Post("/__pilot/revoke-membership", func(c *fiber.Ctx) error {
		_, err := db.Collection("tenant_memberships").UpdateOne(c.UserContext(), bson.M{"tenantId": tenant, "userId": owner}, bson.M{"$set": bson.M{"status": models.MembershipStatusDisabled}})
		must(err)
		return c.SendStatus(204)
	})
	routes.TenantAuthRoutes(app)
	routes.ProjectRoutes(app)
	routes.BrandingRoutes(app)
	routes.ContainerRoutes("api/v1/:tenantSlug/:projectSlug/container", app)
	routes.PageRoutes("api/v1/:tenantSlug/:projectSlug/page", app)
	routes.VisualComponentRoutes(app)
	routes.LocalizationRoutes(app)
	routes.IntegrationRoutes("api/v1/:tenantSlug/:projectSlug/integrations", app)
	fixture := map[string]string{"controlKey": os.Getenv("PILOT_CONTROL_KEY"), "apiAddress": "http://" + os.Getenv("PILOT_LISTEN"), "localPassword": os.Getenv("PILOT_LOCAL_PASSWORD")}
	content, err := json.Marshal(fixture)
	must(err)
	must(os.WriteFile(os.Getenv("PILOT_FIXTURE_FILE"), content, 0600))
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	defer signal.Stop(stop)
	go func() { <-stop; _ = app.ShutdownWithTimeout(5 * time.Second) }()
	if err := app.Listen(os.Getenv("PILOT_LISTEN")); err != nil {
		fmt.Fprintln(os.Stderr, "Pilot listener failed:", err)
	}
}
