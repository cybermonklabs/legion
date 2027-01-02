package routes

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const passkeyLimitOrigin = "http://dispatch.test"

// TestPasskeyBeginsAndFinishesHaveSeparatePerAddressBounds checks both sets of routes.
// The clock advances only where the test releases one request's worth of capacity.
func TestPasskeyBeginsAndFinishesHaveSeparatePerAddressBounds(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	passkeys, err := identity.NewPasskeys([]string{passkeyLimitOrigin}, database.Pool, nil, nil)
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
	forwarded := ""
	send := func(path, address string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
		body := "{}"
		if path == "/auth/passkey/register/begin" {
			body = `{"token":"` + strings.Repeat("A", 43) + `"}`
		}
		request := httptest.NewRequest(http.MethodPost, passkeyLimitOrigin+path, strings.NewReader(body))
		request.RemoteAddr = address
		request.Header.Set("Origin", passkeyLimitOrigin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
		if forwarded != "" {
			request.Header.Set("X-Forwarded-For", forwarded)
		}
		for _, cookie := range cookies {
			request.AddCookie(cookie)
		}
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
		if response.Code != http.StatusTooManyRequests || errorCodeOf(t, response) != "PASSKEY_RATE_LIMITED" || err != nil || retry < 1 ||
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

	t.Run("a_direct_peer_moves_no_bound_with_X-Forwarded-For", func(t *testing.T) {
		const address = "198.51.100.20:40001"
		defer func() { forwarded = "" }()
		for n := range 10 {
			forwarded = "203.0.113." + strconv.Itoa(n+1)
			within(t, "begin "+strconv.Itoa(n+1)+" from one peer naming "+forwarded, send(loginBegin, address))
		}
		forwarded = "203.0.113.99"
		past(t, "an eleventh begin from one peer naming a new X-Forwarded-For address", send(loginBegin, address))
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

	chooseCookie := func(t *testing.T, address string) *http.Cookie {
		t.Helper()
		answer := send(loginBegin, address)
		if answer.Code != http.StatusOK {
			t.Fatalf("begin before the finish: HTTP %d, want 200", answer.Code)
		}
		for _, cookie := range answer.Result().Cookies() {
			if cookie.Name == passkeyCeremonyCookieName(false) {
				return cookie
			}
		}
		t.Fatal("begin did not issue a ceremony cookie")
		return nil
	}
	t.Run("finishes_have_a_separate_bound_before_the_challenge_write", func(t *testing.T) {
		const address = "198.51.100.10:40001"
		const loginFinish = "/auth/passkey/login/finish"
		cookie := chooseCookie(t, address)
		for range 9 {
			within(t, "begin before the finish", send(loginBegin, address))
		}
		past(t, "the eleventh begin", send(loginBegin, address))
		for range 10 {
			within(t, "finish within its own bound", send(loginFinish, address, cookie))
		}
		var before, after int
		count := `select count(*) from passkey_ceremonies`
		if err := database.Pool.QueryRow(t.Context(), count).Scan(&before); err != nil || before != 1 {
			t.Fatalf("the repeated finish left %d used challenges (error %v), want one", before, err)
		}
		fresh := chooseCookie(t, "198.51.100.11:40001")
		past(t, "the eleventh finish", send(loginFinish, address, fresh))
		if err := database.Pool.QueryRow(t.Context(), count).Scan(&after); err != nil || after != before {
			t.Fatalf("the refused finish left %d used challenges (error %v), want %d", after, err, before)
		}
	})
	t.Run("register_finish_shares_the_finish_bound", func(t *testing.T) {
		const address = "198.51.100.12:40001"
		const registerFinish = "/auth/passkey/register/finish"
		for range 10 {
			within(t, "register finish within its bound", send(registerFinish, address))
		}
		past(t, "the eleventh register finish", send(registerFinish, address))
		past(t, "login finish from the same address", send("/auth/passkey/login/finish", address))
	})
	t.Run("a_full_address_table_never_bypasses_the_finish_limit", func(t *testing.T) {
		r := newRouter(ctx)
		for n := range passkeyAddresses {
			if !r.passkeyFinishes.allow("192.0."+strconv.Itoa(n/256)+"."+strconv.Itoa(n%256), held) {
				t.Fatalf("refused address %d before the table filled", n)
			}
		}
		const address = "198.51.100.13:40001"
		cookie := chooseCookie(t, address)
		finish := r.limitPasskeyRequests(r.passkeyFinishes, r.passkeyLoginFinish)
		request := func() *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodPost, passkeyLimitOrigin+"/auth/passkey/login/finish", strings.NewReader("{}"))
			req.RemoteAddr = address
			req.AddCookie(cookie)
			answer := httptest.NewRecorder()
			finish(answer, req)
			return answer
		}
		count := func() int {
			t.Helper()
			var n int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from passkey_ceremonies`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
		before := count()
		for range 11 {
			past(t, "an untracked address at capacity", request())
		}
		if count() != before {
			t.Fatal("a refused finish consumed its challenge")
		}
		held = held.Add(passkeyAddressIdle)
		within(t, "a finish after idle addresses expire", request())
		if count() != before+1 {
			t.Fatal("the admitted finish did not consume the same challenge")
		}
	})
}

// TestPasskeyBoundsCountTheClientATrustedProxyAppends checks that, behind a trusted proxy, each
// client the proxy appends to X-Forwarded-For has its own bound, and the proxy's peer address none.
func TestPasskeyBoundsCountTheClientATrustedProxyAppends(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	passkeys, err := identity.NewPasskeys([]string{passkeyLimitOrigin}, database.Pool, nil, nil)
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
		options.TrustedProxyRanges = []netip.Prefix{netip.MustParsePrefix("10.129.0.0/23")}
	})
	held := time.Now()
	ctx.now = func() time.Time { return held }
	begin := func(client string) int {
		request := httptest.NewRequest(http.MethodPost, passkeyLimitOrigin+"/auth/passkey/login/begin", strings.NewReader("{}"))
		request.RemoteAddr = "10.129.0.5:40001"
		request.Header.Set("X-Forwarded-For", client+", 10.129.1.1")
		request.Header.Set("Origin", passkeyLimitOrigin)
		request.Header.Set("Sec-Fetch-Site", "same-origin")
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response.Code
	}
	for n := range 10 {
		if code := begin("203.0.113.1"); code == http.StatusTooManyRequests {
			t.Fatalf("begin %d of one client behind the proxy answered 429, want it within the bound", n+1)
		}
	}
	if code := begin("203.0.113.1"); code != http.StatusTooManyRequests {
		t.Fatalf("the eleventh begin of one client behind the proxy answered %d, want 429", code)
	}
	if code := begin("203.0.113.2"); code == http.StatusTooManyRequests {
		t.Fatal("another client behind the same proxy answered 429, want its own bound")
	}
}
