package utils

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"
)

var ErrInvalidMFACode = errors.New("invalid or already used verification code")

func mfaCipher(encodedKey string) (cipher.AEAD, error) {
	key, err := base64.StdEncoding.DecodeString(encodedKey)
	if err != nil || len(key) != 32 {
		return nil, errors.New("MFA encryption requires a base64-encoded 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(block)
}

func ValidateMFAEncryptionKey(encodedKey string) error { _, err := mfaCipher(encodedKey); return err }

func EncryptMFASecret(secret, encodedKey, accountID string) (string, error) {
	gcm, err := mfaCipher(encodedKey)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(secret), []byte("autotable-management-mfa:"+accountID))), nil
}

func DecryptMFASecret(sealed, encodedKey, accountID string) (string, error) {
	gcm, err := mfaCipher(encodedKey)
	if err != nil {
		return "", err
	}
	data, err := base64.StdEncoding.DecodeString(sealed)
	if err != nil || len(data) < gcm.NonceSize()+gcm.Overhead() {
		return "", errors.New("invalid encrypted MFA secret")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], []byte("autotable-management-mfa:"+accountID))
	if err != nil {
		return "", errors.New("invalid encrypted MFA secret")
	}
	return string(plain), nil
}

// ValidateMFATOTP returns the matched counter so the database can atomically
// consume it. A successful local check alone never authorizes authentication.
func ValidateMFATOTP(code, secret string, now time.Time, lastStep int64) (int64, error) {
	if len(code) != 6 {
		return 0, ErrInvalidMFACode
	}
	for _, c := range code {
		if c < '0' || c > '9' {
			return 0, ErrInvalidMFACode
		}
	}
	step := now.Unix() / 30
	for _, offset := range []int64{0, -1, 1} {
		candidate := step + offset
		if candidate < 0 || candidate <= lastStep {
			continue
		}
		valid, err := totp.ValidateCustom(code, secret, time.Unix(candidate*30, 0), totp.ValidateOpts{Period: 30, Skew: 0, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1})
		if err != nil {
			return 0, err
		}
		if valid {
			return candidate, nil
		}
	}
	return 0, ErrInvalidMFACode
}

func HashMFARecoveryCode(accountID, code string) string {
	normalized := strings.ToUpper(strings.ReplaceAll(strings.TrimSpace(code), "-", ""))
	digest := sha256.Sum256([]byte("autotable-mfa-recovery:" + accountID + ":" + normalized))
	return hex.EncodeToString(digest[:])
}

func GenerateMFARecoveryCodes(accountID string) ([]string, []string, error) {
	codes, hashes := make([]string, 10), make([]string, 10)
	for i := range codes {
		var random [16]byte
		if _, err := rand.Read(random[:]); err != nil {
			return nil, nil, err
		}
		v := strings.ToUpper(hex.EncodeToString(random[:]))
		codes[i] = v[:8] + "-" + v[8:16] + "-" + v[16:24] + "-" + v[24:]
		hashes[i] = HashMFARecoveryCode(accountID, codes[i])
	}
	return codes, hashes, nil
}
