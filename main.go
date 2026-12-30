package main

import (
	"context"
	"fmt"
	"github.com/osmansam/autotableGo/internal/panicguard"
	"log"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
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
	if len(os.Args) > 1 && os.Args[1] == testEmailCommand {
		if err := runTestEmail(context.Background(), os.Args[2:], os.Stdout, sendTestEmail); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		return
	}
	if err := validateStartupSecurityConfiguration(); err != nil {
		log.Fatalf("Invalid JWT configuration: %v", err)
	}

	appConfig := configs.GetAppConfig()
	if features := configs.GetCollaborationConfig(); features.InvitationsEnabled || features.RecoveryEnabled || configs.PasswordResetEnabled() {
		if _, _, err := services.ValidateInvitationConfiguration(); err != nil {
			log.Fatal("Invitation configuration is incomplete or invalid")
		}
	}
	portNumber := ":" + os.Getenv("PORT_NUMBER")
	ssoSettings := services.SSOSettingsFromEnvironment()
	if ssoSettings.EncryptionKey != "" || ssoSettings.CallbackURL != "" || ssoSettings.PanelURL != "" || len(ssoSettings.AllowedHosts) > 0 {
		if ssoSettings.Validate() != nil {
			log.Fatal("Incomplete or invalid MANAGEMENT_SSO configuration; see docs/security/tenant-sso.md")
		}
		panelURL, _ := url.Parse(ssoSettings.PanelURL)
		if !middlewares.IsTrustedOrigin(panelURL.Scheme+"://"+panelURL.Host, appConfig.CorsWhitelist) {
			log.Fatal("SSO panel origin must be included in the configured CORS whitelist")
		}
		if ssoSettings.EncryptionKey == os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY") {
			log.Fatal("Management SSO and MFA require independent encryption keys")
		}
	}
	if key := os.Getenv("MANAGEMENT_MFA_ENCRYPTION_KEY"); key != "" {
		if err := utils.ValidateMFAEncryptionKey(key); err != nil {
			log.Fatal("Invalid MANAGEMENT_MFA_ENCRYPTION_KEY: expected an independent base64-encoded 32-byte key")
		}
	}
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

	trustedProxies, err := configs.TrustedProxies()
	if err != nil {
		log.Fatalf("Invalid proxy configuration: %v", err)
	}
	app := fiber.New(configs.WithTrustedProxies(fiber.Config{
		BodyLimit:      configs.GetMaxRequestBodySizeLimit(),
		ReadBufferSize: 32 * 1024,
		ErrorHandler: func(c *fiber.Ctx, err error) error {
			return utils.SendErrorResponse(c, err, "Internal server error")
		},
	}, trustedProxies))

	app.Use(middlewares.SecurityHeaders())
	app.Use(middlewares.RequestID())
	app.Use(middlewares.PanicRecovery())
	app.Use(observability.TracingMiddleware())
	app.Use(middlewares.PrometheusMetrics())
	app.Use(middlewares.RequestLogger())
	closeOzmishowLimiter := ozmishowratelimit.Mount(app)
	defer closeOzmishowLimiter()
	configureMetrics(app)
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
	projectIndexCtx, cancelProjectIndexes := context.WithTimeout(appCtx, 30*time.Second)
	if err := repositories.EnsureProjectIndexes(projectIndexCtx, configs.GetCollection("projects").Database()); err != nil {
		// Existing duplicates need an operator decision; do not take the API down.
		log.Printf("WARNING: unique project slugs are not enforced; resolve duplicate tenantId+slug projects and restart: %v", err)
	}
	cancelProjectIndexes()
	indexCtx, cancelIndexes := context.WithTimeout(appCtx, 30*time.Second)
	if ssoSettings.EncryptionKey != "" {
		if err := repositories.EnsureManagementSSOIndexes(indexCtx, configs.GetCollection("users").Database()); err != nil {
			cancelIndexes()
			log.Fatal("Management SSO indexes could not be initialized")
		}
	}
	if configs.PasswordResetEnabled() {
		if err := repositories.NewManagementPasswordResetRepository(configs.GetCollection("users").Database()).EnsureIndexes(indexCtx); err != nil {
			cancelIndexes()
			log.Fatal("Password reset indexes could not be initialized")
		}
	}
	if err := repositories.EnsureTenantSecurityIndexes(indexCtx, configs.GetCollection("tenants").Database()); err != nil {
		cancelIndexes()
		log.Fatal("Tenant security history indexes could not be initialized")
	}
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
	var workerFailed atomic.Bool
	stopAfterWorkerPanic := func() {
		workerFailed.Store(true)
		cancelApp()
		if err := app.ShutdownWithTimeout(10 * time.Second); err != nil {
			log.Print("Shutdown after worker panic failed")
		}
		// Also terminate if the worker failed before the HTTP listener started.
		os.Exit(1)
	}
	hostname, _ := os.Hostname()
	go panicguard.Essential("StartLocalizationWorker", func() {
		services.StartLocalizationWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
	}, stopAfterWorkerPanic)
	go panicguard.Essential("StartManagementCollaborationWorker", func() {
		services.StartManagementCollaborationWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
	}, stopAfterWorkerPanic)
	go panicguard.Essential("StartInvitationDeliveryWorker", func() {
		services.StartInvitationDeliveryWorker(appCtx, fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
	}, stopAfterWorkerPanic)

	if configs.PasswordResetEnabled() {
		mailConfig, mailKeys, err := services.ValidateInvitationConfiguration()
		if err != nil {
			log.Fatal("Password reset mail configuration is incomplete or invalid")
		}
		resets := services.NewManagementPasswordResetService(configs.GetCollection("users").Database(), mailConfig, mailKeys)
		go panicguard.Essential("StartManagementPasswordResetWorker", func() {
			services.StartManagementPasswordResetWorker(appCtx, resets, services.NewSMTPInvitationTransport(mailConfig), fmt.Sprintf("%s-%d", hostname, os.Getpid()), time.Second)
		}, stopAfterWorkerPanic)
	}

	//websocket wiring
	app.Use("/api/v1/:tenantSlug/:projectSlug/ws", projectWebsocketAuthentication(appConfig))
	// WS endpoint
	app.Get("/api/v1/:tenantSlug/:projectSlug/ws", websocket.New(ws.HandleWS))
	go panicguard.Essential("RunBroadcaster", func() { ws.RunBroadcaster(appCtx) }, stopAfterWorkerPanic)
	go panicguard.Essential("RunRedisSubscriber", func() { ws.RunRedisSubscriber(appCtx) }, stopAfterWorkerPanic)
	go panicguard.Essential("StartDynamicOutboxProcessor", func() { services.StartDynamicOutboxProcessor(appCtx) }, stopAfterWorkerPanic)
	go panicguard.Essential("StartDynamicCronScheduler", func() { services.StartDynamicCronScheduler(appCtx) }, stopAfterWorkerPanic)
	go panicguard.Essential("EnsureDynamicNotificationIndexes", func() { services.EnsureDynamicNotificationIndexes(appCtx) }, stopAfterWorkerPanic)

	// Health check endpoint
	app.Get("/health", func(c *fiber.Ctx) error {
		return c.JSON(fiber.Map{
			"status":  "ok",
			"message": "Server is healthy",
		})
	})
	app.Get("/ready", readinessHandler(
		func(context.Context) error { return appCtx.Err() },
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
	routes.WebsiteAIRoutes(app)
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
	log.Println("Metrics require a dedicated OBSERVABILITY_TOKEN; disabled when unset")
	traceEndpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	if traceEndpoint == "" {
		traceEndpoint = "localhost:4317"
	}
	log.Println("OpenTelemetry traces exported to " + traceEndpoint)
	if status := serverExitCode(func() error { return app.Listen(portNumber) }, &workerFailed); status != 0 {
		os.Exit(status)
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
	if err := configs.ValidateJWTSecrets(); err != nil {
		return err
	}
	_, err := configs.DiagnosticsToken()
	return err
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
	if isProduction() || !strings.EqualFold(os.Getenv("ENABLE_PPROF"), "true") {
		log.Println("pprof disabled")
		return
	}
	token, err := configs.DiagnosticsToken()
	if err != nil || token == "" {
		log.Print("pprof disabled: dedicated diagnostics credential required")
		return
	}
	log.Print("Authenticated development pprof enabled")
	app.Use("/debug/pprof", middlewares.DiagnosticsAuth())
	app.Use(pprof.New())
}

func isProduction() bool {
	return strings.EqualFold(os.Getenv("NODE_ENV"), "production")
}

func configureMetrics(app *fiber.App) {
	app.Get("/metrics", middlewares.DiagnosticsAuth(), middlewares.PrometheusHandler())
}

// serverExitCode runs on main's goroutine: Fiber may return from Listen before
// a worker's concurrent Shutdown finishes, so main owns the failure exit too.
func serverExitCode(listen func() error, workerFailed *atomic.Bool) int {
	if workerFailed.Load() {
		return 1
	}
	if err := listen(); err != nil {
		log.Printf("Server stopped: %v", err)
	}
	if workerFailed.Load() {
		return 1
	}
	return 0
}
