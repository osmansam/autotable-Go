package services

import (
	"context"
	"errors"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/osmansam/autotableGo/models"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var ErrInvalidRecordHistoryRequest = errors.New("invalid record history request")
var historySchemaName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_-]{0,127}$`)

type RecordHistoryQuery = models.RecordHistoryQuery
type RecordHistoryStore interface {
	List(context.Context, RecordHistoryQuery) ([]models.AuditLog, int64, error)
}
type RecordHistoryService struct{ store RecordHistoryStore }

func NewRecordHistoryService(store RecordHistoryStore) *RecordHistoryService {
	return &RecordHistoryService{store: store}
}

type RecordChange struct {
	Field   string      `json:"field"`
	Before  interface{} `json:"before"`
	After   interface{} `json:"after"`
	Added   bool        `json:"added,omitempty"`
	Removed bool        `json:"removed,omitempty"`
}
type RecordHistoryEntry struct {
	ID               string         `json:"id"`
	Timestamp        time.Time      `json:"timestamp"`
	Action           string         `json:"action"`
	UserID           string         `json:"userId,omitempty"`
	UserDisplayName  string         `json:"userDisplayName,omitempty"`
	Changes          []RecordChange `json:"changes"`
	DetailsAvailable bool           `json:"detailsAvailable"`
}
type RecordHistoryPage struct {
	Items      []RecordHistoryEntry `json:"items"`
	TotalItems int64                `json:"totalItems"`
	TotalPages int                  `json:"totalPages"`
	Page       int                  `json:"page"`
	Limit      int                  `json:"limit"`
	// HistoryDays is the plan's look-back window.
	HistoryDays int `json:"historyDays,omitempty"`
}

func (s *RecordHistoryService) List(ctx context.Context, q RecordHistoryQuery) (RecordHistoryPage, error) {
	if q.Page == 0 {
		q.Page = 1
	}
	if q.Limit == 0 {
		q.Limit = 20
	}
	if _, err := primitive.ObjectIDFromHex(q.TenantID); err != nil {
		return RecordHistoryPage{}, ErrInvalidRecordHistoryRequest
	}
	if _, err := primitive.ObjectIDFromHex(q.ProjectID); err != nil {
		return RecordHistoryPage{}, ErrInvalidRecordHistoryRequest
	}
	id, err := primitive.ObjectIDFromHex(q.RecordID)
	if err != nil || !historySchemaName.MatchString(q.Schema) || q.Page < 1 || q.Page > 100000 || q.Limit < 1 || q.Limit > 100 {
		return RecordHistoryPage{}, ErrInvalidRecordHistoryRequest
	}
	logs, total, err := s.store.List(ctx, q)
	if err != nil {
		return RecordHistoryPage{}, err
	}
	page := RecordHistoryPage{Items: []RecordHistoryEntry{}, TotalItems: total, TotalPages: int((total + int64(q.Limit) - 1) / int64(q.Limit)), Page: q.Page, Limit: q.Limit}
	for _, event := range logs {
		if event.TenantID != q.TenantID || event.ProjectID != q.ProjectID || event.SchemaName != q.Schema {
			continue
		}
		found := false
		for _, docID := range event.DocumentIDs {
			if docID == id {
				found = true
				break
			}
		}
		if !found {
			continue
		}
		before, beforeOK := historySnapshot(event.Before, id, len(event.DocumentIDs) == 1)
		after, afterOK := historySnapshot(event.After, id, len(event.DocumentIDs) == 1)
		detailsAvailable := beforeOK && afterOK
		switch event.Action {
		case "create", "bulk_create":
			detailsAvailable = afterOK
		case "delete", "bulk_delete":
			detailsAvailable = beforeOK
		}
		entry := RecordHistoryEntry{ID: event.ID.Hex(), Timestamp: event.Timestamp.Time(), Action: event.Action, UserDisplayName: event.UserDisplayName, Changes: []RecordChange{}, DetailsAvailable: detailsAvailable}
		if event.UserID != primitive.NilObjectID {
			entry.UserID = event.UserID.Hex()
		}
		if entry.UserDisplayName == "" {
			entry.UserDisplayName = event.UserEmail
		}
		if detailsAvailable {
			diffHistoryMaps("", before, after, &entry.Changes)
		}
		page.Items = append(page.Items, entry)
	}
	return page, nil
}

func historySnapshot(raw interface{}, id primitive.ObjectID, allowIDless bool) (bson.M, bool) {
	if raw == nil {
		return nil, false
	}
	encoded, err := bson.Marshal(bson.M{"value": raw})
	if err != nil {
		return nil, false
	}
	var wrapper bson.M
	if bson.Unmarshal(encoded, &wrapper) != nil {
		return nil, false
	}
	var pick func(interface{}, bool) (bson.M, bool)
	pick = func(value interface{}, single bool) (bson.M, bool) {
		switch v := value.(type) {
		case bson.M:
			stored, exists := v["_id"]
			matches := stored == id || stored == id.Hex()
			if !matches && (exists || !single) {
				return nil, false
			}
			return redactHistoryMap(v), true
		case bson.A:
			for _, item := range v {
				if doc, ok := pick(item, false); ok {
					return doc, true
				}
			}
		}
		return nil, false
	}
	return pick(wrapper["value"], allowIDless)
}

func historySecretField(name string) bool {
	for _, segment := range strings.FieldsFunc(name, func(r rune) bool { return r == '.' || r == '/' }) {
		if segment != name && historySecretField(segment) {
			return true
		}
	}
	key := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, name)
	if strings.HasPrefix(key, "password") {
		return true
	}
	for _, suffix := range []string{
		"password", "passwords", "passwordhash", "passwd", "pwd",
		"token", "tokens", "secret", "secrets", "secretkey", "secretkeys",
		"apikey", "apikeys", "privatekey", "privatekeys", "signingkey", "signingkeys", "encryptionkey", "encryptionkeys",
		"authorizationheader", "authorizationheaders", "sessionid", "sessionids",
		"recoverycodes", "recoveryhashes", "credentials",
	} {
		if strings.HasSuffix(key, suffix) {
			return true
		}
	}
	switch key {
	case "password", "passwordhash", "hashedpassword", "secret", "token", "accesstoken", "refreshtoken", "apikey", "authorization", "cookie", "cookies", "mfa", "mfasecret", "recoverycodes", "recoveryhashes", "clientsecret", "privatekey", "credentials":
		return true
	}
	return false
}
func redactHistoryValue(value interface{}) interface{} {
	switch v := value.(type) {
	case bson.M:
		return redactHistoryMap(v)
	case bson.A:
		out := make(bson.A, len(v))
		for i, item := range v {
			out[i] = redactHistoryValue(item)
		}
		return out
	default:
		return v
	}
}
func redactHistoryMap(value bson.M) bson.M {
	out := bson.M{}
	for key, v := range value {
		if key != "_id" && !historySecretField(key) {
			out[key] = redactHistoryValue(v)
		}
	}
	return out
}
func diffHistoryMaps(prefix string, before, after bson.M, changes *[]RecordChange) {
	keys := map[string]bool{}
	for k := range before {
		keys[k] = true
	}
	for k := range after {
		keys[k] = true
	}
	ordered := make([]string, 0, len(keys))
	for key := range keys {
		ordered = append(ordered, key)
	}
	sort.Strings(ordered)
	for _, key := range ordered {
		old, oldOK := before[key]
		next, nextOK := after[key]
		if oldOK == nextOK && reflect.DeepEqual(old, next) {
			continue
		}
		path := key
		if prefix != "" {
			path = prefix + "." + key
		}
		oldMap, oldIsMap := old.(bson.M)
		nextMap, nextIsMap := next.(bson.M)
		if (oldIsMap && nextIsMap) || (oldIsMap && !nextOK && len(oldMap) > 0) || (nextIsMap && !oldOK && len(nextMap) > 0) {
			diffHistoryMaps(path, oldMap, nextMap, changes)
			continue
		}
		*changes = append(*changes, RecordChange{Field: path, Before: old, After: next, Added: !oldOK, Removed: !nextOK})
	}
}
