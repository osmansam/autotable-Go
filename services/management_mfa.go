package services

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"image/png"
	"time"

	"github.com/google/uuid"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/utils"
	"github.com/pquerna/otp/totp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var (
	ErrMFAConflict          = models.ErrManagementMFAConflict
	ErrMFARequired          = errors.New("MFA verification required")
	ErrMFAUnavailable       = errors.New("MFA is temporarily unavailable")
	ErrMFAAlreadyEnabled    = errors.New("MFA is already enabled")
	ErrMFAEnrollmentExpired = errors.New("MFA enrollment expired or was replaced")
	ErrMFARateLimited       = errors.New("too many verification attempts; try again in five minutes")
)

type ManagementMFAStore interface {
	Load(context.Context, primitive.ObjectID) (*models.User, error)
	CompareAndSwap(context.Context, primitive.ObjectID, int64, models.ManagementMFAState) error
}

type ManagementMFAService struct {
	store         ManagementMFAStore
	encryptionKey string
	now           func() time.Time
}

type MFAEnrollment struct {
	ID            string    `json:"id"`
	Secret        string    `json:"secret"`
	OtpauthURL    string    `json:"otpauthUrl"`
	QRCodeDataURL string    `json:"qrCodeDataUrl"`
	ExpiresAt     time.Time `json:"expiresAt"`
}

// MFAMutationResult carries the exact authentication generation committed by
// this mutation. Callers must not derive it from an earlier account snapshot.
type MFAMutationResult struct {
	Evidence      models.ManagementAuthEvidence `json:"-"`
	RecoveryCodes []string                      `json:"recoveryCodes,omitempty"`
}

func mfaMutationResult(user *models.User, codes []string) MFAMutationResult {
	return MFAMutationResult{RecoveryCodes: codes, Evidence: models.ManagementAuthEvidence{MFAVersion: user.MFA.Version, MFAVerified: user.MFA.Enabled}}
}

func NewManagementMFAService(store ManagementMFAStore, encryptionKey string) *ManagementMFAService {
	return &ManagementMFAService{store: store, encryptionKey: encryptionKey, now: time.Now}
}

func (s *ManagementMFAService) mutate(ctx context.Context, id primitive.ObjectID, change func(*models.ManagementMFAState) error) (*models.User, error) {
	for range 5 {
		user, err := s.store.Load(ctx, id)
		if err != nil {
			return nil, err
		}
		if !user.IsActive {
			return nil, ErrMFAUnavailable
		}
		previous := user.MFA.Revision
		if err := change(&user.MFA); err != nil {
			return nil, err
		}
		user.MFA.Revision = previous + 1
		err = s.store.CompareAndSwap(ctx, id, previous, user.MFA)
		if errors.Is(err, ErrMFAConflict) {
			continue
		}
		return user, err
	}
	return nil, ErrMFAConflict
}

func (s *ManagementMFAService) Begin(ctx context.Context, id primitive.ObjectID, email string) (*MFAEnrollment, error) {
	if utils.ValidateMFAEncryptionKey(s.encryptionKey) != nil {
		return nil, ErrMFAUnavailable
	}
	key, err := totp.Generate(totp.GenerateOpts{Issuer: "AutoTable", AccountName: email, SecretSize: 20})
	if err != nil {
		return nil, err
	}
	sealed, err := utils.EncryptMFASecret(key.Secret(), s.encryptionKey, id.Hex())
	if err != nil {
		return nil, ErrMFAUnavailable
	}
	img, err := key.Image(240, 240)
	if err != nil {
		return nil, err
	}
	var qr bytes.Buffer
	if err := png.Encode(&qr, img); err != nil {
		return nil, err
	}
	enrollment := &MFAEnrollment{ID: uuid.NewString(), Secret: key.Secret(), OtpauthURL: key.URL(), QRCodeDataURL: "data:image/png;base64," + base64.StdEncoding.EncodeToString(qr.Bytes()), ExpiresAt: s.now().Add(10 * time.Minute)}
	_, err = s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		if state.Enabled {
			return ErrMFAAlreadyEnabled
		}
		state.PendingID = enrollment.ID
		state.PendingSecret = sealed
		state.PendingExpiresAt = &enrollment.ExpiresAt
		return nil
	})
	if err != nil {
		return nil, err
	}
	return enrollment, nil
}

func (s *ManagementMFAService) reserveAttempt(ctx context.Context, id primitive.ObjectID) error {
	_, err := s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		now := s.now()
		if state.AttemptWindowAt.IsZero() || !now.Before(state.AttemptWindowAt.Add(5*time.Minute)) {
			state.Attempts = 0
			state.AttemptWindowAt = now
		}
		if state.Attempts >= 5 {
			return ErrMFARateLimited
		}
		state.Attempts++
		return nil
	})
	return err
}

func (s *ManagementMFAService) Confirm(ctx context.Context, id primitive.ObjectID, pendingID, code string) (MFAMutationResult, error) {
	if err := s.reserveAttempt(ctx, id); err != nil {
		return MFAMutationResult{}, err
	}
	codes, hashes, err := utils.GenerateMFARecoveryCodes(id.Hex())
	if err != nil {
		return MFAMutationResult{}, err
	}
	user, err := s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		if state.Enabled {
			return ErrMFAAlreadyEnabled
		}
		if pendingID == "" || state.PendingID != pendingID || state.PendingExpiresAt == nil || !s.now().Before(*state.PendingExpiresAt) {
			return ErrMFAEnrollmentExpired
		}
		secret, err := utils.DecryptMFASecret(state.PendingSecret, s.encryptionKey, id.Hex())
		if err != nil {
			return ErrMFAUnavailable
		}
		step, err := utils.ValidateMFATOTP(code, secret, s.now(), -1)
		if err != nil {
			return utils.ErrInvalidMFACode
		}
		state.Enabled = true
		state.Version++
		state.Secret = state.PendingSecret
		state.LastUsedStep = step
		state.RecoveryHashes = hashes
		state.PendingID = ""
		state.PendingSecret = ""
		state.PendingExpiresAt = nil
		state.Attempts = 0
		return nil
	})
	if err != nil {
		return MFAMutationResult{}, err
	}
	return mfaMutationResult(user, codes), nil
}

func (s *ManagementMFAService) Verify(ctx context.Context, id primitive.ObjectID, code string) (models.ManagementAuthEvidence, error) {
	user, err := s.store.Load(ctx, id)
	if err != nil {
		return models.ManagementAuthEvidence{}, err
	}
	if !user.IsActive {
		return models.ManagementAuthEvidence{}, ErrMFAUnavailable
	}
	if !user.MFA.Enabled {
		return models.ManagementAuthEvidence{MFAVersion: user.MFA.Version}, nil
	}
	if code == "" {
		return models.ManagementAuthEvidence{}, ErrMFARequired
	}
	if len(code) > 128 {
		return models.ManagementAuthEvidence{}, utils.ErrInvalidMFACode
	}
	if err := s.reserveAttempt(ctx, id); err != nil {
		return models.ManagementAuthEvidence{}, err
	}
	user, err = s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		if !state.Enabled {
			return ErrMFAConflict
		}
		hash := utils.HashMFARecoveryCode(id.Hex(), code)
		for i, stored := range state.RecoveryHashes {
			if subtle.ConstantTimeCompare([]byte(hash), []byte(stored)) == 1 {
				state.RecoveryHashes = append(state.RecoveryHashes[:i:i], state.RecoveryHashes[i+1:]...)
				state.Attempts = 0
				return nil
			}
		}
		secret, err := utils.DecryptMFASecret(state.Secret, s.encryptionKey, id.Hex())
		if err != nil {
			return ErrMFAUnavailable
		}
		step, err := utils.ValidateMFATOTP(code, secret, s.now(), state.LastUsedStep)
		if err != nil {
			return utils.ErrInvalidMFACode
		}
		state.LastUsedStep = step
		state.Attempts = 0
		return nil
	})
	if err != nil {
		return models.ManagementAuthEvidence{}, err
	}
	return models.ManagementAuthEvidence{MFAVersion: user.MFA.Version, MFAVerified: true}, nil
}

func (s *ManagementMFAService) Disable(ctx context.Context, id primitive.ObjectID, code string) (MFAMutationResult, error) {
	evidence, err := s.Verify(ctx, id, code)
	if err != nil {
		return MFAMutationResult{}, err
	}
	if !evidence.MFAVerified {
		return MFAMutationResult{}, utils.ErrInvalidMFACode
	}
	user, err := s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		if state.Version != evidence.MFAVersion || !state.Enabled {
			return ErrMFAConflict
		}
		*state = models.ManagementMFAState{Version: state.Version + 1, Revision: state.Revision}
		return nil
	})
	if err != nil {
		return MFAMutationResult{}, err
	}
	return mfaMutationResult(user, nil), nil
}

func (s *ManagementMFAService) RegenerateRecoveryCodes(ctx context.Context, id primitive.ObjectID, code string) (MFAMutationResult, error) {
	evidence, err := s.Verify(ctx, id, code)
	if err != nil {
		return MFAMutationResult{}, err
	}
	if !evidence.MFAVerified {
		return MFAMutationResult{}, utils.ErrInvalidMFACode
	}
	codes, hashes, err := utils.GenerateMFARecoveryCodes(id.Hex())
	if err != nil {
		return MFAMutationResult{}, err
	}
	user, err := s.mutate(ctx, id, func(state *models.ManagementMFAState) error {
		if state.Version != evidence.MFAVersion || !state.Enabled {
			return ErrMFAConflict
		}
		state.Version++
		state.RecoveryHashes = hashes
		return nil
	})
	if err != nil {
		return MFAMutationResult{}, err
	}
	return mfaMutationResult(user, codes), nil
}
