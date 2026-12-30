package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/mail"
	"time"

	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const testEmailCommand = "send-test-email"

type testEmailSender func(context.Context, configs.InvitationMailConfig, models.InvitationMessage) error

func sendTestEmail(ctx context.Context, cfg configs.InvitationMailConfig, message models.InvitationMessage) error {
	return services.NewSMTPInvitationTransport(cfg).Send(ctx, message)
}

// runTestEmail sends one message with the application's own mail settings. It
// never opens the database, starts the API or prints a credential.
func runTestEmail(ctx context.Context, args []string, out io.Writer, send testEmailSender) error {
	flags := flag.NewFlagSet(testEmailCommand, flag.ContinueOnError)
	flags.SetOutput(out)
	to := flags.String("to", "", "address that receives the test message")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if address, err := mail.ParseAddress(*to); err != nil || address.Address != *to || flags.NArg() > 0 {
		return fmt.Errorf("usage: %s --to name@example.com", testEmailCommand)
	}
	cfg, err := configs.LoadInvitationMailConfig()
	if err != nil {
		return fmt.Errorf("mail settings are incomplete: %w", err)
	}
	if _, _, err := services.ValidateInvitationConfiguration(); err != nil {
		return errors.New("INVITATION_DELIVERY_KEYS_JSON must contain the active key as base64 of 32 random bytes")
	}
	from, err := mail.ParseAddress(cfg.From)
	if err != nil {
		return errors.New("valid INVITATION_SMTP_FROM is required")
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := fmt.Fprintf(out, "Sending from %s to %s through %s:%d\n", from.Address, *to, cfg.Host, cfg.Port); err != nil {
		return err
	}
	if err := send(ctx, cfg, models.InvitationMessage{
		To:        *to,
		MessageID: primitive.NewObjectID().Hex() + "@autotable.invalid",
		Subject:   "AutoTable test email",
		TextBody:  "This is a test. AutoTable can send email with its current settings.\n",
	}); err != nil {
		return fmt.Errorf("not sent: %w%s", err, testEmailHint(err))
	}
	_, err = fmt.Fprintln(out, "Accepted by the mail server. Check the inbox and the spam folder.")
	return err
}

func testEmailHint(err error) string {
	switch {
	case errors.Is(err, services.ErrSMTPConnection):
		return "\nCheck the host and port. DigitalOcean blocks 25, 465 and 587; use INVITATION_SMTP_PORT=2587 for Amazon SES."
	case errors.Is(err, services.ErrSMTPAuthentication):
		return "\nUse the SMTP username and password created in the Amazon SES console for this region, not AWS access keys."
	case errors.Is(err, services.ErrSMTPSender), errors.Is(err, services.ErrSMTPRecipient), errors.Is(err, services.ErrSMTPMessage):
		return "\nVerify the sender in Amazon SES in this region. Until SES approves production access, the recipient must be verified too."
	}
	return ""
}
