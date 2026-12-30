package models

import "time"

type RecordHistoryQuery struct {
	TenantID, ProjectID, Schema, RecordID string
	Page, Limit                           int
	// Since hides older events; the workspace plan decides how far back to look.
	Since time.Time
}
