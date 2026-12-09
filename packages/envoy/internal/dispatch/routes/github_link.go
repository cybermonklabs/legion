package routes

import (
	"crypto/sha256"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
)

// GitHubLink is how a person's browser links their GitHub account to their verified principal
// through GitHub's web application flow: ClientID is the GitHub App's client id
// (DISPATCH_APP_CLIENT_ID), ClientSecret its existing OAuth client secret for the code exchange
// and refresh (DISPATCH_GITHUB_LINK_CLIENT_SECRET), WebOrigin the GitHub web origin whose
// /login/oauth/authorize a link start sends the browser to (DISPATCH_GITHUB_WEB_ORIGIN,
// https://github.com unless a deployment names a fake), and CallbackURL the one callback the App
// registers (DISPATCH_GITHUB_LINK_CALLBACK_URL), which every link names as its redirect_uri from
// whichever origin it starts at. Each is the deployment's, never a request's. A link start
// answers 503 GITHUB_LINK_UNCONFIGURED while any is empty. ClientSecret never goes to a browser.
type GitHubLink struct {
	ClientID     string
	ClientSecret string
	WebOrigin    string
	CallbackURL  string
}

const (
	// githubLinkStartPath is the link start (authGitHubStart), a same-origin POST the origin guard
	// holds as a person's write (enforceCookieOrigin).
	githubLinkStartPath = "/auth/github/start"
	// githubLinkSettingsPage is the page a person without a verified principal comes back to after
	// the verified sign-in the link start sends them to: Settings, where the link starts.
	githubLinkSettingsPage = "/settings"
	// githubLinkCookie carries a link in flight (githubLinkFlow) in the browser that started it,
	// for the same-origin completion at the origin it started at, below /auth/github.
	githubLinkCookie     = "dispatch_github_link"
	githubLinkCookiePath = "/auth/github"
	// githubLinkMaxAge is how long a link may take from its start to its completion, in seconds:
	// the sign-in state's ten minutes (oauthStateMaxAge).
	githubLinkMaxAge = oauthStateMaxAge
	// githubLinkStateFormat and githubLinkFlowFormat lead the link's signed state and its flow
	// cookie's value, and githubLinkStatePurpose and githubLinkFlowPurpose are what each is signed
	// for (signValue): purposes of their own, so neither verifies as the other, as a sign-in state,
	// as a session cookie or as a principal cookie.
	githubLinkStateFormat  = "gs1"
	githubLinkFlowFormat   = "gf1"
	githubLinkStatePurpose = "dispatch github link state v1"
	githubLinkFlowPurpose  = "dispatch github link flow v1"
	// codeGitHubLinkUnconfigured is a link start on a server whose GitHubLink names no client id,
	// client secret, web origin or callback.
	codeGitHubLinkUnconfigured = "GITHUB_LINK_UNCONFIGURED"
	// codeGitHubLinkStartFailed is a link start that could not draw its random values or sign its
	// state or flow.
	codeGitHubLinkStartFailed = "GITHUB_LINK_START_FAILED"
)

// githubLinkTTL is githubLinkMaxAge as a duration.
const githubLinkTTL = githubLinkMaxAge * time.Second

// githubLinkState is the state a link start sends GitHub, which GitHub returns to the one
// callback: signed for githubLinkStatePurpose, so the callback trusts the origin it names, and it
// names no person, since it travels in URLs. Binding is the digest of the initiating principal and
// session generation (githubLinkBinding), which the flow cookie carries in full; Nonce ties it to
// that one flow cookie.
type githubLinkState struct {
	Nonce   string `json:"nonce"`
	Origin  string `json:"origin"`
	Binding string `json:"binding"`
	Exp     int64  `json:"exp"`
}

// githubLinkFlow is a link in flight as the browser that started it carries it, in the
// dispatch_github_link cookie, HttpOnly and SameSite=Strict below /auth/github: the state's Nonce,
// the PKCE verifier whose S256 challenge the authorization named, the initiating person and their
// verified principal, the session generation their session cookie carried at the start (none
// where their credential is no session, an IAP assertion), the origin the link started at, and
// when it lapses, in Unix seconds.
type githubLinkFlow struct {
	Nonce      string `json:"nonce"`
	Verifier   string `json:"verifier"`
	Email      string `json:"email"`
	Issuer     string `json:"issuer"`
	Subject    string `json:"subject"`
	Generation *int64 `json:"generation,omitempty"`
	Origin     string `json:"origin"`
	Exp        int64  `json:"exp"`
}

// githubLinkBinding is the digest a link's state carries of what its flow binds: the principal's
// issuer and subject and the source session generation, each length-prefixed so no value's text
// can end where another's would begin.
func githubLinkBinding(principal auth.Principal, generation *int64) string {
	text := strconv.Itoa(len(principal.Issuer)) + ":" + principal.Issuer + strconv.Itoa(len(principal.Subject)) + ":" + principal.Subject
	if generation != nil {
		text += "g" + strconv.FormatInt(*generation, 10)
	}
	digest := sha256.Sum256([]byte(text))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

// authGitHubStart starts linking the browser's person's GitHub account: a same-origin POST, which
// the origin guard holds to the request's own origin (enforceCookieOrigin), so a cross-site start
// is 403 ORIGIN_REFUSED there and starts nothing, and a GET is no route. It reads the request's
// verified browser principal (identity.PrincipalIdentity) and never the email: a request that
// proves no person is refused as every route refuses one (401 NO_IDENTITY, or the IAP verifier's
// own refusal); a person whose request carries no verified principal (a session cookie of a build
// that bound none, a session whose binding a later sign-in replaced, a header identity) is sent to
// a verified sign-in that returns to Settings where this server runs one (303 to /auth/start), and
// is refused 403 BROWSER_SIGN_IN_REQUIRED where it runs none (IAP, dev sign-in). A request that
// carries an Authorization header is refused 403 BROWSER_SIGN_IN_REQUIRED before anything is read,
// with or without a cookie beside it: a link starts from a browser's own sign-in, and a machine
// credential, whoever owns it, starts none. A server whose GitHubLink is incomplete answers 503
// GITHUB_LINK_UNCONFIGURED.
//
// A verified principal is sent to GitHub's authorization (303) with the App's client id, the one
// registered callback as redirect_uri, a state signed for this purpose alone (githubLinkState:
// the initiating origin, a digest of the principal and the source session generation, a nonce and
// the ten-minute expiry) and the S256 challenge of a fresh PKCE verifier. The flow the completion
// needs travels in the browser's signed flow cookie (githubLinkFlow), not in any process: whichever
// process the browser comes back to completes it. Starting again starts a fresh flow, and nothing
// is written to Dispatch's state.
func (r *router) authGitHubStart(w http.ResponseWriter, req *http.Request) {
	if strings.TrimSpace(req.Header.Get("Authorization")) != "" {
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "a GitHub account link starts from a person's verified browser sign-in, and this request carries a machine credential")
		return
	}
	email, principal, verified, err := r.browserPrincipal(req)
	if err != nil {
		identity.WriteError(w, err)
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	link := r.ctx.GitHubLink
	if link.ClientID == "" || link.ClientSecret == "" || link.WebOrigin == "" || link.CallbackURL == "" {
		writeCodeError(w, http.StatusServiceUnavailable, "GitHub account linking is not configured on this server (DISPATCH_APP_CLIENT_ID, DISPATCH_GITHUB_LINK_CLIENT_SECRET, DISPATCH_GITHUB_WEB_ORIGIN, DISPATCH_GITHUB_LINK_CALLBACK_URL)", codeGitHubLinkUnconfigured)
		return
	}
	if !verified {
		if r.ctx.SignIn != nil {
			http.Redirect(w, req, "/auth/start?next="+url.QueryEscape(githubLinkSettingsPage), http.StatusSeeOther)
			return
		}
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "linking a GitHub account needs a verified browser sign-in, and this request carries none")
		return
	}
	origin := r.ctx.hosts.publicOrigin(req)
	if origin == "" {
		writeAPIRefusal(w, req, apicode.OriginRefused, "invalid request origin")
		return
	}
	nonce, err := randomToken()
	if err != nil {
		writeCodeError(w, http.StatusInternalServerError, "state", codeGitHubLinkStartFailed)
		return
	}
	generation := r.sourceGeneration(req)
	exp := r.now().Add(githubLinkTTL).Unix()
	state, err := signValue(r.ctx.SigningKey, githubLinkStateFormat, githubLinkStatePurpose, githubLinkState{
		Nonce: nonce, Origin: origin, Binding: githubLinkBinding(principal, generation), Exp: exp,
	})
	if err != nil {
		writeCodeError(w, http.StatusInternalServerError, "state", codeGitHubLinkStartFailed)
		return
	}
	verifier := oauth2.GenerateVerifier()
	flow, err := signValue(r.ctx.SigningKey, githubLinkFlowFormat, githubLinkFlowPurpose, githubLinkFlow{
		Nonce: nonce, Verifier: verifier, Email: email, Issuer: principal.Issuer, Subject: principal.Subject,
		Generation: generation, Origin: origin, Exp: exp,
	})
	if err != nil {
		writeCodeError(w, http.StatusInternalServerError, "flow", codeGitHubLinkStartFailed)
		return
	}
	authorize := url.Values{
		"client_id":             {link.ClientID},
		"redirect_uri":          {link.CallbackURL},
		"state":                 {state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
	}
	http.SetCookie(w, githubLinkCookieFor(flow, githubLinkMaxAge, !r.ctx.InsecureCookie))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	slog.Info("dispatch: GitHub account link started", "email", email, "origin", origin)
	http.Redirect(w, req, link.WebOrigin+"/login/oauth/authorize?"+authorize.Encode(), http.StatusSeeOther)
}

// browserPrincipal is the request's person, as the deployment's identity signs them in (Login),
// and the verified browser principal the request's own credential names for that person
// (identity.PrincipalIdentity's Principal, which signs nobody in again); an identity that names no
// principal (a header identity, a server nobody signs in to) answers its person, or its refusal,
// and none.
func (r *router) browserPrincipal(req *http.Request) (string, auth.Principal, bool, error) {
	email, err := r.ctx.Identity.Login(req)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	principals, ok := r.ctx.Identity.(identity.PrincipalIdentity)
	if !ok {
		return email, auth.Principal{}, false, nil
	}
	principal, found, err := principals.Principal(req, email)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	return email, principal, found, nil
}

// sourceGeneration is the session generation of req's session cookie, which a cookie identity has
// just held to the person's current one (identity.CookieIdentity.Login), and nil under any other
// identity, whose person is no session: an IAP assertion is judged afresh on every request.
func (r *router) sourceGeneration(req *http.Request) *int64 {
	if _, cookie := r.ctx.Identity.(identity.CookieIdentity); !cookie {
		return nil
	}
	session, ok := auth.SessionFromRequest(req, r.ctx.SigningKey)
	if !ok {
		return nil
	}
	return &session.Generation
}

// githubLinkCookieFor is the flow cookie set to value for maxAge seconds (-1 clears it), below
// /auth/github, HttpOnly and SameSite=Strict: the completion is a same-origin request at the origin
// the link started at, so the cookie never needs to ride a cross-site request.
func githubLinkCookieFor(value string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     githubLinkCookie,
		Value:    value,
		Path:     githubLinkCookiePath,
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteStrictMode,
		MaxAge:   maxAge,
	}
}
