//go:build integration

package configs

import "go.mongodb.org/mongo-driver/mongo"

// Explicit integration injection prevents controller fixtures from initializing
// application MongoDB/Redis connections. It is absent from production builds.
func OverrideIntegrationDatabase(db *mongo.Database) func() {
	previous := integrationDatabaseOverride.Swap(db)
	return func() { integrationDatabaseOverride.Store(previous) }
}
