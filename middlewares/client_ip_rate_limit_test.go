package middlewares

import (
	"net/http/httptest"
	"testing"

	"github.com/alicebob/miniredis/v2"
	"github.com/go-redis/redis/v8"
	"github.com/gofiber/fiber/v2"
	"github.com/osmansam/autotableGo/configs"
)

// app.Test connects from 0.0.0.0, so that address stands in for the peer.
func TestLoginLimitIsPerVisitorBehindTheProxyOnly(t *testing.T) {
	for _, tc := range []struct {
		name          string
		proxy         string
		secondVisitor int
	}{
		{"visitors through the proxy are separate", "0.0.0.0", 200},
		{"an untrusted peer cannot escape with a forged header", "172.16.0.0/12", 429},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := miniredis.RunT(t)
			previous := configs.RedisClient
			client := redis.NewClient(&redis.Options{Addr: server.Addr(), MaxRetries: -1})
			configs.RedisClient = client
			t.Cleanup(func() { _ = client.Close(); configs.RedisClient = previous; configs.RedisCircuitRecordSuccess() })

			app := fiber.New(configs.WithTrustedProxies(fiber.Config{}, []string{tc.proxy}))
			app.Post("/login", AuthRateLimit(), func(c *fiber.Ctx) error { return c.SendStatus(200) })
			send := func(ip string) int {
				t.Helper()
				request := httptest.NewRequest("POST", "/login", nil)
				request.Header.Set("X-Real-IP", ip)
				response, err := app.Test(request, 5000)
				if err != nil {
					t.Fatal(err)
				}
				return response.StatusCode
			}
			// Twice the limit still trips it if a new minute starts midway.
			status := 200
			for i := 0; i < 2*AuthLimitPerMinute+1 && status == 200; i++ {
				status = send("203.0.113.10")
			}
			if status != 429 {
				t.Fatalf("exhausted visitor = %d", status)
			}
			if status := send("203.0.113.20"); status != tc.secondVisitor {
				t.Fatalf("second address = %d, want %d", status, tc.secondVisitor)
			}
		})
	}
}
