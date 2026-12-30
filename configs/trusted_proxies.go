package configs

import (
	"fmt"
	"net/netip"
	"os"
	"strings"

	"github.com/gofiber/fiber/v2"
)

// TrustedProxies reads the comma-separated addresses or CIDR ranges of the
// reverse proxies that connect to the API. Empty trusts no one, so c.IP() is the
// direct peer. Mistakes stop startup: Fiber would only log and ignore them.
func TrustedProxies() ([]string, error) {
	var proxies []string
	for _, value := range strings.Split(os.Getenv("TRUSTED_PROXIES"), ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		prefix, err := netip.ParsePrefix(value)
		if err != nil {
			address, addressErr := netip.ParseAddr(value)
			if addressErr != nil || address.Zone() != "" {
				return nil, fmt.Errorf("TRUSTED_PROXIES entry %q is not an IP address or CIDR range", value)
			}
			prefix = netip.PrefixFrom(address, address.BitLen())
		}
		if prefix.Bits() == 0 {
			return nil, fmt.Errorf("TRUSTED_PROXIES entry %q would let every client choose its own IP", value)
		}
		proxies = append(proxies, prefix.Masked().String())
	}
	return proxies, nil
}

// WithTrustedProxies makes c.IP() the visitor address that a trusted proxy
// reports. X-Real-IP is used because nginx overwrites it; X-Forwarded-For keeps
// whatever the client sent. Other peers' forwarding headers are ignored.
func WithTrustedProxies(config fiber.Config, proxies []string) fiber.Config {
	config.ProxyHeader = "X-Real-IP"
	config.EnableTrustedProxyCheck = true
	config.TrustedProxies = proxies
	// A missing or malformed header falls back to the direct peer.
	config.EnableIPValidation = true
	return config
}
