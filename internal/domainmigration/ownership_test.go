package domainmigration

import (
	"context"
	"github.com/osmansam/autotableGo/models"
	"testing"
	"time"
)

type ownershipDNSFunc func(context.Context, string) ([]string, error)

func (f ownershipDNSFunc) LookupTXT(c context.Context, name string) ([]string, error) {
	return f(c, name)
}
func TestDomainMigrationProofCompletionMustPrecedeReservationDeadline(t *testing.T) {
	start := time.Now().UTC()
	expiry := start.Add(50 * time.Millisecond)
	d := models.ProjectDomain{Ownership: models.DomainObservation{Status: models.DomainPending}, ReservationExpiresAt: expiry, Challenge: models.DomainDNSRecord{Name: "proof.example.test", Value: "fresh-proof"}}
	dns := ownershipDNSFunc(func(context.Context, string) ([]string, error) {
		time.Sleep(time.Until(expiry.Add(2 * time.Millisecond)))
		return []string{"fresh-proof"}, nil
	})
	got := freshOwnership(context.Background(), dns, d, start)
	if got.Status == models.DomainReady || got.CheckedAt.Before(expiry) || got.ErrorCode != "migration_challenge_expired" {
		t.Fatalf("late proof accepted using lookup-start time: %+v expiry=%v", got, expiry)
	}
}
