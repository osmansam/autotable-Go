//go:build integration

package controllers

import "github.com/osmansam/autotableGo/services"

// OverridePilotSSOService is present only in integration builds. It permits an
// isolated browser fixture to use a loopback TLS provider without adding a
// private-network escape hatch to the production SSO transport.
func OverridePilotSSOService(factory func() *services.ManagementSSOService) func() {
	previous := managementSSOService
	managementSSOService = factory
	return func() { managementSSOService = previous }
}
