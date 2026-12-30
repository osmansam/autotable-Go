package services

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

type memoryMFAStore struct {
	mu   sync.Mutex
	user models.User
}

func (s *memoryMFAStore) Load(_ context.Context, id primitive.ObjectID) (*models.User, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.user.ID {
		return nil, errors.New("unknown account")
	}
	u := s.user
	u.MFA.RecoveryHashes = append([]string(nil), u.MFA.RecoveryHashes...)
	return &u, nil
}
func (s *memoryMFAStore) CompareAndSwap(_ context.Context, id primitive.ObjectID, revision int64, state models.ManagementMFAState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.user.ID || !s.user.IsActive || revision != s.user.MFA.Revision {
		return ErrMFAConflict
	}
	s.user.MFA = state
	return nil
}
func mfaFixture(t *testing.T) (*ManagementMFAService, *memoryMFAStore, *time.Time) {
	t.Helper()
	now := time.Unix(1800000000, 0)
	store := &memoryMFAStore{user: models.User{ID: primitive.NewObjectID(), Email: "owner@example.test", IsActive: true}}
	svc := NewManagementMFAService(store, base64.StdEncoding.EncodeToString([]byte(strings.Repeat("m", 32))))
	svc.now = func() time.Time { return now }
	return svc, store, &now
}
func enableMFA(t *testing.T, s *ManagementMFAService, store *memoryMFAStore, now time.Time) []string {
	t.Helper()
	ctx := context.Background()
	enrollment, err := s.Begin(ctx, store.user.ID, store.user.Email)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(store.user.MFA.PendingSecret, enrollment.Secret) {
		t.Fatal("plaintext enrollment secret")
	}
	code, _ := totp.GenerateCode(enrollment.Secret, now)
	codes, err := s.Confirm(ctx, store.user.ID, enrollment.ID, code)
	if err != nil {
		t.Fatal(err)
	}
	if codes.Evidence.MFAVersion != 1 || !codes.Evidence.MFAVerified {
		t.Fatalf("wrong committed enrollment evidence: %+v", codes.Evidence)
	}
	return codes.RecoveryCodes
}
func TestMFAEnrollmentAndReplayProtection(t *testing.T) {
	s, store, now := mfaFixture(t)
	ctx := context.Background()
	codes := enableMFA(t, s, store, *now)
	if len(codes) != 10 || !store.user.MFA.Enabled || store.user.MFA.Version != 1 {
		t.Fatal("enrollment did not activate MFA")
	}
	if _, err := s.Verify(ctx, store.user.ID, ""); !errors.Is(err, ErrMFARequired) {
		t.Fatalf("missing factor = %v", err)
	}
	secret, _ := utils.DecryptMFASecret(store.user.MFA.Secret, s.encryptionKey, store.user.ID.Hex())
	code, _ := totp.GenerateCode(secret, *now)
	if _, err := s.Verify(ctx, store.user.ID, code); !errors.Is(err, utils.ErrInvalidMFACode) {
		t.Fatalf("enrollment replay = %v", err)
	}
	*now = now.Add(30 * time.Second)
	code, _ = totp.GenerateCode(secret, *now)
	evidence, err := s.Verify(ctx, store.user.ID, code)
	if err != nil || !evidence.MFAVerified || evidence.MFAVersion != 1 {
		t.Fatalf("factor authentication = %+v, %v", evidence, err)
	}
	if _, err := s.Verify(ctx, store.user.ID, code); !errors.Is(err, utils.ErrInvalidMFACode) {
		t.Fatalf("replayed login = %v", err)
	}
}
func TestMFARecoveryCodeHasOneWinnerUnderConcurrency(t *testing.T) {
	s, store, now := mfaFixture(t)
	codes := enableMFA(t, s, store, *now)
	var wg sync.WaitGroup
	outcomes := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Verify(context.Background(), store.user.ID, codes[0])
			outcomes <- err
		}()
	}
	wg.Wait()
	close(outcomes)
	successes := 0
	for err := range outcomes {
		if err == nil {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("recovery code succeeded %d times", successes)
	}
	if len(store.user.MFA.RecoveryHashes) != 9 {
		t.Fatal("recovery code not removed")
	}
}
func TestMFAEnrollmentExpiresAndCannotBeReplacedAfterActivation(t *testing.T) {
	s, store, now := mfaFixture(t)
	ctx := context.Background()
	enrollment, err := s.Begin(ctx, store.user.ID, store.user.Email)
	if err != nil {
		t.Fatal(err)
	}
	*now = now.Add(10 * time.Minute)
	code, _ := totp.GenerateCode(enrollment.Secret, *now)
	if _, err := s.Confirm(ctx, store.user.ID, enrollment.ID, code); !errors.Is(err, ErrMFAEnrollmentExpired) {
		t.Fatalf("expired enrollment = %v", err)
	}
	if store.user.MFA.Enabled {
		t.Fatal("expired enrollment activated MFA")
	}
	enableMFA(t, s, store, *now)
	if _, err := s.Begin(ctx, store.user.ID, store.user.Email); !errors.Is(err, ErrMFAAlreadyEnabled) {
		t.Fatalf("replaced active secret: %v", err)
	}
}
func TestMFAAccountAttemptLimitSurvivesNewEnrollment(t *testing.T) {
	s, store, now := mfaFixture(t)
	ctx := context.Background()
	enableMFA(t, s, store, *now)
	for range 5 {
		if _, err := s.Verify(ctx, store.user.ID, "invalid"); !errors.Is(err, utils.ErrInvalidMFACode) {
			t.Fatal(err)
		}
	}
	if _, err := s.Verify(ctx, store.user.ID, "invalid"); !errors.Is(err, ErrMFARateLimited) {
		t.Fatalf("unbounded factor attempts: %v", err)
	}
	*now = now.Add(5 * time.Minute)
	if _, err := s.Verify(ctx, store.user.ID, "invalid"); !errors.Is(err, utils.ErrInvalidMFACode) {
		t.Fatalf("window failed to reset: %v", err)
	}
}
func TestMFADisableAndRegenerationInvalidateOldEvidence(t *testing.T) {
	s, store, now := mfaFixture(t)
	ctx := context.Background()
	codes := enableMFA(t, s, store, *now)
	newCodes, err := s.RegenerateRecoveryCodes(ctx, store.user.ID, codes[0])
	if err != nil {
		t.Fatal(err)
	}
	if newCodes.Evidence.MFAVersion != 2 || !newCodes.Evidence.MFAVerified {
		t.Fatalf("wrong committed regeneration evidence: %+v", newCodes.Evidence)
	}
	if store.user.MFA.Version != 2 || len(newCodes.RecoveryCodes) != 10 {
		t.Fatal("regeneration did not invalidate old sessions")
	}
	if _, err := s.Verify(ctx, store.user.ID, codes[1]); !errors.Is(err, utils.ErrInvalidMFACode) {
		t.Fatal("old recovery code still works")
	}
	if disabled, err := s.Disable(ctx, store.user.ID, newCodes.RecoveryCodes[0]); err != nil {
		t.Fatal(err)
	} else if disabled.Evidence.MFAVersion != 3 || disabled.Evidence.MFAVerified {
		t.Fatalf("wrong committed disable evidence: %+v", disabled.Evidence)
	}
	if store.user.MFA.Enabled || store.user.MFA.Version != 3 || store.user.MFA.Secret != "" || len(store.user.MFA.RecoveryHashes) != 0 {
		t.Fatal("disable retained secret or old generation")
	}
	evidence, err := s.Verify(ctx, store.user.ID, "")
	if err != nil || evidence.MFAVersion != 3 || evidence.MFAVerified {
		t.Fatalf("disabled evidence = %+v,%v", evidence, err)
	}
}
func TestMFAMissingEncryptionKeyFailsClosed(t *testing.T) {
	s, store, now := mfaFixture(t)
	codes := enableMFA(t, s, store, *now)
	s.encryptionKey = ""
	if _, err := s.Begin(context.Background(), primitive.NewObjectID(), "x@example.test"); !errors.Is(err, ErrMFAUnavailable) {
		t.Fatal(err)
	}
	if _, err := s.Verify(context.Background(), store.user.ID, "123456"); !errors.Is(err, ErrMFAUnavailable) {
		t.Fatalf("missing key allowed TOTP: %v", err)
	}
	// Independent recovery codes remain usable when the authenticator key is unavailable.
	if _, err := s.Verify(context.Background(), store.user.ID, codes[0]); err != nil {
		t.Fatalf("recovery unavailable with lost key: %v", err)
	}
}

func TestMFASuccessfulVerificationDoesNotLockAccount(t *testing.T) {
	s, store, now := mfaFixture(t)
	codes := enableMFA(t, s, store, *now)
	for _, code := range codes[:6] {
		if _, err := s.Verify(context.Background(), store.user.ID, code); err != nil {
			t.Fatalf("successful authentication exhausted failure budget: %v", err)
		}
	}
}
