package configs

import (
	"io"
	"net"
	"net/http"
	"slices"
	"testing"

	"github.com/gofiber/fiber/v2"
)

func TestTrustedProxies(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  []string
		valid bool
	}{
		{"", nil, true},
		{" 172.16.0.0/12, 192.168.1.9 ,,fd00::1", []string{"172.16.0.0/12", "192.168.1.9/32", "fd00::1/128"}, true},
		{"172.18.0.5/16", []string{"172.18.0.0/16"}, true},
		{"nginx", nil, false},
		{"172.16.0.0/33", nil, false},
		{"0.0.0.0/0", nil, false},
		{"::/0", nil, false},
	} {
		t.Setenv("TRUSTED_PROXIES", tc.value)
		got, err := TrustedProxies()
		if (err == nil) != tc.valid || !slices.Equal(got, tc.want) {
			t.Errorf("%q = %v, %v", tc.value, got, err)
		}
	}
}

// Real connections from loopback: the peer address is what trust depends on.
func TestClientIPOnlyBelievesTrustedPeers(t *testing.T) {
	const forged, visitor = "198.51.100.66", "203.0.113.10"
	for _, tc := range []struct {
		name    string
		proxies []string
		headers map[string]string
		want    string
	}{
		{"direct local access", nil, nil, "127.0.0.1"},
		{"direct access with a proxy configured", []string{"172.16.0.0/12"}, nil, "127.0.0.1"},
		{"forged headers without proxies", nil, map[string]string{"X-Real-IP": forged, "X-Forwarded-For": forged}, "127.0.0.1"},
		{"forged headers from an untrusted peer", []string{"172.16.0.0/12"}, map[string]string{"X-Real-IP": forged, "X-Forwarded-For": forged, "CF-Connecting-IP": forged}, "127.0.0.1"},
		{"visitor through the proxy", []string{"127.0.0.0/8"}, map[string]string{"X-Real-IP": visitor, "X-Forwarded-For": forged + ", " + visitor}, visitor},
		{"IPv6 visitor through the proxy", []string{"127.0.0.1/32"}, map[string]string{"X-Real-IP": "2001:db8::10"}, "2001:db8::10"},
		{"X-Forwarded-For alone is never used", []string{"127.0.0.0/8"}, map[string]string{"X-Forwarded-For": forged, "CF-Connecting-IP": forged}, "127.0.0.1"},
		{"malformed address from the proxy", []string{"127.0.0.0/8"}, map[string]string{"X-Real-IP": "not-an-ip"}, "127.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app := fiber.New(WithTrustedProxies(fiber.Config{DisableStartupMessage: true}, tc.proxies))
			app.Get("/", func(c *fiber.Ctx) error { return c.SendString(c.IP()) })
			listener, err := net.Listen("tcp4", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			go func() { _ = app.Listener(listener) }()
			t.Cleanup(func() { _ = app.Shutdown() })
			request, err := http.NewRequest("GET", "http://"+listener.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			for name, value := range tc.headers {
				request.Header.Set(name, value)
			}
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, _ := io.ReadAll(response.Body)
			if string(body) != tc.want {
				t.Fatalf("client IP = %s, want %s", body, tc.want)
			}
		})
	}
}
