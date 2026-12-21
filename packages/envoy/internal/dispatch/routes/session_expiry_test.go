package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"
)

func TestASessionDoesNotRenewOnUse(t *testing.T) {
	t.Parallel()
	// Keep the router's background work and its cleanup on real time.
	handler := newDevSignInRouter(t, devSignInOrigin, &memorySessionStore{generations: map[string]int64{}})
	synctest.Test(t, func(t *testing.T) {
		signIn := httptest.NewRecorder()
		handler.ServeHTTP(signIn, devSignInRequest(t, devSignInOrigin+"/auth/_dev/signin?login=alice"))
		cookie := sessionCookieOf(signIn)
		if signIn.Code != http.StatusFound || cookie == nil {
			t.Fatalf("sign-in: status %d, session cookie present: %t; body: %s", signIn.Code, cookie != nil, signIn.Body.String())
		}
		const day = 24 * time.Hour
		if cookie.MaxAge != int(30*day/time.Second) {
			t.Errorf("cookie lifetime = %d seconds, want 30 days", cookie.MaxAge)
		}

		synctest.Sleep(29 * day)
		day29 := whoamiAs(t, handler, cookie)
		if day29.Code != http.StatusOK {
			t.Fatalf("day 29: whoami = %d, want 200; body: %s", day29.Code, day29.Body.String())
		}
		if renewed := sessionCookieOf(day29); renewed != nil {
			t.Error("day 29: using the session set a new session cookie")
			cookie = renewed
		}

		synctest.Sleep(2 * day)
		if day31 := whoamiAs(t, handler, cookie); day31.Code != http.StatusUnauthorized {
			t.Errorf("day 31: whoami = %d, want 401; body: %s", day31.Code, day31.Body.String())
		}
	})
}
