package githuboauth

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// The bodies of the provider fixtures under packages/dispatch/e2e/testdata/github-provider/oauth/,
// as each file holds them (its README says which are documented shapes, published examples and
// live answers to invalid input), with their replacement markers in place of token values.
const (
	oauthExpiring = `{"access_token":"replaced-access-token-not-a-secret","expires_in":28800,` +
		`"refresh_token":"replaced-refresh-token-not-a-secret","refresh_token_expires_in":15897600,"scope":"","token_type":"bearer"}`
	oauthNonExpiring  = `{"access_token":"replaced-access-token-not-a-secret","scope":"","token_type":"bearer"}`
	oauthBadCode      = `{"error":"bad_verification_code","error_description":"The code passed is incorrect or expired.","error_uri":"/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors/#bad-verification-code"}`
	refreshInvalid    = `{"error":"bad_refresh_token"}`
	tokenWrongSecret  = `{"error":"incorrect_client_credentials","error_description":"The client_id and/or client_secret passed are incorrect.","error_uri":"https://docs.github.com/apps/managing-oauth-apps/troubleshooting-oauth-app-access-token-request-errors/#incorrect-client-credentials"}`
	tokenUnknown      = `{"error":"Not Found"}`
	githubUserExample = `{"login":"octocat","id":1,"node_id":"MDQ6VXNlcjE=","type":"User","site_admin":false,"name":"monalisa octocat"}`
	userBadCreds      = `{"message":"Bad credentials","documentation_url":"https://docs.github.com/rest","status":"401"}`
)

// Each token answer a GitHub App's user flow can give reads as the pair, a refusal of the grant, a
// refusal of the client, or an answer of neither kind: oauth-expiring keeps both lifetimes,
// oauth-nonexpiring has no refresh token and no lifetime, an OAuth error refuses the grant but the
// client's credential errors (incorrect_client_credentials, and the unknown client's 404) refuse
// the client and leave the grant unspent, and a server error, a body that is no JSON and an answer
// with no access token are neither, since GitHub may have spent the grant.
func TestTokenAnswersReadAsThePairARefusalOrNeither(t *testing.T) {
	t.Parallel()
	expiring, err := parseTokens(http.StatusOK, []byte(oauthExpiring))
	if err != nil || expiring != (Tokens{
		AccessToken: "replaced-access-token-not-a-secret", RefreshToken: "replaced-refresh-token-not-a-secret",
		AccessExpiresIn: 28800 * time.Second, RefreshExpiresIn: 15897600 * time.Second,
	}) {
		t.Errorf("oauth-expiring: %+v, %v", expiring, err)
	}
	nonExpiring, err := parseTokens(http.StatusOK, []byte(oauthNonExpiring))
	if err != nil || nonExpiring != (Tokens{AccessToken: "replaced-access-token-not-a-secret"}) {
		t.Errorf("oauth-nonexpiring: %+v, %v", nonExpiring, err)
	}
	for name, row := range map[string]struct {
		status int
		body   string
		want   error
	}{
		"oauth-error bad_verification_code": {http.StatusOK, oauthBadCode, ErrRefused},
		"refresh-invalid bad_refresh_token": {http.StatusOK, refreshInvalid, ErrRefused},
		"incorrect_client_credentials":      {http.StatusOK, tokenWrongSecret, ErrClient},
		"an unknown client's 404":           {http.StatusNotFound, tokenUnknown, ErrClient},
		"a server error":                    {http.StatusBadGateway, `<html>bad gateway</html>`, nil},
		"a 200 that is no JSON":             {http.StatusOK, `access_token=x&token_type=bearer`, nil},
		"a 200 with no access token":        {http.StatusOK, `{"token_type":"bearer"}`, nil},
	} {
		tokens, err := parseTokens(row.status, []byte(row.body))
		if err == nil || tokens != (Tokens{}) {
			t.Errorf("%s: %+v, %v, want an error and no tokens", name, tokens, err)
			continue
		}
		for _, kind := range []error{ErrRefused, ErrClient, ErrUnsent} {
			if errors.Is(err, kind) != (kind == row.want) {
				t.Errorf("%s: %v, is %v = %t, want %t", name, err, kind, errors.Is(err, kind), kind == row.want)
			}
		}
	}
}

// /user's answer names the account by its numeric id and login (github-user's published example),
// GitHub's 401 refuses the token, and a 403 (a rate limit) or an answer naming no id is an error
// that refuses nothing.
func TestUserAnswersNameTheNumericAccountOrRefuseTheToken(t *testing.T) {
	t.Parallel()
	user, err := parseUser(http.StatusOK, []byte(githubUserExample))
	if err != nil || user != (User{ID: 1, Login: "octocat"}) {
		t.Errorf("github-user example: %+v, %v", user, err)
	}
	if _, err := parseUser(http.StatusUnauthorized, []byte(userBadCreds)); !errors.Is(err, ErrRefused) {
		t.Errorf("github-user-bad-credentials: %v, want ErrRefused", err)
	}
	for name, row := range map[string]struct {
		status int
		body   string
	}{
		"a rate limit's 403": {http.StatusForbidden, `{"message":"API rate limit exceeded for user ID 1."}`},
		"no numeric id":      {http.StatusOK, `{"login":"octocat"}`},
		"no login":           {http.StatusOK, `{"id":1}`},
	} {
		if _, err := parseUser(row.status, []byte(row.body)); err == nil || errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want an error that is not ErrRefused", name, err)
		}
	}
}

// The exchange posts the code, the PKCE verifier, the one registered callback and the client's
// credentials as a form to the web origin's token endpoint, asking for JSON; the refresh posts the
// refresh token as grant_type=refresh_token. The revocation deletes the one access token at the
// API base, authenticated as the client. A request that never reaches GitHub is ErrUnsent, and an
// answer cut off mid-body is neither a refusal nor unsent, since GitHub may have rotated the pair.
// No error quotes the client secret or a token.
func TestRequestsCarryTheirGrantAndLostAnswersAreUncertain(t *testing.T) {
	t.Parallel()
	const secret = "client-secret-not-a-secret"
	type seen struct {
		method, path, accept, authorization string
		form                                url.Values
	}
	requests := make(chan seen, 8)
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		requests <- seen{r.Method, r.URL.Path, r.Header.Get("Accept"), r.Header.Get("Authorization"), r.PostForm}
		switch {
		case r.URL.Path == "/login/oauth/access_token" && r.PostForm.Get("grant_type") == "refresh_token":
			// The rotated pair's answer lost on the way: headers, then a body cut off.
			w.Header().Set("Content-Length", "200")
			_, _ = w.Write([]byte(`{"access_token":"`))
		case r.URL.Path == "/login/oauth/access_token":
			_, _ = w.Write([]byte(oauthExpiring))
		case r.URL.Path == "/applications/Iv1.client/token":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(github.Close)
	client := New("Iv1.client", secret, github.URL, github.URL)

	tokens, err := client.Exchange(t.Context(), "the-code", "the-verifier", "https://dispatch.example/auth/github/callback")
	if err != nil || tokens.AccessToken != "replaced-access-token-not-a-secret" {
		t.Fatalf("the exchange: %+v, %v", tokens, err)
	}
	exchange := <-requests
	if exchange.method != http.MethodPost || exchange.path != "/login/oauth/access_token" || exchange.accept != "application/json" ||
		exchange.form.Get("client_id") != "Iv1.client" || exchange.form.Get("client_secret") != secret ||
		exchange.form.Get("code") != "the-code" || exchange.form.Get("code_verifier") != "the-verifier" ||
		exchange.form.Get("redirect_uri") != "https://dispatch.example/auth/github/callback" || exchange.form.Has("grant_type") {
		t.Errorf("the exchange sent %+v", exchange)
	}

	_, err = client.Refresh(t.Context(), "the-refresh-token")
	if err == nil || errors.Is(err, ErrRefused) || errors.Is(err, ErrClient) || errors.Is(err, ErrUnsent) {
		t.Errorf("a refresh whose answer was cut off: %v, want an error of neither kind", err)
	}
	if refresh := <-requests; refresh.form.Get("grant_type") != "refresh_token" || refresh.form.Get("refresh_token") != "the-refresh-token" {
		t.Errorf("the refresh sent %+v", refresh)
	}
	if err != nil && (strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "the-refresh-token")) {
		t.Errorf("the refresh's error %q quotes a credential", err)
	}

	if err := client.Revoke(t.Context(), "the-access-token"); err != nil {
		t.Errorf("the revocation: %v", err)
	}
	revoke := <-requests
	request, _ := http.NewRequest(http.MethodDelete, "/", nil)
	request.SetBasicAuth("Iv1.client", secret)
	if revoke.method != http.MethodDelete || revoke.path != "/applications/Iv1.client/token" || revoke.authorization != request.Header.Get("Authorization") {
		t.Errorf("the revocation sent %+v", revoke)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := "http://" + listener.Addr().String()
	_ = listener.Close()
	if _, err := New("Iv1.client", secret, closed, closed).Refresh(t.Context(), "the-refresh-token"); !errors.Is(err, ErrUnsent) {
		t.Errorf("a refresh to an address nothing listens at: %v, want ErrUnsent", err)
	}
}
