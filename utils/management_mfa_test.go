package utils

import (
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"github.com/osmansam/autotableGo/models"
)

func TestMFAEncryptionBindsSecretToAccount(t *testing.T) {
	key := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("k", 32)))
	sealed, err := EncryptMFASecret("JBSWY3DPEHPK3PXP", key, "account-a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sealed, "JBSWY3DPEHPK3PXP") {
		t.Fatal("secret persisted in plaintext")
	}
	if got, err := DecryptMFASecret(sealed, key, "account-a"); err != nil || got != "JBSWY3DPEHPK3PXP" {
		t.Fatalf("roundtrip = %q, %v", got, err)
	}
	if _, err := DecryptMFASecret(sealed, key, "account-b"); err == nil {
		t.Fatal("another account could decrypt secret")
	}
	if _, err := EncryptMFASecret("secret", "bad-key", "account-a"); err == nil {
		t.Fatal("accepted invalid key")
	}
	if _, err := DecryptMFASecret(sealed[:len(sealed)-4]+"AAAA", key, "account-a"); err == nil {
		t.Fatal("accepted modified ciphertext")
	}
}

func TestMFATOTPUsesKnownVectorAndRejectsReplay(t *testing.T) {
	// RFC 6238 SHA-1 fixture, truncated to six digits for authenticator compatibility.
	secret := "GEZDGNBVGY3TQOJQGEZDGNBVGY3TQOJQ"
	step, err := ValidateMFATOTP("287082", secret, time.Unix(59, 0), -1)
	if err != nil || step != 1 {
		t.Fatalf("known vector = %d, %v", step, err)
	}
	if _, err := ValidateMFATOTP("287082", secret, time.Unix(59, 0), 1); err == nil {
		t.Fatal("accepted replayed code")
	}
	if _, err := ValidateMFATOTP("287082", secret, time.Unix(151, 0), -1); err == nil {
		t.Fatal("accepted expired code")
	}
	for _, code := range []string{"", "123", "0000000", "12a456", " 287082"} {
		if _, err := ValidateMFATOTP(code, secret, time.Unix(59, 0), -1); err == nil {
			t.Fatalf("accepted malformed code %q", code)
		}
	}
}

func TestMFARecoveryCodesAreUniqueAndAccountBound(t *testing.T) {
	codes, hashes, err := GenerateMFARecoveryCodes("account-a")
	if err != nil || len(codes) != 10 || len(hashes) != 10 {
		t.Fatalf("recovery generation = %d/%d, %v", len(codes), len(hashes), err)
	}
	seen := map[string]bool{}
	for i, code := range codes {
		if seen[code] || len(code) < 20 || strings.Contains(hashes[i], code) {
			t.Fatal("weak, repeated, or plaintext recovery code")
		}
		seen[code] = true
		if HashMFARecoveryCode("account-a", strings.ToLower(code)) != hashes[i] {
			t.Fatal("normalization changed recovery identity")
		}
		if HashMFARecoveryCode("account-b", code) == hashes[i] {
			t.Fatal("recovery hash not account-bound")
		}
	}
}

func TestMFATokenEvidenceSurvivesFamilyRotation(t *testing.T) {
	t.Setenv("TENANT_JWT_SECRET", "mfa-test-signing-key")
	evidence := models.ManagementAuthEvidence{MFAVersion: 9, MFAVerified: true}
	tokens, err := GenerateTenantTokensForFamily("user", "owner@example.test", "tenant", "", []string{models.TenantRoleOwner}, string(models.RoleScopeTenant), "family", evidence)
	if err != nil {
		t.Fatal(err)
	}
	access, err := ParseTenantToken(tokens.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := ParseTenantRefreshToken(tokens.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if access.MFAVersion != 9 || !access.MFAVerified || refresh.MFAVersion != 9 || !refresh.MFAVerified {
		t.Fatal("signed tokens lost verified authentication generation")
	}
	next, err := GenerateTenantTokensForFamily(refresh.UserID, refresh.Email, refresh.TenantID, "", refresh.Roles, refresh.RoleScope, refresh.FamilyID, refresh.ManagementAuthEvidence)
	if err != nil {
		t.Fatal(err)
	}
	rotated, err := ParseTenantRefreshToken(next.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.MFAVersion != 9 || !rotated.MFAVerified || rotated.FamilyID != "family" {
		t.Fatal("rotation changed authentication evidence")
	}
}
