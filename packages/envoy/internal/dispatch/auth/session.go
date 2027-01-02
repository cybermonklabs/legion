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

// SessionMaxAgeSeconds is the lifetime in seconds of a newly issued session cookie.
const SessionMaxAgeSeconds = 30 * 24 * 60 * 60

const (
	sessionCookieName = "dsession"
	// sessionFormat leads every unbound signed payload. The person's email is base64url-encoded so its
	// dots cannot be read as the payload's separators; a cookie of the earlier shape, a bare
	// GitHub login with three fields after it, has a part count of its own and never verifies.
	sessionFormat = "2"
	// boundSessionFormat leads the payload of a secondary frontend's cookie (SignInFrontend), which
	// signs the base64url-encoded issuer it is bound to after the expiry. Every earlier build reads
	// only format 2, so it refuses such a cookie.
	boundSessionFormat = "3"
)

// fingerprintLabel is the message a key's fingerprint is the HMAC of (SigningKeys.Fingerprints):
// its one purpose, so a fingerprint equals no MAC the key makes for anything else.
const fingerprintLabel = "dispatch signing key fingerprint v1"

// SigningKeys is the set of keys session cookies are signed with and the refresh tokens Dispatch
// stores are sealed under (DISPATCH_SIGNING_KEY): the current key first, which signs every new
// cookie and seals every new refresh token, then the keys still accepted, each of which verifies a
// cookie and opens a seal. A rotation adds the new key second, moves it first, and later drops the
// old one, so a cookie or a seal made under either key stays good while every process moves. The
// zero value is the empty set, which BuildAppContext refuses.
type SigningKeys struct {
	keys []string
}

// ParseSigningKeys parses DISPATCH_SIGNING_KEY: one key, or several separated by whitespace, the
// first the current key, refused as the shared agent token setting is refused (an empty or
// repeated entry, named by its position and never its value).
func ParseSigningKeys(setting string) (SigningKeys, error) {
	entries, err := parseSettingEntries(setting)
	if err != nil {
		return SigningKeys{}, err
	}
	return SigningKeys{keys: entries}, nil
}

// SingleSigningKey is the set of the one key key, read whole (a key kept in a file, or one
// generated for this process), or the empty set when key is empty.
func SingleSigningKey(key string) SigningKeys {
	if key == "" {
		return SigningKeys{}
	}
	return SigningKeys{keys: []string{key}}
}

// Empty reports whether the set holds no key.
func (k SigningKeys) Empty() bool {
	return len(k.keys) == 0
}

// Derive returns, for each key of the set, the current one first, the 32-byte key HKDF-SHA256
// derives from it with info and no salt: a key for info's one purpose that reveals no signing key.
// The refresh-token seal derives its keys here, as SignFor derives its own.
func (k SigningKeys) Derive(info string) [][]byte {
	derived := make([][]byte, 0, len(k.keys))
	for _, key := range k.keys {
		derived = append(derived, deriveKey(key, info))
	}
	return derived
}

// deriveKey is the 32-byte key HKDF-SHA256 derives from the signing key key with info and no salt.
func deriveKey(key, info string) []byte {
	derived, err := hkdf.Key(sha256.New, []byte(key), nil, info, sha256.Size)
	if err != nil {
		// HKDF-SHA256 refuses only a length beyond 255 hashes; sha256.Size never is.
		panic(fmt.Sprintf("dispatch: derive the %q key from the signing key: %v", info, err))
	}
	return derived
}

// Fingerprints names each key of the set, the current one first, without revealing it: the
// lowercase hex of the first 16 bytes of HMAC-SHA256 under the key of fingerprintLabel. Two
// processes compare them to tell whether they hold the same keys.
func (k SigningKeys) Fingerprints() []string {
	fingerprints := make([]string, 0, len(k.keys))
	for _, key := range k.keys {
		fingerprints = append(fingerprints, hex.EncodeToString(mac(fingerprintLabel, key)[:16]))
	}
	return fingerprints
}

// LoadOrCreateSigningKey reads the per-server HMAC key, a set of the one key the file holds. If
// missing, a fresh 32-byte base64url key is generated and written with mode 0600.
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

// NewSigningKey returns a fresh 32-byte key as base64url text. LoadOrCreateSigningKey calls it to
// make the key it keeps in the data directory, and cmd/dispatch's dev sign-in calls it for a key
// of its own process.
func NewSigningKey() string {
	// Draw 256 bits for HMAC-SHA256, which uses the base64url text as the key.
	return RandomToken("", 32)
}

func mac(payload, key string) []byte {
	hash := hmac.New(sha256.New, []byte(key))
	hash.Write([]byte(payload))
	return hash.Sum(nil)
}

// SignFor returns the lowercase hex HMAC-SHA256 of payload under a key derived from the set's
// current key for purpose alone (purposeMAC). A value signed for one purpose therefore verifies
// neither for another purpose nor as a session cookie, whose MAC is made under the signing key
// itself, and a session cookie verifies for no purpose. Each caller names its own purpose, a
// label no other use of the signing key shares. keys must not be empty.
func (k SigningKeys) SignFor(purpose, payload string) string {
	return hex.EncodeToString(purposeMAC(purpose, payload, k.keys[0]))
}

// VerifyFor reports whether signature is SignFor(purpose, payload) under any key of the set, so a
// value signed before a rotation stays good while its own lifetime lasts.
func (k SigningKeys) VerifyFor(purpose, payload, signature string) bool {
	return k.anyKeySigned(signature, func(key string) []byte { return purposeMAC(purpose, payload, key) })
}

// anyKeySigned reports whether signature is the lowercase hex of macOf(key) for any key of the
// set. Any other spelling is no key's: a signature that is not hex, and one in uppercase or mixed
// case although it decodes to a key's MAC (hex.DecodeString reads either case). One signed value
// thus has one accepted spelling, the lowercase every signer writes (hex.EncodeToString).
func (k SigningKeys) anyKeySigned(signature string, macOf func(key string) []byte) bool {
	if strings.ContainsFunc(signature, isNotLowercaseHex) {
		return false
	}
	sigBytes, err := hex.DecodeString(signature)
	if err != nil {
		return false
	}
	// Each key's MAC is compared in constant time, and every key is tried whichever matches, so
	// the timing gives away no byte of any MAC.
	matched := false
	for _, key := range k.keys {
		matched = hmac.Equal(sigBytes, macOf(key)) || matched
	}
	return matched
}

// isNotLowercaseHex reports whether r is outside the digits hex.EncodeToString writes: 0-9 and a-f.
func isNotLowercaseHex(r rune) bool {
	return (r < '0' || r > '9') && (r < 'a' || r > 'f')
}

// purposeMAC is payload's HMAC-SHA256 under the key deriveKey derives from the signing key key
// with purpose as its info.
func purposeMAC(purpose, payload, key string) []byte {
	hash := hmac.New(sha256.New, deriveKey(key, purpose))
	hash.Write([]byte(payload))
	return hash.Sum(nil)
}

// IssueSessionCookie returns a Set-Cookie header value for a 30-day session of the person named
// by email, signed with keys' current key, Secure when secure is true (cmd/dispatch:
// DISPATCH_INSECURE_COOKIE unset). keys must not be empty.
func IssueSessionCookie(email string, generation int64, keys SigningKeys, secure bool) string {
	return sessionCookieHeader(sessionCookieValue(email, generation, keys), secure)
}

// sessionCookieValue is the value of a 30-day session cookie of email at generation, signed with
// keys' current key: the same v2 shape every build reads, which a principal cookie binds by its
// exact bytes (IssuePrincipalSession).
func sessionCookieValue(email string, generation int64, keys SigningKeys) string {
	expiry := time.Now().Add(time.Duration(SessionMaxAgeSeconds) * time.Second).UnixMilli()
	payload := sessionPayload(base64.RawURLEncoding.EncodeToString([]byte(email)), strconv.FormatInt(generation, 10), strconv.FormatInt(expiry, 10))
	return fmt.Sprintf("%s.%s", payload, hex.EncodeToString(mac(payload, keys.keys[0])))
}

// boundSessionCookieValue is the value of a 30-day session cookie of email at generation bound to
// issuer, a secondary frontend's (SignInFrontend), signed with keys' current key.
func boundSessionCookieValue(email string, generation int64, issuer string, keys SigningKeys) string {
	expiry := time.Now().Add(time.Duration(SessionMaxAgeSeconds) * time.Second).UnixMilli()
	payload := strings.Join([]string{boundSessionFormat, base64.RawURLEncoding.EncodeToString([]byte(email)), strconv.FormatInt(generation, 10),
		strconv.FormatInt(expiry, 10), base64.RawURLEncoding.EncodeToString([]byte(issuer))}, ".")
	return payload + "." + hex.EncodeToString(mac(payload, keys.keys[0]))
}

// sessionCookieHeader is the Set-Cookie header value that sets the session cookie to value.
func sessionCookieHeader(value string, secure bool) string {
	return cookieHeader(sessionCookieName, value, SessionMaxAgeSeconds, secure)
}

func sessionPayload(encodedEmail, generation, expiry string) string {
	return strings.Join([]string{sessionFormat, encodedEmail, generation, expiry}, ".")
}

// ClearSessionCookie returns a Set-Cookie header value that immediately
// invalidates the dsession cookie, Secure when secure is true.
func ClearSessionCookie(secure bool) string {
	return cookieHeader(sessionCookieName, "", 0, secure)
}

// Session is the signed browser session identity, the person's email, its server-revocable
// generation, when the cookie stops verifying: the expiry it signs, 30 days after the sign-in
// that issued it, and the sign-in issuer a secondary frontend bound it to ("" for an unbound
// cookie, the primary frontend's).
type Session struct {
	Login      string
	Generation int64
	Expires    time.Time
	Issuer     string
}

// VerifySession validates the dsession cookie value and returns its signed session generation on
// success. A cookie signed with any key of keys verifies, so one signed before a rotation stays
// good until it expires. A cookie a secondary frontend bound (boundSessionFormat) names its issuer
// in the session; the caller admits it only at that frontend (SignInFrontend.Owns).
func VerifySession(value string, keys SigningKeys) (Session, bool) {
	parts := strings.Split(value, ".")
	var issuer string
	switch {
	case len(parts) == 5 && parts[0] == sessionFormat:
	case len(parts) == 6 && parts[0] == boundSessionFormat:
		decoded, err := base64.RawURLEncoding.DecodeString(parts[4])
		if err != nil || len(decoded) == 0 {
			return Session{}, false
		}
		issuer = string(decoded)
	default:
		return Session{}, false
	}
	encodedEmail, generationText, expiryStr, signature := parts[1], parts[2], parts[3], parts[len(parts)-1]
	generation, err := strconv.ParseInt(generationText, 10, 64)
	if err != nil || generation < 0 {
		return Session{}, false
	}
	expiry, err := strconv.ParseInt(expiryStr, 10, 64)
	if err != nil || expiry <= time.Now().UnixMilli() {
		return Session{}, false
	}
	payload := strings.Join(parts[:len(parts)-1], ".")
	if !keys.anyKeySigned(signature, func(key string) []byte { return mac(payload, key) }) {
		return Session{}, false
	}
	email, err := base64.RawURLEncoding.DecodeString(encodedEmail)
	if err != nil || len(email) == 0 {
		return Session{}, false
	}
	return Session{Login: string(email), Generation: generation, Expires: time.UnixMilli(expiry), Issuer: issuer}, true
}

// SessionFromRequest returns the valid signed session identity, its cookie signed with any key of
// keys. Identity implementations verify the generation against their server-side store.
func SessionFromRequest(r *http.Request, keys SigningKeys) (Session, bool) {
	cookie, err := r.Cookie(sessionCookieName)
	if err != nil || cookie.Value == "" {
		return Session{}, false
	}
	return VerifySession(cookie.Value, keys)
}

// SessionStore persists the generation that makes signed browser sessions
// revocable. Login ensures a row; authentication reads only.
type SessionStore interface {
	EnsureSession(ctx context.Context, login string) (int64, error)
	CurrentSessionGeneration(ctx context.Context, login string) (generation int64, found bool, err error)
	RevokeSessions(ctx context.Context, login string) error
}

// HasSessionCookie reports whether a request selected cookie authentication.
func HasSessionCookie(r *http.Request) bool {
	cookie, err := r.Cookie(sessionCookieName)
	return err == nil && cookie.Value != ""
}
