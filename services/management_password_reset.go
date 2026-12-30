package services

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/url"
	"time"

	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/repositories"
	"github.com/osmansam/autotableGo/utils"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"golang.org/x/crypto/bcrypt"
)

const (
	passwordResetLifetime    = 30 * time.Minute
	passwordResetCooldown    = time.Minute
	passwordResetWindow      = time.Hour
	passwordResetWindowLimit = 5
	passwordResetMailTries   = 10
)

var ErrPasswordResetPassword = errors.New("password must be 8 to 72 bytes")

type ManagementPasswordResetService struct {
	repository *repositories.ManagementPasswordResetRepository
	config     configs.InvitationMailConfig
	keys       *utils.InvitationKeyring
	now        func() time.Time
}

func NewManagementPasswordResetService(db *mongo.Database, cfg configs.InvitationMailConfig, keys *utils.InvitationKeyring) *ManagementPasswordResetService {
	return &ManagementPasswordResetService{repository: repositories.NewManagementPasswordResetRepository(db), config: cfg, keys: keys, now: time.Now}
}

// Request queues a reset email when the address belongs to an active account.
// Unknown, disabled and rate-limited addresses return nil as well, so callers
// cannot learn whether an account exists.
func (s *ManagementPasswordResetService) Request(ctx context.Context, email string) error {
	email, err := normalizedInvitationEmail(email)
	if err != nil {
		return nil
	}
	account, err := s.repository.FindAccount(ctx, email)
	if err != nil || account == nil {
		return err
	}
	previous, err := s.repository.Get(ctx, account.ID)
	if err != nil {
		return err
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	windowStart, requests := now, 1
	if previous != nil {
		if now.Before(previous.RequestedAt.Add(passwordResetCooldown)) {
			return nil
		}
		if now.Before(previous.WindowStartedAt.Add(passwordResetWindow)) {
			if previous.WindowRequests >= passwordResetWindowLimit {
				return nil
			}
			windowStart, requests = previous.WindowStartedAt, previous.WindowRequests+1
		}
	}
	raw, hash, err := utils.GenerateInvitationToken()
	if err != nil {
		return err
	}
	link, err := url.Parse(s.config.PanelURL)
	if err != nil || link.Scheme != "https" || link.Host == "" {
		return ErrInvitationConfiguration
	}
	link.Path, link.Fragment = "/reset-password", raw
	mailID, payload, err := s.seal(account.ID, account.NormalizedEmail, "Reset your AutoTable password", fmt.Sprintf(
		"We received a request to reset your AutoTable password.\n\nChoose a new password:\n%s\n\nThis link works once and expires in 30 minutes. If you asked more than once, use the newest email.\n\nIf you did not ask for this, ignore this email. Your password has not changed.\n", link.String()))
	if err != nil {
		return err
	}
	return s.repository.Replace(ctx, previous, models.ManagementPasswordReset{
		UserID: account.ID, NormalizedEmail: account.NormalizedEmail, AccountVersion: account.AccountVersion,
		TokenHash: hash, ExpiresAt: now.Add(passwordResetLifetime), RequestedAt: now,
		WindowStartedAt: windowStart, WindowRequests: requests,
		MailID: mailID, MailStatus: "queued", EncryptedPayload: payload, NextAttemptAt: now,
		PurgeAt: windowStart.Add(passwordResetWindow + passwordResetLifetime),
	})
}

func (s *ManagementPasswordResetService) Complete(ctx context.Context, token string, password []byte) error {
	if len(password) < 8 || len(password) > 72 {
		return ErrPasswordResetPassword
	}
	if token == "" || len(token) > 128 {
		return repositories.ErrPasswordResetInvalid
	}
	now := s.now().UTC().Truncate(time.Millisecond)
	reset, err := s.repository.FindToken(ctx, utils.HashInvitationToken(token), now)
	if err != nil {
		return err
	}
	if reset == nil {
		return repositories.ErrPasswordResetInvalid
	}
	// Hash only for a valid link, so guesses cannot consume bcrypt time.
	hash, err := bcrypt.GenerateFromPassword(password, bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	mailID, payload, err := s.seal(reset.UserID, reset.NormalizedEmail, "Your AutoTable password was changed",
		"Your AutoTable password was changed and all devices were signed out.\n\nIf you did not do this, reset your password again now and contact your workspace administrator.\n")
	if err != nil {
		return err
	}
	return s.repository.Complete(ctx, *reset, string(hash), mailID, payload, now)
}

func passwordResetAAD(user primitive.ObjectID, mailID string) string {
	return "password_reset:" + user.Hex() + ":" + mailID
}

func (s *ManagementPasswordResetService) seal(user primitive.ObjectID, to, subject, body string) (string, string, error) {
	mailID := primitive.NewObjectID().Hex()
	panel, err := url.Parse(s.config.PanelURL)
	if err != nil {
		return "", "", ErrInvitationConfiguration
	}
	payload, err := json.Marshal(models.InvitationMessage{To: to, MessageID: "autotable." + mailID + ".password@" + panel.Hostname(), Subject: subject, TextBody: body})
	if err != nil {
		return "", "", err
	}
	sealed, err := s.keys.Seal(payload, passwordResetAAD(user, mailID))
	return mailID, sealed, err
}

// DeliverNext sends one queued email and reports whether it found one.
func (s *ManagementPasswordResetService) DeliverNext(ctx context.Context, worker string, transport MailTransport) (bool, error) {
	now := s.now().UTC()
	job, err := s.repository.LeaseMail(ctx, worker, now)
	if err != nil || job == nil {
		return false, err
	}
	// Do not send a link that has already expired.
	if job.Attempts > passwordResetMailTries || (job.TokenHash != "" && !job.ExpiresAt.After(now)) {
		return true, s.repository.FinishMail(ctx, *job, "failed", now)
	}
	message, err := s.open(*job)
	if err == nil {
		err = transport.Send(ctx, message)
	}
	if err == nil {
		return true, s.repository.FinishMail(ctx, *job, "sent", now)
	}
	// The transport's errors contain no address, link or credential.
	log.Printf("Password reset email attempt %d failed: %v", job.Attempts, err)
	return true, s.repository.FinishMail(ctx, *job, "queued", now.Add(invitationRetryDelay(job.Attempts)))
}

func (s *ManagementPasswordResetService) open(job models.ManagementPasswordReset) (models.InvitationMessage, error) {
	var message models.InvitationMessage
	plaintext, err := s.keys.Open(job.EncryptedPayload, passwordResetAAD(job.UserID, job.MailID))
	if err != nil {
		return message, err
	}
	defer clear(plaintext)
	if json.Unmarshal(plaintext, &message) != nil || message.To != job.NormalizedEmail {
		return message, errors.New("invalid password reset message")
	}
	return message, nil
}

func StartManagementPasswordResetWorker(ctx context.Context, service *ManagementPasswordResetService, transport MailTransport, workerID string, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			for i := 0; i < 10; i++ {
				taskCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
				found, err := service.DeliverNext(taskCtx, workerID, transport)
				cancel()
				if err != nil {
					log.Print("Password reset email queue is unavailable; retry scheduled")
				}
				if err != nil || !found {
					break
				}
			}
		}
	}
}
