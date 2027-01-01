package routes

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
)

func signedInCookie(t *testing.T, login string, generation int64, keys auth.SigningKeys) *http.Cookie {
	t.Helper()
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, keys, false))
	if err != nil {
		t.Fatalf("read the session cookie issued %s: %v", login, err)
	}
	return cookie
}
