package main

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"

	"github.com/osmansam/autotableGo/configs"
	"github.com/osmansam/autotableGo/models"
	"github.com/osmansam/autotableGo/services"
)

func setTestEmailEnvironment(t *testing.T) {
	t.Helper()
	for key, value := range map[string]string{
		"INVITATION_SMTP_HOST": "email-smtp.eu-central-1.amazonaws.com", "INVITATION_SMTP_PORT": "2587",
		"INVITATION_SMTP_TLS_MODE": "starttls", "INVITATION_SMTP_FROM": "AutoTable <noreply@example.test>",
		"INVITATION_SMTP_USERNAME": "synthetic-user", "INVITATION_SMTP_PASSWORD": "synthetic-password",
		"INVITATION_PANEL_URL":              "https://panel.example.test",
		"INVITATION_DELIVERY_KEYS_JSON":     `{"test":"MTIzNDU2Nzg5MDEyMzQ1Njc4OTAxMjM0NTY3ODkwMTI="}`,
		"INVITATION_DELIVERY_ACTIVE_KEY_ID": "test",
	} {
		t.Setenv(key, value)
	}
}

func TestTestEmailUsesApplicationSettingsWithoutPrintingCredentials(t *testing.T) {
	setTestEmailEnvironment(t)
	var out bytes.Buffer
	sent := 0
	err := runTestEmail(context.Background(), []string{"--to", "owner@example.test"}, &out, func(_ context.Context, cfg configs.InvitationMailConfig, message models.InvitationMessage) error {
		sent++
		if cfg.Port != 2587 || cfg.TLSMode != "starttls" || message.To != "owner@example.test" {
			t.Errorf("unexpected delivery through port %d (%s) to %q", cfg.Port, cfg.TLSMode, message.To)
		}
		return nil
	})
	if err != nil || sent != 1 {
		t.Fatalf("sent %d messages, error %v", sent, err)
	}
	if strings.Contains(out.String(), "synthetic-") {
		t.Fatal("credentials printed")
	}
}

func TestTestEmailRejectsBadInputBeforeSending(t *testing.T) {
	send := func(context.Context, configs.InvitationMailConfig, models.InvitationMessage) error {
		t.Error("message sent")
		return nil
	}
	setTestEmailEnvironment(t)
	for _, args := range [][]string{nil, {"--to", "invalid"}, {"--to", "Owner <owner@example.test>"}, {"--to", "a@example.test", "b@example.test"}} {
		if err := runTestEmail(context.Background(), args, io.Discard, send); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
	for _, key := range []string{"INVITATION_SMTP_HOST", "INVITATION_SMTP_PASSWORD", "INVITATION_DELIVERY_KEYS_JSON"} {
		t.Run(key, func(t *testing.T) {
			t.Setenv(key, "")
			if err := runTestEmail(context.Background(), []string{"--to", "owner@example.test"}, io.Discard, send); err == nil {
				t.Error("incomplete settings accepted")
			}
		})
	}
}

func TestTestEmailExplainsFailures(t *testing.T) {
	setTestEmailEnvironment(t)
	for cause, want := range map[error]string{
		services.ErrSMTPConnection:     "2587",
		services.ErrSMTPAuthentication: "not AWS access keys",
		services.ErrSMTPMessage:        "production access",
	} {
		err := runTestEmail(context.Background(), []string{"--to", "owner@example.test"}, io.Discard, func(context.Context, configs.InvitationMailConfig, models.InvitationMessage) error { return cause })
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: got %v, want %q", cause, err, want)
		}
	}
}
