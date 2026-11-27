//go:build integration

// Local acceptance fixture. It is excluded from production builds and never
// opens the configured application database or contacts a hosting provider.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

type provider struct {
	mu         sync.Mutex
	attached   map[string]bool
	tls, proof bool
	db         *mongo.Database
}

func (p *provider) state(h string) models.ProviderDomainState {
	r := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "loopback-fixture"}
	s := models.ProviderDomainState{Attached: p.attached[h], Ownership: r, DNS: r, TLS: r, Routing: r, DNSRecords: []models.DomainDNSRecord{{Type: "A", Name: h, Value: "192.0.2.1"}}}
	if !p.tls {
		s.TLS.Status = models.DomainPending
	}
	return s
}
func (p *provider) Attach(_ context.Context, _ models.DomainDeploymentTarget, h string) (models.ProviderDomainState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.attached[h] = true
	return p.state(h), nil
}
func (p *provider) Inspect(_ context.Context, _ models.DomainDeploymentTarget, h string) (models.ProviderDomainState, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.state(h), nil
}
func (p *provider) Verify(c context.Context, t models.DomainDeploymentTarget, h string) (models.ProviderDomainState, error) {
	return p.Inspect(c, t, h)
}
func (p *provider) Detach(_ context.Context, _ models.DomainDeploymentTarget, h string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.attached, h)
	return nil
}
func (p *provider) LookupTXT(ctx context.Context, name string) ([]string, error) {
	p.mu.Lock()
	proof := p.proof
	p.mu.Unlock()
	if !proof {
		return nil, nil
	}
	var d models.ProjectDomain
	err := p.db.Collection("project_domains").FindOne(ctx, bson.M{"challenge.name": name}).Decode(&d)
	return []string{d.Challenge.Value}, err
}
func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
func main() {
	uri := os.Getenv("AUTOTABLE_COLLABORATION_MONGO_URI")
	if !strings.HasPrefix(uri, "mongodb://127.0.0.1:") {
		log.Fatal("explicit loopback replica-set URI required")
	}
	secret := os.Getenv("DOMAIN_FIXTURE_SECRET")
	if len(secret) < 32 {
		log.Fatal("fixture secret must have 32 bytes")
	}
	var queries, lookups, dataReads atomic.Int64
	ctx := context.Background()
	client, err := mongo.Connect(ctx, options.Client().ApplyURI(uri).SetMonitor(&event.CommandMonitor{Started: func(_ context.Context, e *event.CommandStartedEvent) {
		switch e.CommandName {
		case "find", "aggregate", "getMore":
			queries.Add(1)
		}
	}}))
	must(err)
	db := client.Database("domain_runtime_fixture_" + primitive.NewObjectID().Hex())
	defer func() {
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = db.Drop(c)
		_ = client.Disconnect(c)
	}()
	repo := repositories.NewProjectDomainRepository(db)
	must(repo.EnsureIndexes(ctx))
	tenant, user := primitive.NewObjectID(), primitive.NewObjectID()
	config := models.ProjectDomainConfig{Enabled: true, Policy: models.DefaultDomainPolicy(), Targets: []models.DomainDeploymentTarget{{ID: "fixture", Provider: "vercel", ProjectID: "prj_fixture", TenantIDs: []primitive.ObjectID{tenant}, BaseDomains: []string{"platform.example.test", "secondary.example.test"}}}, RuntimeCredentials: []models.DomainRuntimeCredential{{ID: "fixture", TargetID: "fixture", TenantID: tenant, TokenEnv: "DOMAIN_FIXTURE_SECRET"}}}
	// The 200-project capacity fixture deliberately exceeds the deployment's
	// conservative default tenant allowance; normal quota tests use defaults.
	config.Policy.MaxDomainsTenant = 1000
	_, err = db.Collection("project_domain_authorities").InsertOne(ctx, bson.M{"_id": "fixture", "mode": "native", "bindingHash": models.DomainTargetBinding(config.Targets[0]), "generation": int64(1)})
	must(err)
	_, err = db.Collection("tenants").InsertOne(ctx, models.Tenant{ID: tenant, Slug: "fixture", IsActive: true})
	must(err)
	_, err = db.Collection("users").InsertOne(ctx, models.User{ID: user, IsActive: true})
	must(err)
	_, err = db.Collection("tenant_memberships").InsertOne(ctx, models.TenantMembership{ID: primitive.NewObjectID(), TenantID: tenant, UserID: user, Roles: []string{models.TenantRoleMember}, Status: models.MembershipStatusActive})
	must(err)
	projects := make([]primitive.ObjectID, 200)
	ready := models.DomainObservation{Status: models.DomainReady, CheckedAt: time.Now(), Source: "loopback-fixture"}
	for i := range projects {
		projects[i] = primitive.NewObjectID()
		_, err = db.Collection("projects").InsertOne(ctx, models.Project{ID: projects[i], TenantID: tenant, TenantSlug: "fixture", Slug: fmt.Sprintf("project%d", i), IsActive: true})
		must(err)
		_, err = db.Collection("project_domains").InsertOne(ctx, models.ProjectDomain{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: projects[i], Hostname: fmt.Sprintf("customer%d.example.test", i), DeploymentTargetID: "fixture", AttachmentProvenance: "created", Status: "active", OperationState: "idle", Version: 1, Ownership: ready, ProviderOwnership: ready, DNS: ready, TLS: ready, Routing: ready})
		must(err)
	}
	_, err = db.Collection("project_memberships").InsertOne(ctx, models.ProjectMembership{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: projects[0], UserID: user, Roles: []string{models.ProjectRoleAdmin}, Status: models.MembershipStatusActive})
	must(err)
	controllers.ConfigureDomainRoutingService(services.NewDomainRoutingService(repo, config))
	controllers.ConfigureProjectDomainService(services.NewProjectDomainService(repo, services.NewManagementAuthorizationService(repositories.NewManagementMembershipRepositoryWithDatabase(db)), nil, config))
	p := &provider{attached: map[string]bool{}, db: db}
	worker := services.NewProjectDomainWorker(repo, p, p, config)
	workflow, err := os.ReadFile(os.Getenv("DOMAIN_FIXTURE_WORKFLOW"))
	must(err)
	app := fiber.New(fiber.Config{DisableStartupMessage: true})
	var failure atomic.Int64
	app.Use(func(c *fiber.Ctx) error {
		if strings.HasPrefix(c.Path(), "/api/v1/runtime/") {
			lookups.Add(1)
			switch failure.Load() {
			case 1:
				return c.SendStatus(503)
			case 2:
				time.Sleep(1500 * time.Millisecond)
			}
		}
		return c.Next()
	})
	app.Get("/api/v1/runtime/domains/resolve", controllers.ResolveRuntimeDomain)
	app.Get("/api/v1/runtime/domains/project", controllers.ResolveRuntimeProjectDomains)
	authenticate := func(c *fiber.Ctx) error {
		if c.Get("Authorization") != "Bearer "+secret {
			return c.SendStatus(401)
		}
		c.Locals(middlewares.ManagementPrincipalLocalKey, models.ManagementPrincipal{UserID: user.Hex(), TenantID: tenant.Hex(), ProjectID: projects[0].Hex(), Scope: "project", RoleScope: "project", TokenRoles: []string{models.ProjectRoleAdmin}})
		return c.Next()
	}
	management := app.Group("/api/v1/fixture/project0/domains", authenticate)
	management.Get("/", controllers.ListProjectDomains)
	management.Post("/", controllers.CreateProjectDomain)
	management.Post("/:id/verify", controllers.VerifyProjectDomain)
	management.Post("/:id/primary", controllers.MakePrimaryProjectDomain)
	management.Delete("/:id", controllers.RemoveProjectDomain)
	app.Get("/api/v1/:tenant/:project/dynamic/:id?", func(c *fiber.Ctx) error {
		var project models.Project
		if err := db.Collection("projects").FindOne(c.UserContext(), bson.M{"tenantId": tenant, "slug": c.Params("project"), "isActive": true}).Decode(&project); err != nil {
			return c.SendStatus(404)
		}
		if c.Params("tenant") != "fixture" || c.Get("X-AutoTable-Expected-Tenant-ID") != tenant.Hex() || c.Get("X-AutoTable-Expected-Project-ID") != project.ID.Hex() {
			return c.SendStatus(409)
		}
		if c.Get("Authorization") != "" || c.Get("Cookie") != "" {
			return c.SendStatus(401)
		}
		dataReads.Add(1)
		return c.JSON(fiber.Map{"data": fiber.Map{"item": fiber.Map{"id": c.Params("id"), "projectId": project.ID.Hex(), "name": "Public fixture item"}}})
	})
	app.Post("/api/v1/:tenant/:project/dynamic/workflow/loadPublicPage", func(c *fiber.Ctx) error {
		var project models.Project
		if err := db.Collection("projects").FindOne(c.UserContext(), bson.M{"tenantId": tenant, "slug": c.Params("project"), "isActive": true}).Decode(&project); err != nil {
			return c.SendStatus(404)
		}
		if c.Params("tenant") != "fixture" || c.Get("X-AutoTable-Expected-Tenant-ID") != tenant.Hex() || c.Get("X-AutoTable-Expected-Project-ID") != project.ID.Hex() {
			return c.SendStatus(409)
		}
		dataReads.Add(1)
		var body map[string]interface{}
		must(json.Unmarshal(workflow, &body))
		data := body["data"].(map[string]interface{})
		data["config"].(map[string]interface{})["projectKey"] = project.Slug
		data["page"].(map[string]interface{})["localization"].(map[string]interface{})["en"].(map[string]interface{})["title"] = "Fixture " + project.ID.Hex()
		return c.JSON(body)
	})
	app.Get("/__fixture/info", authenticate, func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{"tenantId": tenant.Hex(), "projectIds": projects, "projects": 200, "lookups": lookups.Load(), "queries": queries.Load(), "dataReads": dataReads.Load(), "mongoVersion": "5.0.27"})
	})
	var clockOffset time.Duration
	app.Post("/__fixture/control", authenticate, func(c *fiber.Ctx) error {
		var input struct {
			Action, Value string
			Enabled       bool
		}
		if c.BodyParser(&input) != nil {
			return c.SendStatus(400)
		}
		var err error
		switch input.Action {
		case "apiFailure":
			switch input.Value {
			case "outage":
				failure.Store(1)
			case "timeout":
				failure.Store(2)
			default:
				failure.Store(0)
			}
		case "tenantActive":
			_, err = db.Collection("tenants").UpdateOne(c.UserContext(), bson.M{"_id": tenant}, bson.M{"$set": bson.M{"isActive": input.Enabled}})
		case "projectActive":
			_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[0]}, bson.M{"$set": bson.M{"isActive": input.Enabled}})
		case "reuseSlug":
			_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[0]}, bson.M{"$set": bson.M{"slug": "renamed"}})
			if err == nil {
				_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[1]}, bson.M{"$set": bson.M{"slug": "project0"}})
			}
		case "restoreSlugs":
			_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[1]}, bson.M{"$set": bson.M{"slug": "project1"}})
			if err == nil {
				_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[0]}, bson.M{"$set": bson.M{"slug": "project0"}})
			}
		case "rename":
			_, err = db.Collection("projects").UpdateOne(c.UserContext(), bson.M{"_id": projects[0]}, bson.M{"$set": bson.M{"slug": input.Value}})
		case "role":
			_, err = db.Collection("project_memberships").UpdateOne(c.UserContext(), bson.M{"userId": user, "projectId": projects[0]}, bson.M{"$set": bson.M{"roles": bson.A{input.Value}}})
		case "proof":
			p.mu.Lock()
			p.proof = input.Enabled
			p.mu.Unlock()
		case "tls":
			p.mu.Lock()
			p.tls = input.Enabled
			p.mu.Unlock()
		case "worker":
			// Advance the owned synthetic clock to the durable next due time.
			// A fixed minute can miss the positive jitter on a one-minute retry.
			var next models.DomainJob
			err = db.Collection("project_domain_jobs").FindOne(c.UserContext(), bson.M{"status": "queued"}, options.FindOne().SetSort(bson.D{{Key: "dueAt", Value: 1}})).Decode(&next)
			if errors.Is(err, mongo.ErrNoDocuments) {
				err = nil
				break
			}
			if err == nil {
				processAt := time.Now().Add(clockOffset)
				if next.DueAt.After(processAt) {
					processAt = next.DueAt.Add(time.Millisecond)
				}
				clockOffset = time.Until(processAt)
				_, err = worker.ProcessNext(c.UserContext(), "acceptance", processAt)
			}
		default:
			return c.SendStatus(400)
		}
		if err != nil {
			return c.Status(500).JSON(fiber.Map{"error": err.Error()})
		}
		return c.SendStatus(204)
	})
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	must(err)
	info, _ := json.Marshal(fiber.Map{"apiOrigin": "http://" + listener.Addr().String(), "tenantId": tenant.Hex(), "projectIds": projects, "database": db.Name()})
	must(os.WriteFile(os.Getenv("DOMAIN_FIXTURE_READY"), info, 0600))
	go func() { must(app.Listener(listener)) }()
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt, syscall.SIGTERM)
	<-signals
	_ = app.Shutdown()
}
