package middlewares

import (
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
)

func TestWebsiteAIBudgetIsPerProjectAndFailsClosed(t *testing.T) {
	server := miniredis.RunT(t)
	previous := configs.RedisClient
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
	configs.RedisClient = client
	t.Cleanup(func() { _ = client.Close(); configs.RedisClient = previous; configs.RedisCircuitRecordSuccess() })

	calls := 0
	app := fiber.New()
	identify := func(c *fiber.Ctx) error {
		c.Locals("tenantID", "tenant")
		c.Locals("projectID", c.Get("X-Project"))
		c.Locals("userID", c.Get("X-User"))
		return c.Next()
	}
	app.Post("/ai", identify, WebsiteAIRateLimit(), func(c *fiber.Ctx) error { calls++; return c.SendStatus(200) })
	app.Post("/write", identify, WriteRateLimit(), func(c *fiber.Ctx) error { return c.SendStatus(200) })
	send := func(path, project, user string) int {
		t.Helper()
		request := httptest.NewRequest("POST", path, nil)
		request.Header.Set("X-Project", project)
		request.Header.Set("X-User", user)
		response, err := app.Test(request, 5000)
		if err != nil {
			t.Fatal(err)
		}
		return response.StatusCode
	}

	for i := 0; i < WebsiteAILimitPerTenMinutes; i++ {
		if status := send("/ai", "one", []string{"first", "second"}[i%2]); status != 200 {
			t.Fatalf("call %d = %d", i, status)
		}
	}
	if status := send("/ai", "one", "third"); status != 429 {
		t.Fatalf("another administrator bypassed the project budget: %d", status)
	}
	if status := send("/ai", "two", "first"); status != 200 {
		t.Fatalf("another project shares the budget: %d", status)
	}
	if status := send("/ai", "", "first"); status != 503 {
		t.Fatalf("a call without a project = %d", status)
	}

	before := calls
	server.Close()
	if status := send("/ai", "two", "first"); status != 503 {
		t.Fatalf("uncounted call = %d", status)
	}
	if status := send("/write", "two", "first"); status != 200 {
		t.Fatalf("ordinary writes must keep working: %d", status)
	}
	configs.RedisClient = nil
	if status := send("/ai", "two", "first"); status != 503 || calls != before {
		t.Fatalf("call without Redis = %d, model calls %d -> %d", status, before, calls)
	}
}
