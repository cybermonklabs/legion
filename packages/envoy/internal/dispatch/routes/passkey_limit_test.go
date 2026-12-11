package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// passkeyLimitOrigin is the canonical origin of the router the begin bound's rows send to.
const passkeyLimitOrigin = "http://dispatch.test"

// TestPasskeyBeginsAnswer429PastTheirBound: each passkey ceremony's begin is bounded per caller
// address in one process: ten begins from one address at once, then one a second, and a begin past
// the bound is 429 PASSKEY_RATE_LIMITED with a Retry-After and no cookie. Another address keeps a
// bound of its own, the addresses of one IPv6 /64 share one, both begins are bound, and the
// finishes are not. The router's clock is held, so no room comes back between two requests but in
// the step that moves the clock a second.
func TestPasskeyBeginsAnswer429PastTheirBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	passkeys, err := identity.NewPasskeys([]string{passkeyLimitOrigin}, store.NewPgPasskeys(database.Pool), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	sessions := &memorySessionStore{generations: map[string]int64{}}
	handler, ctx := newTestRouterWith(t, func(options *AppContextOptions) {
		options.Sessions = sessions
		options.Passkeys = passkeys
		options.Identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
		options.ServerURL = passkeyLimitOrigin
		options.InsecureCookie = true
	})
	held := time.Now()
	ctx.now = func() time.Time { return held }
	// send posts to path from address as a page of the canonical origin does. A register begin
	// carries a token of 32 bytes that names no link: the bound answers before any link is read.
	send := func(path, address string) *httptest.ResponseRecorder {
		body := "{}"
		if path == "/auth/passkey/register/begin" {
			body = `{"token":"` + strings.Repeat("A", 43) + `"}`
		}
		request := httptest.NewRequest(http.MethodPost, passkeyLimitOrigin+path, strings.NewReader(body))
		request.RemoteAddr = address
		request.Header.Set("Origin", passkeyLimitOrigin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	within := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code == http.StatusTooManyRequests {
			t.Fatalf("%s answered 429 %s, want it within the bound", what, response.Body.String())
		}
	}
	past := func(t *testing.T, what string, response *httptest.ResponseRecorder) {
		t.Helper()
		retry, err := strconv.Atoi(response.Header().Get("Retry-After"))
		if response.Code != http.StatusTooManyRequests || passkeyLimitCode(response) != "PASSKEY_RATE_LIMITED" || err != nil || retry < 1 ||
			len(response.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("%s answered %d %s with Retry-After %q and cookies %v, want 429 PASSKEY_RATE_LIMITED with a Retry-After and no cookie",
				what, response.Code, response.Body.String(), response.Header().Get("Retry-After"), response.Header().Values("Set-Cookie"))
		}
	}
	const loginBegin, registerBegin = "/auth/passkey/login/begin", "/auth/passkey/register/begin"

	t.Run("ten_begins_then_429_with_Retry-After", func(t *testing.T) {
		const address = "198.51.100.7:40001"
		for n := range 10 {
			within(t, "begin "+strconv.Itoa(n+1)+" from one address at once", send(loginBegin, address))
		}
		past(t, "the eleventh begin from one address at once", send(loginBegin, address))
		held = held.Add(time.Second)
		within(t, "a begin from the address a second later", send(loginBegin, address))
		past(t, "a second begin in that second", send(loginBegin, address))
	})

	t.Run("another_address_is_served", func(t *testing.T) {
		response := send(loginBegin, "198.51.100.8:40001")
		if response.Code != http.StatusOK {
			t.Fatalf("a begin from another address answered %d %s, want 200", response.Code, response.Body.String())
		}
	})

	t.Run("one_IPv6_slash64_shares_a_bound", func(t *testing.T) {
		for n := range 10 {
			within(t, "begin "+strconv.Itoa(n+1)+" from 2001:db8:7:1::/64", send(loginBegin, "[2001:db8:7:1::"+strconv.Itoa(n+1)+"]:40001"))
		}
		past(t, "an eleventh begin from another address of the /64", send(loginBegin, "[2001:db8:7:1:ffff:ffff:ffff:ffff]:40001"))
		within(t, "a begin from the next /64", send(loginBegin, "[2001:db8:7:2::1]:40001"))
	})

	t.Run("both_begins_are_bound", func(t *testing.T) {
		const address = "198.51.100.9:40001"
		for n := range 10 {
			within(t, "register begin "+strconv.Itoa(n+1)+" from one address at once", send(registerBegin, address))
		}
		past(t, "the eleventh register begin from one address at once", send(registerBegin, address))
	})

	// From the address the first row ran past its bound, every finish is still answered: with no
	// ceremony cookie, as the ceremony that has none.
	t.Run("the_finishes_are_not_bound", func(t *testing.T) {
		for _, path := range []string{"/auth/passkey/login/finish", "/auth/passkey/register/finish"} {
			for n := range 20 {
				response := send(path, "198.51.100.7:40001")
				if response.Code != http.StatusBadRequest || passkeyLimitCode(response) != "CEREMONY_EXPIRED" {
					t.Fatalf("%s %d from an address past its begins' bound answered %d %s, want 400 CEREMONY_EXPIRED",
						path, n+1, response.Code, response.Body.String())
				}
			}
		}
	})
}

// passkeyLimitCode is the code of response's JSON refusal, "" where it carries none.
func passkeyLimitCode(response *httptest.ResponseRecorder) string {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	return body.Code
}
