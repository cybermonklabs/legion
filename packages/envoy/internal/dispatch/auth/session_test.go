package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func sessionCookie(t *testing.T, setCookie string) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(setCookie)
	if err != nil || cookie.Name != "dsession" {
		t.Fatalf("Set-Cookie = %q, %v; want dsession", setCookie, err)
	}
	return cookie
}

func cookieValue(t *testing.T, setCookie string) string {
	t.Helper()
	return sessionCookie(t, setCookie).Value
}

func sign256(payload, key string) string {
	mac := hmac.New(sha256.New, []byte(key))
	mac.Write([]byte(payload))
	return hex.EncodeToString(mac.Sum(nil))
}

func signedCookie(email string, generation, expiry int64, key string) string {
	payload := fmt.Sprintf("2.%s.%d.%d", base64.RawURLEncoding.EncodeToString([]byte(email)), generation, expiry)
	return payload + "." + sign256(payload, key)
}

// testKeys is the one-key set most tests sign and verify with.
var testKeys = SingleSigningKey("signing-key")

func TestIssueAndVerifySessionCookie(t *testing.T) {
	t.Parallel()
	checkSessionCookie(t, 7, true)
}

func TestAPasskeySessionCannotBecomeACachedSession(t *testing.T) {
	t.Parallel()
	const email = "invited@example.test"
	ordinary := cookieValue(t, IssueSessionCookie(email, 7, testKeys, true))
	passkey := cookieValue(t, IssuePasskeySessionCookie(email, 7, testKeys, true))
	if session, ok := VerifySession(passkey, testKeys); !ok || !session.Passkey || session.Login != email || session.Generation != 7 {
		t.Fatalf("passkey session = %+v, verified = %t", session, ok)
	}
	prefix, _, _ := strings.Cut(ordinary, ".")
	_, rest, _ := strings.Cut(passkey, ".")
	if _, ok := VerifySession(prefix+"."+rest, testKeys); ok {
		t.Fatal("the cookie still verified after replacing its sign-in method")
	}
}

func TestIssueSessionCookieInsecureFlag(t *testing.T) {
	t.Parallel()
	checkSessionCookie(t, 0, false)
}

func checkSessionCookie(t *testing.T, generation int64, secure bool) {
	t.Helper()
	cookie := sessionCookie(t, IssueSessionCookie("sami@example.com", generation, testKeys, secure))
	if !cookie.HttpOnly || cookie.Path != "/" || cookie.SameSite != http.SameSiteStrictMode ||
		cookie.MaxAge != 2_592_000 || cookie.Secure != secure {
		t.Errorf("Set-Cookie = %#v; want HttpOnly, Path=/, SameSite=Strict, Max-Age=2592000, Secure=%t", cookie, secure)
	}
	session, ok := VerifySession(cookie.Value, testKeys)
	if !ok || session.Login != "sami@example.com" || session.Generation != generation {
		t.Errorf("verify: got %#v valid=%t, want sami@example.com generation %d", session, ok, generation)
	}
}

func TestVerifySessionReturnsTheSignedExpiry(t *testing.T) {
	t.Parallel()
	expiry := time.Now().Add(time.Hour).Truncate(time.Millisecond)
	value := signedCookie("sami@example.com", 7, expiry.UnixMilli(), "signing-key")
	session, ok := VerifySession(value, testKeys)
	if !ok || !session.Expires.Equal(expiry) {
		t.Fatalf("verify returned expiry %v, valid %t; want %v", session.Expires, ok, expiry)
	}
}

// An email holds the characters the payload's separators and a cookie value cannot: dots, a plus,
// an at sign. The cookie carries any of them back unchanged.
func TestSessionCookieRoundTripsAnyEmail(t *testing.T) {
	for _, email := range []string{"a.b+c@d.example", "first.last@sub.d.example", "o'neil=x;y@d.example"} {
		session, ok := VerifySession(cookieValue(t, IssueSessionCookie(email, 3, testKeys, false)), testKeys)
		if !ok || session.Login != email || session.Generation != 3 {
			t.Errorf("round trip of %q: got %#v valid=%t", email, session, ok)
		}
	}
}

// A cookie Dispatch issued before people were named by email (`<login>.<generation>.<expiry>.<sig>`)
// is signed with the same key, and still does not verify: no GitHub login comes back as a person.
func TestVerifySessionRefusesTheLoginCookieShape(t *testing.T) {
	payload := fmt.Sprintf("%s.%d.%d", "sjawhar", 0, time.Now().Add(time.Hour).UnixMilli())
	if session, ok := VerifySession(payload+"."+sign256(payload, "signing-key"), testKeys); ok {
		t.Errorf("login-shaped cookie verified as %#v", session)
	}
}

// A cookie verifies only as issued: one hex digit of its MAC changed, its MAC spelled in
// uppercase (the same bytes, in a spelling no signer writes) and a MAC under another key are
// refused.
func TestVerifySessionRejectsTamperedCookie(t *testing.T) {
	value := cookieValue(t, IssueSessionCookie("sami@example.com", 0, testKeys, false))
	if _, ok := VerifySession(value, testKeys); !ok {
		t.Fatalf("the issued cookie does not verify: %q", value)
	}
	tampered := value[:len(value)-1] + "a"
	if value[len(value)-1] == 'a' {
		tampered = value[:len(value)-1] + "b"
	}
	if _, ok := VerifySession(tampered, testKeys); ok {
		t.Errorf("tampered cookie should not verify")
	}
	at := strings.LastIndexByte(value, '.') + 1
	if _, ok := VerifySession(value[:at]+strings.ToUpper(value[at:]), testKeys); ok {
		t.Errorf("the cookie with its MAC in uppercase verifies")
	}
	other := signedCookie("mallory@example.com", 0, time.Now().Add(time.Hour).UnixMilli(), "another-key")
	if _, ok := VerifySession(other, testKeys); ok {
		t.Errorf("cookie signed with another key should not verify")
	}
}

func TestVerifySessionRejectsExpiredCookie(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		expiry := time.Now().Add(time.Millisecond)
		value := signedCookie("sami@example.com", 0, expiry.UnixMilli(), "signing-key")
		check := func(valid bool) {
			t.Helper()
			if _, ok := VerifySession(value, testKeys); ok != valid {
				t.Errorf("VerifySession at offset %v from expiry: valid=%t, want %t", time.Since(expiry), ok, valid)
			}
		}
		check(true)
		synctest.Sleep(time.Millisecond)
		check(false)
		synctest.Sleep(time.Millisecond)
		check(false)
	})
}

// parseKeys is ParseSigningKeys for a setting the test knows is valid.
func parseKeys(t *testing.T, setting string) SigningKeys {
	t.Helper()
	keys, err := ParseSigningKeys(setting)
	if err != nil {
		t.Fatalf("ParseSigningKeys(%q): %v", setting, err)
	}
	return keys
}

// DISPATCH_SIGNING_KEY is refused at boot for an empty entry or a repeated one, naming the entry
// by its position and never by its value, since the refusal reaches the boot log.
func TestParseSigningKeysRefusesAnEmptyOrRepeatedEntry(t *testing.T) {
	for _, test := range []struct {
		setting string
		want    string
	}{
		{setting: "", want: "entry 1 of 1 is empty"},
		{setting: "new-key  old-key", want: "entry 2 of 3 is empty"},
		{setting: "new-key\r\nold-key", want: "entry 2 of 3 is empty"},
		{setting: "new-key old-key new-key", want: "entry 3 of 3 repeats entry 1"},
		{setting: "new-key old-key old-key", want: "entry 3 of 3 repeats entry 2"},
	} {
		keys, err := ParseSigningKeys(test.setting)
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("ParseSigningKeys(%q) = %v, %v; want a refusal naming %q", test.setting, keys.Fingerprints(), err, test.want)
			continue
		}
		for _, value := range []string{"new-key", "old-key"} {
			if strings.Contains(err.Error(), value) {
				t.Errorf("ParseSigningKeys(%q) refusal %q names the value %q", test.setting, err, value)
			}
		}
	}
}

// During a rotation one process holds "K1 K0" and another "K0 K1": a cookie signed with either key
// verifies under both, whichever key is current.
func TestACookieSignedWithEitherKeyVerifiesUnderBothOrders(t *testing.T) {
	expiry := time.Now().Add(time.Hour).UnixMilli()
	for _, setting := range []string{"K1 K0", "K0 K1"} {
		keys := parseKeys(t, setting)
		for _, key := range []string{"K0", "K1"} {
			session, ok := VerifySession(signedCookie("sami@example.com", 4, expiry, key), keys)
			if !ok || session.Login != "sami@example.com" || session.Generation != 4 {
				t.Errorf("a cookie signed with %s under %q: got %#v valid=%t, want sami@example.com generation 4", key, setting, session, ok)
			}
		}
	}
}

// A new cookie is signed with the first key only, so a process holding just that key verifies it
// and one holding just the second does not.
func TestANewCookieIsSignedWithTheFirstKey(t *testing.T) {
	value := cookieValue(t, IssueSessionCookie("sami@example.com", 0, parseKeys(t, "K1 K0"), false))
	if _, ok := VerifySession(value, SingleSigningKey("K1")); !ok {
		t.Errorf("a cookie issued under \"K1 K0\" does not verify under K1 alone")
	}
	if _, ok := VerifySession(value, SingleSigningKey("K0")); ok {
		t.Errorf("a cookie issued under \"K1 K0\" verifies under K0 alone, want it signed with K1")
	}
}

func TestACookieSignedWithAKeyOutsideTheSetIsRefused(t *testing.T) {
	cookie := signedCookie("mallory@example.com", 0, time.Now().Add(time.Hour).UnixMilli(), "K2")
	for _, setting := range []string{"K1 K0", "K0 K1", "K1"} {
		if session, ok := VerifySession(cookie, parseKeys(t, setting)); ok {
			t.Errorf("a cookie signed with K2 verified under %q as %#v", setting, session)
		}
	}
}

// A fingerprint is the first 16 bytes of the key's HMAC-SHA256 of the fixed label, in lowercase
// hex, one per key in the set's order, so processes holding the same keys in any order can tell.
func TestFingerprintsNameEachKeyCurrentFirst(t *testing.T) {
	t.Parallel()
	const first = "b06efe65282223b6807818e6fc5ecb57"
	const second = "bd835cc9563c4d6c9d29d628b96d72a7"
	for _, tc := range []struct {
		keys string
		want []string
	}{
		{"K1 K0", []string{first, second}},
		{"K0 K1", []string{second, first}},
	} {
		if got := parseKeys(t, tc.keys).Fingerprints(); !slices.Equal(got, tc.want) {
			t.Errorf("fingerprints of %q = %q; want %q", tc.keys, got, tc.want)
		}
	}
}

// A value signed for a purpose verifies under every set holding the key it was signed with, for
// that purpose alone: not for another purpose, not under a set without the key, not spelled in
// uppercase, and a session cookie's signature (the signing key's own MAC) never verifies for a
// purpose.
func TestSignForVerifiesForItsPurposeUnderAnyKeyOfTheSet(t *testing.T) {
	const purpose, payload = "dispatch test purpose v1", "s1.payload"
	signature := parseKeys(t, "K0 K1").SignFor(purpose, payload)
	for _, setting := range []string{"K0", "K1 K0", "K0 K1"} {
		if !parseKeys(t, setting).VerifyFor(purpose, payload, signature) {
			t.Errorf("a value signed under \"K0 K1\" does not verify under %q", setting)
		}
	}
	keys := parseKeys(t, "K1 K0")
	if keys.VerifyFor(purpose, payload+"x", signature) {
		t.Error("the signature verifies another payload")
	}
	if keys.VerifyFor("dispatch other purpose v1", payload, signature) {
		t.Error("a value signed for one purpose verifies for another")
	}
	if parseKeys(t, "K1 K2").VerifyFor(purpose, payload, signature) {
		t.Error("a value signed with K0 verifies under a set without K0")
	}
	if keys.VerifyFor(purpose, payload, sign256(payload, "K0")) {
		t.Error("the signing key's own MAC, a session cookie's signature, verifies for a purpose")
	}
	if keys.VerifyFor(purpose, payload, strings.ToUpper(signature)) {
		t.Error("the signature in uppercase verifies")
	}
	if keys.VerifyFor(purpose, payload, "not hex") {
		t.Error("a signature that is not hex verifies")
	}
}

// A server with no DISPATCH_SIGNING_KEY keeps one key in its data dir: the first start writes it,
// a later one reads the same key back, and the set it yields holds that one key.
func TestLoadOrCreateSigningKeyYieldsTheFileKeyAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dispatch", "signing-key")
	created, err := LoadOrCreateSigningKey(path)
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	stored, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the key file: %v", err)
	}
	if want := SingleSigningKey(string(stored)).Fingerprints(); !slices.Equal(created.Fingerprints(), want) {
		t.Errorf("created set %q, want the file's one key %q", created.Fingerprints(), want)
	}
	loaded, err := LoadOrCreateSigningKey(path)
	if err != nil || !slices.Equal(loaded.Fingerprints(), created.Fingerprints()) {
		t.Errorf("load again: %q, %v; want %q", loaded.Fingerprints(), err, created.Fingerprints())
	}
}

func TestNewSigningKeyIsFreshEachCall(t *testing.T) {
	first := NewSigningKey()
	second := NewSigningKey()
	if first == second {
		t.Fatalf("two calls returned the same key %q", first)
	}
	for _, key := range []string{first, second} {
		decoded, err := base64.RawURLEncoding.DecodeString(key)
		if err != nil || len(decoded) != 32 {
			t.Errorf("key %q decodes to %d bytes (err %v), want 32 bytes of base64url", key, len(decoded), err)
		}
	}
}
