package auth

import (
	"context"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const SessionMaxAgeSeconds = 30 * 24 * 60 * 60

const (
	sessionCookieName = "dsession"
	sessionFormat     = "2"
)

const fingerprintLabel = "dispatch signing key fingerprint v1"

type SigningKeys struct {
	keys []string
}

func ParseSigningKeys(setting string) (SigningKeys, error) {
	entries, err := parseSettingEntries(setting)
	if err != nil {
		return SigningKeys{}, err
	}
	return SigningKeys{keys: entries}, nil
}

func SingleSigningKey(key string) SigningKeys {
	if key == "" {
		return SigningKeys{}
	}
	return SigningKeys{keys: []string{key}}
}

func (k SigningKeys) Empty() bool {
	return len(k.keys) == 0
}

func (k SigningKeys) Derive(info string) [][]byte {
	derived := make([][]byte, 0, len(k.keys))
	for _, key := range k.keys {
		derived = append(derived, deriveKey(key, info))
	}
	return derived
}

func deriveKey(key, info string) []byte {
	derived, err := hkdf.Key(sha256.New, []byte(key), nil, info, sha256.Size)
	if err != nil {
		panic(fmt.Sprintf("dispatch: derive the %q key from the signing key: %v", info, err))
	}
	return derived
}

func (k SigningKeys) Fingerprints() []string {
	fingerprints := make([]string, 0, len(k.keys))
	for _, key := range k.keys {
		fingerprints = append(fingerprints, hex.EncodeToString(mac(fingerprintLabel, key)[:16]))
	}
	return fingerprints
}

func LoadOrCreateSigningKey(path string) (SigningKeys, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return SingleSigningKey(string(data)), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return SigningKeys{}, err
	}
	key := NewSigningKey()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return SigningKeys{}, fmt.Errorf("create signing key dir: %w", err)
	}
	if err := os.WriteFile(path, []byte(key), 0o600); err != nil {
		return SigningKeys{}, fmt.Errorf("write signing key: %w", err)
	}
	return SingleSigningKey(key), nil
}

func NewSigningKey() string {
	return RandomToken("", 32)
}

func mac(payload, key string) []byte {
	hash := hmac.New(sha256.New, []byte(key))
	hash.Write([]byte(payload))
	return hash.Sum(nil)
}

func (k SigningKeys) SignFor(purpose, payload string) string {
	return hex.EncodeToString(purposeMAC(purpose, payload, k.keys[0]))
}

func (k SigningKeys) VerifyFor(purpose, payload, signature string) bool {
	return k.anyKeySigned(signature, func(key string) []byte { return purposeMAC(purpose, payload, key) })
}

func (k SigningKeys) anyKeySigned(signature string, macOf func(key string) []byte) bool {
	if strings.ContainsFunc(signature, isNotLowercaseHex) {
		return false
	}
	sigBytes, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	matched := false
	for _, key := range k.keys {
		matched = hmac.Equal(sigBytes, macOf(key)) || matched
	}
	return matched
}

func isNotLowercaseHex(r rune) bool {
	return (r < '0' || r > '9') && (r < 'a' || r > 'f')
}

func purposeMAC(purpose, payload, key string) []byte {
	hash := hmac.New(sha256.New, deriveKey(key, purpose))
	hash.Write([]byte(payload))
	return hash.Sum(nil)
}

func IssueSessionCookie(email string, generation int64, keys SigningKeys, secure bool) string {
	return sessionCookieHeader(sessionCookieValue(email, generation, keys), secure)
}

func sessionCookieValue(email string, generation int64, keys SigningKeys) string {
	expiry := time.Now().Add(time.Duration(SessionMaxAgeSeconds) * time.Second).UnixMilli()
	payload := sessionPayload(base64.RawURLEncoding.EncodeToString([]byte(email)), strconv.FormatInt(generation, 10), strconv.FormatInt(expiry, 10))
	return fmt.Sprintf("%s.%s", payload, hex.EncodeToString(mac(payload, keys.keys[0])))
}

func sessionCookieHeader(value string, secure bool) string {
	return cookieHeader(sessionCookieName, value, SessionMaxAgeSeconds, secure)
}

func sessionPayload(encodedEmail, generation, expiry string) string {
	return strings.Join([]string{sessionFormat, encodedEmail, generation, expiry}, ".")
}

func ClearSessionCookie(secure bool) string {
	return cookieHeader(sessionCookieName, "", 0, secure)
}

type Session struct {
	Login      string
	Generation int64
	Expires    time.Time
}

func VerifySession(value string, keys SigningKeys) (Session, bool) {
	parts := strings.Split(value, ".")
	if len(parts) != 5 || parts[0] != sessionFormat {
		return Session{}, false
	}
	encodedEmail, generationText, expiryStr, signature := parts[1], parts[2], parts[3], parts[4]
	generation, err := strconv.ParseInt(generationText, 10, 64)
	if err != nil || generation < 0 {
		return Session{}, false
	}
	expiry, err := strconv.ParseInt(expiryStr, 10, 64)
	if err != nil || expiry <= time.Now().UnixMilli() {
		return Session{}, false
	}
	payload := sessionPayload(encodedEmail, generationText, expiryStr)
	if !keys.anyKeySigned(signature, func(key string) []byte { return mac(payload, key) }) {
		return Session{}, false
	}
	email, err := base64.RawURLEncoding.DecodeString(encodedEmail)
	if err != nil || len(email) == 0 {
		return Session{}, false
	}
	return Session{Login: string(email), Generation: generation, Expires: time.UnixMilli(expiry)}, true
}

func SessionFromRequest(r *http.Request, keys SigningKeys) (Session, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return Session{}, false
	}
	return VerifySession(cookie.Value, keys)
}

type SessionStore interface {
	EnsureSession(ctx context.Context, login string) (int64, error)
	CurrentSessionGeneration(ctx context.Context, login string) (generation int64, found bool, err error)
	RevokeSessions(ctx context.Context, login string) error
}

func HasSessionCookie(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookieName)
	return err == nil && cookie.Value != ""
}
