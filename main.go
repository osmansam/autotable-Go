package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/gofiber/fiber/v2"
	"github.com/gofiber/fiber/v2/middleware/cors"
	"github.com/gofiber/fiber/v2/middleware/pprof"
	"github.com/gofiber/websocket/v2"
	"github.com/joho/godotenv"
	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/controllers"
	"github.com/osmansam/autotableGo/internal/ozmishowratelimit"
	"github.com/osmansam/autotableGo/middlewares"
	"github.com/osmansam/autotableGo/observability"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/routes"
	"github.com/osmansam/autotableGo/services"
	"github.com/osmansam/autotableGo/utils"
	"github.com/osmansam/autotableGo/ws"
)

func main() {
	// Load .env file
	if err := godotenv.Load(); err != nil {
		log.Println("Warning: .env file not found, using system environment variables")
	}
	if err := validateStartupSecurityConfiguration(); err != nil {
		log.Fatalf("Invalid JWT configuration: %v", err)
	}

	appConfig := configs.GetAppConfig()
	if features := configs.GetCollaborationConfig(); features.InvitationsEnabled || features.RecoveryEnabled {
		if _, _, err := services.ValidateInvitationConfiguration(); err != nil {
			log.Fatal("Invitation configuration is incomplete or invalid")
		}
	}
	portNumber := ":" + os.Getenv("PORT_NUMBER")
	if key := os.Getenv("EXTERNAL_API_CREDENTIAL_KEY"); key != "" {
		if err := utils.ValidateExternalAPIEncryptionKey(key); err != nil {
			log.Fatalf("Invalid EXTERNAL_API_CREDENTIAL_KEY: %v", err)
		}
	}
	appCtx, cancelApp := context.WithCancel(context.Background())
	defer cancelApp()
	tracingShutdown, err := observability.InitTracing(appCtx)
	if err != nil {
		log.Printf("OpenTelemetry tracing disabled: %v", err)
		tracingShutdown = func(context.Context) error { return nil }
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := tracingShutdown(shutdownCtx); err != nil {
			log.Printf("OpenTelemetry tracing shutdown failed: %v", err)
		}
	}()

	app := fiber.New(fiber.Config{
		BodyLimit:      configs.GetMaxRequestBodySizeLimit(),
		ReadBufferSize: 32 * 1024,
		ErrorHandler: func(c *fiber.Ctx, err error) error {
			return utils.SendErrorResponse(c, err, "Internal server error")
		},
	})

	app.Use(middlewares.RequestID())
	app.Use(observability.TracingMiddleware())
	app.Use(middlewares.PrometheusMetrics())
	app.Use(middlewares.RequestLogger())
	closeOzmishowLimiter := ozmishowratelimit.Mount(app)
	defer closeOzmishowLimiter()
	app.Get("/metrics", middlewares.PrometheusHandler())
	configurePprof(app, portNumber)

	// Create a new directory if not exists to store images
	if _, err := os.Stat("./temp"); os.IsNotExist(err) {
		os.Mkdir("./temp", 0755)
	}
	// Global rate limiting middleware - COMMENTED OUT FOR LOAD TESTING
	// app.Use(limiter.New(limiter.Config{
	// 	Max:        100, // Set the maximum number of requests per client
	// 	Expiration: 1 * time.Minute, // Set the time duration for the rate limit
	// 	KeyGenerator: func(c *fiber.Ctx) string {
	// 		return c.IP() // Use client IP as the identifier
	// 	},
	// 	LimitReached: func(c *fiber.Ctx) error {
	// 		return c.Status(fiber.StatusTooManyRequests).SendString("Rate limit exceeded")
	// 	},
	// }))

	app.Use(corsFromConfig(appConfig))
	//run database
	configs.InitDB()
	domainRepo := repositories.NewProjectDomainRepository(configs.GetCollection("projects").Database())
	controllers.ConfigureProjectDomainLifecycle(domainRepo)
	domainConfig, domainConfigErr := configs.LoadProjectDomainConfig()
	if domainConfig.Enabled {
		if domainConfigErr != nil && !domainConfig.WritePolicyInvalid {
			log.Print("Native domain configuration is unavailable; routing activation is disabled")
		} else {
			if domainConfigErr != nil {
				log.Print("Native domain writes are disabled by invalid policy; existing routing and cleanup remain available")
			}
			domainIndexCtx, cancelDomainIndexes := context.WithTimeout(appCtx, 30*time.Second)
			if err := domainRepo.EnsureIndexes(domainIndexCtx); err != nil {
				cancelDomainIndexes()
				log.Fatal("Native domain indexes could not be initialized")
			}
			cancelDomainIndexes()
			controllers.ConfigureProjectDomainService(services.NewProjectDomainService(domainRepo, services.NewManagementAuthorizationService(repositories.NewManagementMembershipRepository()), services.ConfiguredDomainAllowance{Policy: domainConfig.Policy}, domainConfig))
			controllers.ConfigureDomainRoutingService(services.NewDomainRoutingService(domainRepo, domainConfig))
			provider := services.NewVercelDomainProvider(nil, func(name string) (string, error) {
				secret := os.Getenv(name)
				if secret == "" {
					return "", fmt.Errorf("provider credential unavailable")
				}
				return secret, nil
			})
			worker := services.NewProjectDomainWorker(domainRepo, provider, nil, domainConfig)
			hostname, _ := os.Hostname()
			go services.StartProjectDomainWorker(appCtx, worker, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
		}
	}
	indexCtx, cancelIndexes := context.WithTimeout(appCtx, 30*time.Second)
	if err := repositories.NewAuthSessionRepository().EnsureIndexes(indexCtx); err != nil {
		cancelIndexes()
		log.Fatalf("Auth session indexes could not be initialized: %v", err)
	}
	if err := repositories.NewVisualComponentRepository().EnsureIndexes(indexCtx); err != nil {
		cancelIndexes()
		log.Fatalf("Visual component indexes could not be initialized: %v", err)
	}
	if err := repositories.NewLocalizationRepository().EnsureIndexes(indexCtx); err != nil {
		cancelIndexes()
		log.Fatalf("Localization indexes could not be initialized: %v", err)
	}
	if err := repositories.NewDynamicRepository().EnsureOutboxIndexes(indexCtx); err != nil {
		cancelIndexes()
		log.Fatalf("Durable workflow indexes could not be initialized: %v", err)
	}
	cancelIndexes()
	hostname, _ := os.Hostname()
	go services.StartLocalizationWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
	go services.StartManagementCollaborationWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
	go services.StartInvitationDeliveryWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)

	//websocket wiring
	app.Use("/api/v1/:tenantSlug/:projectSlug/ws", func(c *fiber.Ctx) error {
		if !websocket.IsWebSocketUpgrade(c) {
			return fiber.ErrUpgradeRequired
		}
		if !middlewares.IsTrustedOrigin(c.Get(fiber.HeaderOrigin), appConfig.CorsWhitelist) {
			return c.SendStatus(fiber.StatusForbidden)
		}
		requestedTenant := c.Params("tenantSlug")
		requestedProject := c.Params("projectSlug")
		token := c.Cookies(utils.ProjectAuthCookieName(requestedTenant, requestedProject, "access"))
		_, _, _, _, tenantSlug, projectSlug, err := utils.ParseToken(token)
		if err != nil || tenantSlug == "" || projectSlug == "" {
			return c.SendStatus(fiber.StatusUnauthorized)
		}
		if requestedTenant != "" && (requestedTenant != tenantSlug || requestedProject != projectSlug) {
			return c.SendStatus(fiber.StatusForbidden)
		}
		c.Locals("tenantSlug", tenantSlug)
		c.Locals("projectSlug", projectSlug)
		return c.Next()
	})
	// WS endpoint
	app.Get("/api/v1/:tenantSlug/:projectSlug/ws", websocket.New(ws.HandleWS))
	go ws.RunBroadcaster(appCtx)
	go ws.RunRedisSubscriber(appCtx)
	go services.StartDynamicOutboxProcessor(appCtx)
	go services.StartDynamicCronScheduler(appCtx)
	go services.EnsureDynamicNotificationIndexes(appCtx)

	// Health check endpoint
	app.Get("/health", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"status":  "ok",
			"message": "Server is healthy",
		})
	})
	app.Get("/ready", readinessHandler(
		func(ctx context.Context) error { return configs.DB.Ping(ctx, nil) },
		func(ctx context.Context) error { return configs.RedisClient.Ping(ctx).Err() },
	))
	//routes
	routes.TenantAuthRoutes(app) // Tenant authentication routes (new multi-tenancy system)
	routes.ProjectRoutes(app)    // Project management routes
	routes.RuntimeDomainRoutes(app)
	routes.BrandingRoutes(app) // Tenant and project branding routes

	// Global OAuth callback route (doesn't require tenant/project in URL)
	// This is the fixed URL registered in Google Cloud Console
	// Tenant/project context is retrieved from Redis state
	app.Get("/api/v1/auth/google/callback", middlewares.PublicRateLimit(), controllers.GoogleCallback)

	// Project-scoped routes with tenant and project slugs in URL
	routes.ContainerRoutes("api/v1/:tenantSlug/:projectSlug/container", app)
	routes.RuntimeSchemaRoutes(app)
	routes.DynamicRoutes("api/v1/:tenantSlug/:projectSlug/dynamic", app)
	routes.IntegrationRoutes("api/v1/:tenantSlug/:projectSlug/integrations", app)
	routes.NotificationRoutes("api/v1/:tenantSlug/:projectSlug/notifications", app)
	routes.LocalizationRoutes(app)
	routes.AuthRoutes("api/v1/:tenantSlug/:projectSlug/auth", app) // Dynamic auth (project-scoped end-users)
	routes.PageRoutes("api/v1/:tenantSlug/:projectSlug/page", app)
	routes.VisualComponentRoutes(app)
	routes.AuditRoutes("api/v1/:tenantSlug/:projectSlug/audit-logs", app)
	routes.SchemaInfoRoutes("api/v1/:tenantSlug/:projectSlug", app) // Schema info routes with role-based auth
	routes.SetupExcelRoutes(app, "api/v1")                          // Excel upload routes
	routes.SwaggerRoutes(app, isProduction())

	quit := make(chan os.Signal, 1)
	signal.Notify(quit, os.Interrupt, syscall.SIGTERM)
	go func() {
		<-quit
		log.Println("Shutdown signal received")
		cancelApp()
		if err := app.Shutdown(); err != nil {
			log.Printf("Server shutdown failed: %v", err)
		}
	}()

	log.Println("Server is running on port: ", portNumber)
	log.Println("Prometheus metrics available at http://localhost" + portNumber + "/metrics")
	traceEndpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	if traceEndpoint == "" {
		traceEndpoint = "localhost:4317"
	}
	log.Println("OpenTelemetry traces exported to " + traceEndpoint)
	if err := app.Listen(portNumber); err != nil {
		log.Printf("Server stopped: %v", err)
	}
}

// Readiness includes dependencies required to serve requests and run workers.
// Keep diagnostics out of the public response; connection details are private.
func readinessHandler(checks ...func(context.Context) error) fiber.Handler {
	return func(c *fiber.Ctx) error {
		c.Set(fiber.HeaderCacheControl, "no-store")
		ctx, cancel := context.WithTimeout(c.UserContext(), 2*time.Second)
		defer cancel()
		for _, check := range checks {
			if err := check(ctx); err != nil {
				return c.Status(fiber.StatusServiceUnavailable).JSON(fiber.Map{"status": "unavailable"})
			}
		}
		return c.JSON(fiber.Map{"status": "ready"})
	}
}

func validateStartupSecurityConfiguration() error {
	return configs.ValidateJWTSecrets()
}

func corsFromConfig(cfg *configs.Config) fiber.Handler {
	allowedOrigins := make(map[string]struct{}, len(cfg.CorsWhitelist))
	for _, origin := range cfg.CorsWhitelist {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		allowedOrigins[origin] = struct{}{}
	}

	if len(allowedOrigins) == 0 {
		log.Println("CORS whitelist is empty; browser cross-origin requests will be denied")
	} else {
		log.Printf("CORS whitelist enabled for %d origin(s)", len(allowedOrigins))
	}

	return cors.New(cors.Config{
		AllowOriginsFunc: func(origin string) bool {
			return middlewares.IsTrustedOrigin(origin, cfg.CorsWhitelist)
		},
		AllowHeaders:     "Origin, Content-Type, Accept, Authorization, Idempotency-Key, X-AutoTable-Client, X-AutoTable-Expected-Tenant-ID, X-AutoTable-Expected-Project-ID",
		ExposeHeaders:    "Retry-After",
		AllowCredentials: true,
	})
}

func configurePprof(app *fiber.App, portNumber string) {
	if isProduction() {
		log.Println("pprof disabled in production")
		return
	}
	log.Println("pprof available at http://localhost" + portNumber + "/debug/pprof/")
	app.Use(pprof.New())
}

func isProduction() bool {
	return strings.EqualFold(os.Getenv("NODE_ENV"), "production")
}
