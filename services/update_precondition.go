package services

import (
	"math"
	"net/http"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/bson"
)

// If-Match uses the numeric document version. Keeping the condition in the
// Mongo selector protects the write even when another transaction commits
// after the record was read. Updates without a precondition stay compatible.
func applyUpdateVersionPrecondition(raw string, selector bson.M, patch map[string]interface{}) error {
	if raw == "" {
		return nil
	}
	value := raw
	if strings.HasPrefix(value, `"`) && strings.HasSuffix(value, `"`) && len(value) >= 2 {
		value = value[1 : len(value)-1]
	}
	version, err := strconv.ParseInt(value, 10, 64)
	if err != nil || version < 0 || version >= int64(math.MaxInt) || strconv.FormatInt(version, 10) != value {
		return &ServiceError{Status: http.StatusBadRequest, Message: "If-Match must contain one non-negative numeric document version"}
	}
	selector["version"] = version
	patch["version"] = int(version + 1)
	return nil
}

func versionPreconditionFailed() error {
	return &ServiceError{Status: http.StatusConflict, Message: "The record changed. Refresh and retry."}
}
