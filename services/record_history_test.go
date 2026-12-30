package services

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type historyFixtureStore struct {
	events []models.AuditLog
	calls  int
}

func (s *historyFixtureStore) List(_ context.Context, _ RecordHistoryQuery) ([]models.AuditLog, int64, error) {
	s.calls++
	return s.events, int64(len(s.events)), nil
}

func TestRecordHistorySeparatesBulkRecordsAndRedactsSecrets(t *testing.T) {
	id, other := primitive.NewObjectID(), primitive.NewObjectID()
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()
	store := &historyFixtureStore{events: []models.AuditLog{{ID: primitive.NewObjectID(), TenantID: tenant, ProjectID: project, SchemaName: "customers", DocumentIDs: []primitive.ObjectID{id, other}, Action: "bulk_update", Before: bson.A{bson.M{"_id": id, "name": "Ada", "credentials": bson.M{"password": "before-secret"}, "profile": bson.M{"city": "Austin", "api_key": "secret-key"}}, bson.M{"_id": other, "name": "Other customer's private name"}}, After: bson.A{bson.M{"_id": id, "name": "Ada Lovelace", "password": "after-secret", "profile": bson.M{"city": "Chicago", "api_key": "new-secret-key"}}, bson.M{"_id": other, "name": "Another private name"}}}}}
	page, err := NewRecordHistoryService(store).List(context.Background(), RecordHistoryQuery{TenantID: tenant, ProjectID: project, Schema: "customers", RecordID: id.Hex(), Page: 1, Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || len(page.Items[0].Changes) != 2 {
		t.Fatalf("record changes = %+v", page)
	}
	encoded, _ := json.Marshal(page)
	for _, private := range []string{"before-secret", "after-secret", "secret-key", "Other customer", "Another private", "credentials", "password"} {
		if strings.Contains(string(encoded), private) {
			t.Fatalf("history leaked %q: %s", private, encoded)
		}
	}
	if page.Items[0].Changes[0].Field != "name" || page.Items[0].Changes[1].Field != "profile.city" {
		t.Fatalf("unexpected diff: %+v", page.Items[0].Changes)
	}
}

func TestRecordHistoryPreservesNullAndMissingAndNestedArrayRedaction(t *testing.T) {
	id := primitive.NewObjectID()
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()
	store := &historyFixtureStore{events: []models.AuditLog{{TenantID: tenant, ProjectID: project, SchemaName: "items", DocumentIDs: []primitive.ObjectID{id}, Action: "update", Before: bson.M{"_id": id, "optional": nil, "items": bson.A{bson.M{"label": "old", "accessToken": "sensitive"}}}, After: bson.M{"_id": id, "added": nil, "items": bson.A{bson.M{"label": "new", "accessToken": "sensitive-new"}}}}}}
	page, err := NewRecordHistoryService(store).List(context.Background(), RecordHistoryQuery{TenantID: tenant, ProjectID: project, Schema: "items", RecordID: id.Hex()})
	if err != nil {
		t.Fatal(err)
	}
	changes := page.Items[0].Changes
	if len(changes) != 3 || !changes[0].Added || changes[0].After != nil || !changes[2].Removed || changes[2].Before != nil {
		t.Fatalf("null/missing conflated: %+v", changes)
	}
	encoded, _ := json.Marshal(page)
	if strings.Contains(string(encoded), "sensitive") {
		t.Fatal("nested array leaked secret")
	}
}

func TestRecordHistoryRejectsUnboundedOrUnscopedQueries(t *testing.T) {
	store := &historyFixtureStore{}
	svc := NewRecordHistoryService(store)
	valid := RecordHistoryQuery{TenantID: primitive.NewObjectID().Hex(), ProjectID: primitive.NewObjectID().Hex(), Schema: "items", RecordID: primitive.NewObjectID().Hex(), Page: 1, Limit: 20}
	for _, change := range []func(*RecordHistoryQuery){func(q *RecordHistoryQuery) { q.TenantID = "" }, func(q *RecordHistoryQuery) { q.ProjectID = "invalid" }, func(q *RecordHistoryQuery) { q.RecordID = "invalid" }, func(q *RecordHistoryQuery) { q.Limit = 101 }, func(q *RecordHistoryQuery) { q.Page = -1 }, func(q *RecordHistoryQuery) { q.Schema = "$bad" }} {
		q := valid
		change(&q)
		if _, err := svc.List(context.Background(), q); !errors.Is(err, ErrInvalidRecordHistoryRequest) {
			t.Fatalf("unsafe query accepted: %+v,%v", q, err)
		}
	}
	if store.calls != 0 {
		t.Fatal("invalid history query reached persistence")
	}
}

func TestRecordHistoryNeverUsesUnrelatedOrUnidentifiableBulkSnapshots(t *testing.T) {
	id := primitive.NewObjectID()
	other := primitive.NewObjectID()
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()
	store := &historyFixtureStore{events: []models.AuditLog{{TenantID: tenant, ProjectID: project, SchemaName: "items", DocumentIDs: []primitive.ObjectID{id, other}, Action: "bulk_update", After: bson.A{bson.M{"name": "unidentified private record"}}}, {TenantID: "another-tenant", ProjectID: project, SchemaName: "items", DocumentIDs: []primitive.ObjectID{id}, Action: "update", After: bson.M{"_id": id, "name": "other tenant private record"}}}}
	page, err := NewRecordHistoryService(store).List(context.Background(), RecordHistoryQuery{TenantID: tenant, ProjectID: project, Schema: "items", RecordID: id.Hex()})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].DetailsAvailable || len(page.Items[0].Changes) != 0 {
		t.Fatalf("guessed unrelated historical values: %+v", page.Items)
	}
}

func TestRecordHistoryRedactsSecretSuffixesAndFlatPaths(t *testing.T) {
	id := primitive.NewObjectID()
	doc, ok := historySnapshot(bson.M{"_id": id, "auth.password": "flat-path-secret", "resetToken": "reset-secret", "passwordConfirmation": "password-secret", "tokenCount": 3}, id, true)
	if !ok {
		t.Fatal("snapshot missing")
	}
	encoded, _ := json.Marshal(doc)
	if strings.Contains(string(encoded), "secret") || doc["tokenCount"] != int32(3) {
		t.Fatalf("secret redaction = %s", encoded)
	}
}

func TestRecordHistoryDoesNotInventMissingSideOfUpdate(t *testing.T) {
	id := primitive.NewObjectID()
	tenant, project := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()
	store := &historyFixtureStore{events: []models.AuditLog{{TenantID: tenant, ProjectID: project, SchemaName: "items", DocumentIDs: []primitive.ObjectID{id}, Action: "update", After: bson.M{"_id": id, "name": "Only the new value was captured"}}}}
	page, err := NewRecordHistoryService(store).List(context.Background(), RecordHistoryQuery{TenantID: tenant, ProjectID: project, Schema: "items", RecordID: id.Hex()})
	if err != nil {
		t.Fatal(err)
	}
	if page.Items[0].DetailsAvailable || len(page.Items[0].Changes) != 0 {
		t.Fatal("unknown old values were presented as absent fields")
	}
}

func TestRecordHistoryTracksEmptyObjectAddition(t *testing.T) {
	changes := []RecordChange{}
	diffHistoryMaps("", nil, bson.M{"settings": bson.M{}}, &changes)
	if len(changes) != 1 || changes[0].Field != "settings" || !changes[0].Added {
		t.Fatalf("empty object addition lost: %+v", changes)
	}
}

func TestRecordHistoryRedactsCommonCredentialAliases(t *testing.T) {
	for _, name := range []string{"secretKey", "secret_key", "clientSecretKey", "tokens", "refreshTokens", "secrets", "apiKeys", "API_KEYS", "privateKeys", "passwd", "pwd", "oldPwd", "authorizationHeader", "authorization_headers", "sessionId", "session_id", "browserSessionIds", "signingKey", "encryptionKeys", "auth.secret_key"} {
		t.Run(name, func(t *testing.T) {
			// Exercise the actual recursive projection, including objects in arrays.
			projected := redactHistoryMap(bson.M{"visible": "kept", "nested": bson.M{name: "private-value"}, "rows": bson.A{bson.M{name: "private-value", "label": "kept"}}})
			raw, _ := json.Marshal(projected)
			if strings.Contains(string(raw), "private-value") {
				t.Fatalf("credential alias %q was exposed: %s", name, raw)
			}
		})
	}
	for _, name := range []string{"tokenCount", "secretary", "publicKey", "apiKeyCount", "sessionDuration", "keyLabel", "secretsEnabled"} {
		if historySecretField(name) {
			t.Fatalf("ordinary field %q was redacted", name)
		}
	}
}
