package configs

import (
	"os"
	"strings"
)

// PasswordResetEnabled is off unless explicitly set, because a reset needs
// working email delivery.
func PasswordResetEnabled() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("PASSWORD_RESET_ENABLED")), "true")
}
