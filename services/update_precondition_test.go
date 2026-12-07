package services

import (
	"net/http"
	"testing"

	"go.mongodb.org/mongo-driver/bson"
)

func TestUpdateVersionPrecondition(t *testing.T) {
	for _, raw := range []string{"3", `"3"`} {
		filter := bson.M{"_id": "record", "ownerId": "owner"}
		patch := map[string]interface{}{"version": 1, "title": "New title"}
		if err := applyUpdateVersionPrecondition(raw, filter, patch); err != nil {
			t.Fatal(err)
		}
		if filter["version"] != int64(3) || filter["ownerId"] != "owner" || patch["version"] != 4 || patch["title"] != "New title" {
			t.Fatalf("filter=%v patch=%v", filter, patch)
		}
	}
}

func TestUpdateVersionPreconditionRejectsAmbiguousValues(t *testing.T) {
	for _, raw := range []string{"*", "-1", "1,2", `W/"3"`, "1.2", "9223372036854775807", `"3`, " 3"} {
		filter, patch := bson.M{}, map[string]interface{}{}
		err := applyUpdateVersionPrecondition(raw, filter, patch)
		serviceErr, ok := err.(*ServiceError)
		if !ok || serviceErr.Status != http.StatusBadRequest || len(filter) != 0 || len(patch) != 0 {
			t.Fatalf("%q: filter=%v patch=%v err=%v", raw, filter, patch, err)
		}
	}
}

func TestUnconditionalUpdateRemainsCompatible(t *testing.T) {
	filter, patch := bson.M{"_id": "record"}, map[string]interface{}{"title": "New"}
	if err := applyUpdateVersionPrecondition("", filter, patch); err != nil || len(filter) != 1 || len(patch) != 1 {
		t.Fatalf("filter=%v patch=%v err=%v", filter, patch, err)
	}
}
