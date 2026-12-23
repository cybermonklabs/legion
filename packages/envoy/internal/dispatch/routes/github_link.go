package routes

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

// GitHubLink is how a person's browser links their GitHub account to their verified principal
// through GitHub's web application flow: ClientID is the GitHub App's client id
// (DISPATCH_APP_CLIENT_ID), ClientSecret its existing OAuth client secret for the code exchange
// and refresh (DISPATCH_GITHUB_LINK_CLIENT_SECRET), WebOrigin the GitHub web origin whose
// /login/oauth/authorize a link start sends the browser to and whose /login/oauth/access_token
// the completion exchanges the code at (DISPATCH_GITHUB_WEB_ORIGIN, https://github.com unless a
// deployment names a fake), and CallbackURL the one callback the App registers
// (DISPATCH_GITHUB_LINK_CALLBACK_URL), which every link names as its redirect_uri from whichever
// origin it starts at. Each is the deployment's, never a request's. A link start answers 503
// GITHUB_LINK_UNCONFIGURED while any is empty. ClientSecret never goes to a browser.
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
	// githubLinkCallbackPath is the one callback the App registers, at the canonical origin
	// (authGitHubCallback): it exchanges nothing and relays the code to the origin the link
	// started at.
	githubLinkCallbackPath = "/auth/github/callback"
	// githubLinkCompletePath is, at the origin a link started at, the relay document a GET
	// answers (authGitHubRelay) and the completion its POST is (authGitHubComplete), a person's
	// write the origin guard holds to that origin (enforceCookieOrigin).
	githubLinkCompletePath = "/auth/github/complete"
	// githubLinkSettingsPage is the page a person without a verified principal comes back to after
	// the verified sign-in the link start sends them to, and the page a completed link returns
	// the browser to: Settings, where the link starts.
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
	// githubLinkMaxBody bounds the completion's form, a code and a state of a few hundred bytes.
	githubLinkMaxBody = 16 << 10
	// githubLinkMaxState bounds the state a completion takes, which signValue wrote in a few
	// hundred bytes.
	githubLinkMaxState = 2048
	// githubLinkCompletionTimeout bounds a completion's work past its claim of the flow: the code
	// exchange and GitHub's /user, each within githuboauth.Timeout, and the write of the
	// connection. It runs on whether or not the browser still waits, so a spent code is recorded or
	// its token revoked.
	githubLinkCompletionTimeout = 2*githuboauth.Timeout + 15*time.Second
	// codeGitHubLinkUnconfigured is a link start on a server whose GitHubLink names no client id,
	// client secret, web origin or callback, and a completion on a server that also keeps no
	// connections (no database or no signing key).
	codeGitHubLinkUnconfigured = "GITHUB_LINK_UNCONFIGURED"
	// codeGitHubLinkStartFailed is a link start that could not sign its state or flow, or record
	// its pending flow.
	codeGitHubLinkStartFailed = "GITHUB_LINK_START_FAILED"
	// codeGitHubLinkParamsInvalid is a callback that carries GitHub's error, or no code or state,
	// and a completion with no code or state, or one too long.
	codeGitHubLinkParamsInvalid = "GITHUB_LINK_PARAMS_INVALID"
	// codeGitHubLinkStateInvalid is a callback whose state does not verify, has lapsed or names an
	// origin the server does not serve, and a completion with no flow cookie, a flow cookie or a
	// state that does not verify or has lapsed, a state of another flow or another origin, or a
	// flow no pending row holds any more (expired, completed already, or ended by an unlink).
	codeGitHubLinkStateInvalid = "GITHUB_LINK_STATE_INVALID"
	// codeGitHubLinkPersonChanged is a completion by another person, principal or session than
	// the one that started its flow.
	codeGitHubLinkPersonChanged = "GITHUB_LINK_PERSON_CHANGED"
	// codeGitHubLinkRefused is a completion whose code GitHub refused to exchange, or whose token
	// GitHub's /user refused.
	codeGitHubLinkRefused = "GITHUB_LINK_REFUSED"
	// codeGitHubLinkEnded is a completion an unlink, a revocation or another completion overtook
	// while it exchanged its code.
	codeGitHubLinkEnded = "GITHUB_LINK_ENDED"
	// codeGitHubLinkFailed is a completion GitHub did not answer, answered in a way that names no
	// token or account, or whose flow or connection the database could not record.
	codeGitHubLinkFailed = "GITHUB_LINK_FAILED"
	// codeGitHubLinkOutcomeUnknown is a completion whose write the database neither confirmed nor
	// refused (store.ErrGitHubLinkOutcomeUnknown): the account may be linked.
	codeGitHubLinkOutcomeUnknown = "GITHUB_LINK_OUTCOME_UNKNOWN"
)

// githubLinkTTL is githubLinkMaxAge as a duration.
const githubLinkTTL = githubLinkMaxAge * time.Second

// githubLinkState is the state a link start sends GitHub, which GitHub returns to the one
// callback: signed for githubLinkStatePurpose, so the callback trusts the origin it names. It
// travels in URLs, so it names no person and carries no digest of one: Nonce ties it to the one
// flow cookie that names the person (githubLinkFlow) and to that flow's pending row.
type githubLinkState struct {
	Nonce  string `json:"nonce"`
	Origin string `json:"origin"`
	Exp    int64  `json:"exp"`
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

// verifyGitHubLinkState returns the link state signed carries when its MAC verifies under any key
// of keys for githubLinkStatePurpose, it names a nonce and it has not lapsed at now.
func verifyGitHubLinkState(keys auth.SigningKeys, signed string, now time.Time) (githubLinkState, bool) {
	var state githubLinkState
	if !openValue(keys, githubLinkStateFormat, githubLinkStatePurpose, signed, &state) || state.Nonce == "" || now.Unix() >= state.Exp {
		return githubLinkState{}, false
	}
	return state, true
}

// setNoStoreNoReferrer sets Cache-Control: no-store and Referrer-Policy: no-referrer on header, so
// no cache keeps the link's answer it heads and no request that answer leads to names its address:
// the start's redirect, the callback, the relay and the completion carry both.
func setNoStoreNoReferrer(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
}

// authGitHubStart starts linking the browser's person's GitHub account: a same-origin POST, which
// the origin guard holds to the request's own origin (enforceCookieOrigin), so a cross-site start
// is 403 ORIGIN_REFUSED there and starts nothing, and a GET is no route. It reads the request's
// verified browser principal (identity.PrincipalIdentity) and never the email: a request that
// proves no person is refused as every route refuses one (401 NO_IDENTITY, or the IAP verifier's
// own refusal); a person whose request carries no verified principal (a session cookie of a build
// that bound none; a session whose binding a later sign-in ended, whether a sign-in under another
// issuer or subject or one that bound no principal; a header identity) is sent to a verified
// sign-in that returns to Settings where this server runs one (303 to /auth/start), and is refused
// 403 BROWSER_SIGN_IN_REQUIRED where it runs none (IAP, dev sign-in). A request that carries an
// Authorization header is refused 403 BROWSER_SIGN_IN_REQUIRED before the route reads anything,
// with or without a cookie beside it: a link starts from a browser's own sign-in, and a machine
// credential, whoever owns it, starts none. A server whose GitHubLink is incomplete answers 503
// GITHUB_LINK_UNCONFIGURED.
//
// A verified principal is sent to GitHub's authorization (303) with the App's client id, the one
// registered callback as redirect_uri, a state signed for this purpose alone (githubLinkState:
// the initiating origin, a nonce and the ten-minute expiry) and the S256 challenge of a fresh
// PKCE verifier. The PKCE verifier and the rest of what the completion proves travel in the
// browser's signed flow cookie (githubLinkFlow), not in any process: whichever process the
// browser comes back to completes it. Where the server keeps GitHub connections, the start also
// records the flow's nonce as pending for the principal at its current connection generation
// (store's StartLink), which the completion takes once and an unlink ends; that record is what
// bounds the flow to ten minutes on the database's clock and refuses its replay. A server that
// keeps no connections records nothing, and no completion links there. Starting again starts a
// fresh flow under a nonce of its own.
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
	// 24 bytes: 192 bits make a nonce nobody can guess, and nothing reads its length (the
	// callback checks only that it is not empty and that the state's and the flow's match).
	nonce := auth.RandomToken("", 24)
	generation := r.sourceGeneration(req)
	exp := r.now().Add(githubLinkTTL).Unix()
	state, err := signValue(r.ctx.SigningKey, githubLinkStateFormat, githubLinkStatePurpose, githubLinkState{
		Nonce: nonce, Origin: origin, Exp: exp,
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
	if connections := r.ctx.apiDeps.GitHubConnections; connections != nil {
		if err := connections.StartLink(req.Context(), nonce, email, principal, githubLinkTTL); err != nil {
			answer, conflict := api.WriteMountFailure(w, req, err)
			if !conflict {
				slog.Error("dispatch: record a GitHub account link's start failed", "email", email, "error", err)
			}
			writeCodeError(answer, http.StatusInternalServerError, "pending link", codeGitHubLinkStartFailed)
			return
		}
	}
	authorize := url.Values{
		"client_id":             {link.ClientID},
		"redirect_uri":          {link.CallbackURL},
		"state":                 {state},
		"code_challenge":        {oauth2.S256ChallengeFromVerifier(verifier)},
		"code_challenge_method": {"S256"},
	}
	http.SetCookie(w, githubLinkCookieFor(flow, githubLinkMaxAge, !r.ctx.InsecureCookie))
	setNoStoreNoReferrer(w.Header())
	slog.Info("dispatch: GitHub account link started", "email", email, "origin", origin)
	http.Redirect(w, req, link.WebOrigin+"/login/oauth/authorize?"+authorize.Encode(), http.StatusSeeOther)
}

// authGitHubCallback is the one callback the App registers, where GitHub sends the browser back
// with the authorization's code and state, a cross-site navigation that may carry no Strict
// cookie. It exchanges nothing and reads no person: it verifies the state's signature for
// githubLinkStatePurpose and its ten-minute expiry, and that the origin the start wrote into it is
// one the server serves as itself (the canonical origin or a served address, never a former
// address and never an origin the browser chose), and redirects (303) to the relay document at
// that origin, githubLinkCompletePath, with the code and the state in the URL's fragment, which no
// browser sends to a server or in a Referer. The answer sends Referrer-Policy: no-referrer and
// Cache-Control: no-store. GitHub's error (the person cancelled), a missing code or state and a
// code longer than oidc.MaxCallbackCode are 400 GITHUB_LINK_PARAMS_INVALID; a state that does not
// verify, has lapsed or names an origin the server does not serve is 400
// GITHUB_LINK_STATE_INVALID; neither relays anything.
func (r *router) authGitHubCallback(w http.ResponseWriter, req *http.Request) {
	setNoStoreNoReferrer(w.Header())
	code, signed, err := auth.ParseCallback(req)
	if err != nil {
		var refused *auth.CallbackError
		if errors.As(err, &refused) {
			writeCodeError(w, http.StatusBadRequest, "GitHub did not authorize the link; start again in Settings", codeGitHubLinkParamsInvalid)
			return
		}
		writeCodeError(w, http.StatusBadRequest, "GitHub link callback: "+err.Error(), codeGitHubLinkParamsInvalid)
		return
	}
	state, ok := verifyGitHubLinkState(r.ctx.SigningKey, signed, r.now())
	if !ok || !r.ctx.hosts.serves(state.Origin) {
		writeCodeError(w, http.StatusBadRequest, "invalid or expired GitHub link state; start again in Settings", codeGitHubLinkStateInvalid)
		return
	}
	relay := url.Values{"code": {code}, "state": {signed}}
	w.Header().Set("Location", state.Origin+githubLinkCompletePath+"#"+relay.Encode())
	w.WriteHeader(http.StatusSeeOther)
}

// githubLinkRelayScript is the relay document's one script: it reads the code and the state from
// the address's fragment, removes the fragment from the address and the history entry
// (history.replaceState) before anything is sent, and posts both to the completion at its own
// origin. It posts with fetch, whose request mode is cors, so the browser sends the page's own
// Origin, which the origin guard compares (enforceCookieOrigin), and no Referer under the page's
// no-referrer policy; a form's navigation would send Origin: null there. A completed link returns
// the browser to Settings; a refusal stays on the page and says why.
//
// While a release rolls out, an older build that has no completion route answers the POST with
// writeNoRoute's 404, before any handler runs. The page cannot be reloaded for another try, since
// the fragment is gone, so the script sends that same POST again as every page request does
// (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once", Routes): after
// each of the contracts' waits (contracts.NoRouteRetryDelaysMS), each jittered by a quarter, and
// then says a release is in
// progress in the contracts' words (contracts.NoRouteRollingReleaseMessage). Every other answer
// ends the page's attempt; one that says the link may have been recorded
// (GITHUB_LINK_OUTCOME_UNKNOWN) is shown as itself, not as a refusal.
//
// The start, the callback and the relay document itself are navigations, which get no such retry
// during the release that adds GitHub linking (the package documentation's relay route).
var githubLinkRelayScript = `(function () {
  var fragment = new URLSearchParams(location.hash.slice(1));
  history.replaceState(null, "", location.pathname);
  var body = new URLSearchParams();
  body.set("code", fragment.get("code") || "");
  body.set("state", fragment.get("state") || "");
  var status = document.getElementById("status");
  var again = document.getElementById("again");
  var waits = ` + scriptInts(contracts.NoRouteRetryDelaysMS) + `;
  function refused(reason) {
    status.textContent = "GitHub was not linked: " + reason;
    again.hidden = false;
  }
  function complete(attempt) {
    fetch("` + githubLinkCompletePath + `", { method: "POST", body: body, credentials: "same-origin", referrerPolicy: "no-referrer", cache: "no-store" })
      .then(function (response) {
        if (response.ok) {
          location.replace("` + githubLinkSettingsPage + `");
          return;
        }
        return response.json().catch(function () { return {}; }).then(function (answer) {
          if (answer.code === "` + codeGitHubLinkOutcomeUnknown + `") {
            status.textContent = answer.error;
            again.hidden = false;
          } else if (response.status !== 404 || answer.code !== "NOT_FOUND" || answer.error !== "no route for POST ` + githubLinkCompletePath + `") {
            refused(answer.error || "the server answered " + response.status);
          } else if (attempt === waits.length) {
            refused(` + strconv.Quote(contracts.NoRouteRollingReleaseMessage) + `);
          } else {
            setTimeout(function () { complete(attempt + 1); }, waits[attempt] * (0.75 + Math.random() * 0.5));
          }
        });
      }, function () { refused("the server could not be reached"); });
  }
  complete(0);
})();`

// githubLinkRelayPage is the relay document authGitHubRelay answers.
var githubLinkRelayPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Dispatch: linking GitHub</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>Linking your GitHub account</h1>
<p id="status">Finishing the link...</p>
<p id="again" hidden><a href="` + githubLinkSettingsPage + `">Back to Settings</a></p>
<script>` + githubLinkRelayScript + `</script>
</body></html>
`

// githubLinkRelayPolicy is the relay document's report-only policy, which names its script's hash
// (pageReportPolicy).
var githubLinkRelayPolicy = pageReportPolicy(inlineScriptSources([]byte(githubLinkRelayPage)))

// scriptInts is values as a JavaScript array literal.
func scriptInts(values []int) string {
	words := make([]string, len(values))
	for i, value := range values {
		words[i] = strconv.Itoa(value)
	}
	return "[" + strings.Join(words, ", ") + "]"
}

// authGitHubRelay answers the relay document the callback sends the browser to, at the origin the
// link started at (githubLinkRelayScript), with the page headers every page carries
// (setPageHeaders), Referrer-Policy: no-referrer and Cache-Control: no-store. It reads nothing of
// the request: the code and the state are in the address's fragment, which reaches no server.
func (r *router) authGitHubRelay(w http.ResponseWriter, _ *http.Request) {
	setPageHeaders(w.Header(), githubLinkRelayPolicy, framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setNoStoreNoReferrer(w.Header())
	_, _ = io.WriteString(w, githubLinkRelayPage)
}

// authGitHubComplete completes a link: the relay document's same-origin POST of the code and the
// state, at the origin the link started at, which the origin guard holds to that origin with an
// Authorization header or without one (enforceCookieOrigin). Every answer of the completion clears
// the flow cookie (clearingGitHubLinkFlow, before the write's attempts), so a flow completes or
// fails once in its browser; the origin guard's 403 ORIGIN_REFUSED runs before it and clears
// nothing. In order, it proves:
//
//   - the request's verified browser principal, as the start reads it (browserPrincipal): 403
//     BROWSER_SIGN_IN_REQUIRED for an Authorization header or a person with no verified
//     principal, and the identity's own refusal (401 NO_IDENTITY) for a request that proves no
//     person, a browser signed out since the start among them;
//   - the form's code and state: 400 GITHUB_LINK_PARAMS_INVALID where either is missing or too
//     long;
//   - the browser's flow cookie and the state, each verifying for its own purpose and not lapsed,
//     naming one nonce and this origin: 400 GITHUB_LINK_STATE_INVALID otherwise, which a browser
//     that never started the flow (another person's browser, the other hostname) gets;
//   - the same person, principal and session generation as the start (the flow): 403
//     GITHUB_LINK_PERSON_CHANGED otherwise;
//   - the flow's pending row, which it takes in one statement (store's ClaimLink), so a replay, a
//     flow past its ten minutes on the database's clock, and one an unlink ended get 400
//     GITHUB_LINK_STATE_INVALID.
//
// Only then does it exchange the code at the GitHub web origin with the App's client id and secret,
// the flow's PKCE verifier and the one registered callback, read the numeric GitHub account the
// token acts for from GitHub's /user (never a login the browser sends), and write the sealed
// connection (store's CompleteLink), which an unlink or another generation change since the start
// defeats; a relink over a connected account revokes at GitHub the access token it replaces, with
// the route's own GitHub client. GitHub's refusal of the code or of the token at /user is 400
// GITHUB_LINK_REFUSED, a completion an unlink or a revocation overtook is 409 GITHUB_LINK_ENDED,
// and GitHub not answering, or answering with no token or account, is 502 GITHUB_LINK_FAILED; a
// token no connection keeps is revoked at GitHub. A write whose COMMIT answered an error that the
// database then neither confirms nor refuses is 500 GITHUB_LINK_OUTCOME_UNKNOWN, and its token is
// kept, since the connection may hold it. A take of the pending row that conflicts with another
// transaction on each of its three attempts is the attempt runner's 503 WRITE_CONFLICT, having
// exchanged no code; the flow ends with it, as with every answer, so the person starts the link
// again in Settings. A server whose link is unconfigured, or that keeps no connections, answers
// 503 GITHUB_LINK_UNCONFIGURED. A completed link answers 200 {"ok": true}, which the relay
// document follows to Settings. Every answer sends Cache-Control: no-store and Referrer-Policy:
// no-referrer, and none carries a token.
func (r *router) authGitHubComplete(w http.ResponseWriter, req *http.Request) {
	if strings.TrimSpace(req.Header.Get("Authorization")) != "" {
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "a GitHub account link completes in the browser that started it, and this request carries a machine credential")
		return
	}
	connections, client := r.ctx.apiDeps.GitHubConnections, r.ctx.apiDeps.GitHubOAuth
	if connections == nil || client == nil || r.ctx.GitHubLink.CallbackURL == "" {
		writeCodeError(w, http.StatusServiceUnavailable, "GitHub account linking is not configured on this server", codeGitHubLinkUnconfigured)
		return
	}
	email, principal, verified, err := r.browserPrincipal(req)
	if err != nil {
		identity.WriteError(w, err)
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	if !verified {
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "linking a GitHub account needs a verified browser sign-in, and this request carries none")
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, githubLinkMaxBody)
	if err := req.ParseForm(); err != nil {
		writeCodeError(w, http.StatusBadRequest, "the completion's form could not be read", codeGitHubLinkParamsInvalid)
		return
	}
	code, signed := strings.TrimSpace(req.PostForm.Get("code")), strings.TrimSpace(req.PostForm.Get("state"))
	if code == "" || signed == "" || len(code) > oidc.MaxCallbackCode || len(signed) > githubLinkMaxState {
		writeCodeError(w, http.StatusBadRequest, "the completion needs the code and the state GitHub's callback carried", codeGitHubLinkParamsInvalid)
		return
	}
	flow, ok := r.githubLinkInFlight(req, signed)
	if !ok {
		writeCodeError(w, http.StatusBadRequest, "no GitHub link this browser started at this address matches the completion; start again in Settings", codeGitHubLinkStateInvalid)
		return
	}
	generation := r.sourceGeneration(req)
	if flow.Email != email || flow.Issuer != principal.Issuer || flow.Subject != principal.Subject || !sameGeneration(flow.Generation, generation) {
		slog.Warn("dispatch: a GitHub account link was completed by another person or session than started it", "email", email)
		writeCodeError(w, http.StatusForbidden, "this GitHub link was started by another person or session; start again in Settings", codeGitHubLinkPersonChanged)
		return
	}
	claim, err := connections.ClaimLink(req.Context(), flow.Nonce, email, principal, githubLinkTTL)
	if errors.Is(err, store.ErrGitHubLinkNotPending) {
		writeCodeError(w, http.StatusBadRequest, "this GitHub link has expired, was completed already or was ended; start again in Settings", codeGitHubLinkStateInvalid)
		return
	}
	if err != nil {
		answer, conflict := api.WriteMountFailure(w, req, err)
		if !conflict {
			slog.Error("dispatch: take a GitHub account link's pending flow failed", "email", email, "error", err)
		}
		writeCodeError(answer, http.StatusInternalServerError, "the pending link could not be read", codeGitHubLinkFailed)
		return
	}
	work, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), githubLinkCompletionTimeout)
	defer cancel()
	tokens, err := client.Exchange(work, code, flow.Verifier, r.ctx.GitHubLink.CallbackURL)
	if err != nil {
		writeGitHubLinkFailure(w, email, "exchange the code", err)
		return
	}
	user, err := client.User(work, tokens.AccessToken)
	if err != nil {
		revokeUnkeptGitHubToken(work, client, tokens.AccessToken)
		writeGitHubLinkFailure(w, email, "read the account at /user", err)
		return
	}
	if err := connections.CompleteLink(work, claim, user, tokens, client); err != nil {
		if errors.Is(err, store.ErrGitHubLinkOutcomeUnknown) {
			// The connection may hold the token, so it is kept: revoking a token the connection
			// holds would leave the account connected with a token GitHub refuses, which nothing
			// repairs, while a token no connection holds is used by nothing.
			slog.Error("dispatch: a GitHub account link's outcome is unknown", "email", email, "error", err)
			answer, _ := api.WriteMountFailure(w, req, err)
			writeCodeError(answer, http.StatusInternalServerError, "GitHub may have been linked. Open Settings to see whether it is connected.", codeGitHubLinkOutcomeUnknown)
			return
		}
		revokeUnkeptGitHubToken(work, client, tokens.AccessToken)
		if errors.Is(err, store.ErrGitHubLinkEnded) {
			writeCodeError(w, http.StatusConflict, "the GitHub link was ended while it completed; start again in Settings", codeGitHubLinkEnded)
			return
		}
		slog.Error("dispatch: record a GitHub account link failed", "email", email, "error", err)
		answer, _ := api.WriteMountFailure(w, req, err)
		writeCodeError(answer, http.StatusInternalServerError, "the link could not be recorded", codeGitHubLinkFailed)
		return
	}
	slog.Info("dispatch: GitHub account linked", "email", email, "github_user_id", user.ID, "origin", flow.Origin)
	api.WriteJSON(w, http.StatusOK, map[string]any{"ok": true})
}

// clearingGitHubLinkFlow sets on the outer writer, before the write's attempts
// (background.WrapWriteMount), what every answer of the link's completion carries:
// Cache-Control: no-store, Referrer-Policy: no-referrer and the flow cookie's deletion. Each
// attempt's held answer starts as a copy of the outer writer's headers, so the completion's own
// answers keep them, and so does the attempt runner's 503 WRITE_CONFLICT, which it writes on the
// outer writer once every attempt conflicted. It runs inside the origin guard, whose 403 sets none
// of them.
func (r *router) clearingGitHubLinkFlow(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		setNoStoreNoReferrer(w.Header())
		http.SetCookie(w, githubLinkCookieFor("", -1, !r.ctx.InsecureCookie))
		next(w, req)
	}
}

// githubLinkInFlight is the flow req's browser carries in its flow cookie, where the cookie and
// the state signed each verify for its own purpose under the server's keys and have not lapsed,
// both name one nonce, and both name the origin req came to (hostOrigins.publicOrigin): the
// browser started that very flow at this address.
func (r *router) githubLinkInFlight(req *http.Request, signed string) (githubLinkFlow, bool) {
	now := r.now()
	var flow githubLinkFlow
	cookie, err := req.Cookie(githubLinkCookie)
	if err != nil || !openValue(r.ctx.SigningKey, githubLinkFlowFormat, githubLinkFlowPurpose, cookie.Value, &flow) {
		return githubLinkFlow{}, false
	}
	state, ok := verifyGitHubLinkState(r.ctx.SigningKey, signed, now)
	origin := r.ctx.hosts.publicOrigin(req)
	if !ok || flow.Nonce == "" || flow.Verifier == "" || now.Unix() >= flow.Exp ||
		subtle.ConstantTimeCompare([]byte(state.Nonce), []byte(flow.Nonce)) != 1 ||
		origin == "" || state.Origin != origin || flow.Origin != origin {
		return githubLinkFlow{}, false
	}
	return flow, true
}

// sameGeneration reports whether two session generations are one: both none, or both the same.
func sameGeneration(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// writeGitHubLinkFailure answers a completion whose step what with GitHub failed with err: 400
// GITHUB_LINK_REFUSED where GitHub refused the code or the token (githuboauth.ErrRefused), and 502
// GITHUB_LINK_FAILED for every other failure, a refusal of the client's own credentials among
// them, which is the deployment's to fix. It logs err, which names no token or code.
func writeGitHubLinkFailure(w http.ResponseWriter, email, what string, err error) {
	if errors.Is(err, githuboauth.ErrRefused) {
		slog.Warn("dispatch: GitHub refused a GitHub account link", "email", email, "step", what, "error", err)
		writeCodeError(w, http.StatusBadRequest, fmt.Sprintf("GitHub refused to %s; start again in Settings", what), codeGitHubLinkRefused)
		return
	}
	slog.Error("dispatch: a GitHub account link failed at GitHub", "email", email, "step", what, "error", err)
	writeCodeError(w, http.StatusBadGateway, fmt.Sprintf("GitHub could not %s; start again in Settings", what), codeGitHubLinkFailed)
}

// revokeUnkeptGitHubToken revokes at GitHub an access token a completion obtained and keeps in no
// connection, so no live token is left that Dispatch does not hold. A revocation that fails is
// logged without the token.
func revokeUnkeptGitHubToken(ctx context.Context, client *githuboauth.Client, token string) {
	if err := client.Revoke(ctx, token); err != nil {
		slog.Warn("dispatch: GitHub did not revoke the token of a GitHub account link that was not kept", "error", err)
	}
}

// browserPrincipal is the request's person, as the deployment's identity signs them in (Login),
// and the verified browser principal the request's own credential names for that person
// (identity.PrincipalIdentity's Principal, which signs nobody in again); an identity that names no
// principal (a header identity, a server nobody signs in to) answers its person, or its refusal,
// and none. A GitHub link write answers what resolveWriteMountPrincipal resolved before its
// attempts. The sign-in is a span of the request's authentication time (api.TimeSignIn), which
// the mount's Background.TimeAuth observes, as r.login's is.
func (r *router) browserPrincipal(req *http.Request) (string, auth.Principal, bool, error) {
	if resolved, ok := req.Context().Value(browserPrincipalKey{}).(resolvedBrowserPrincipal); ok {
		return resolved.email, resolved.principal, resolved.verified, resolved.err
	}
	return r.readBrowserPrincipal(req)
}

func (r *router) readBrowserPrincipal(req *http.Request) (string, auth.Principal, bool, error) {
	email, err := api.TimeSignIn(r.ctx.Identity, req)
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

type browserPrincipalKey struct{}

// resolvedBrowserPrincipal is browserPrincipal's answer, refusal included, as
// resolveWriteMountPrincipal resolved it.
type resolvedBrowserPrincipal struct {
	email     string
	principal auth.Principal
	verified  bool
	err       error
}

// resolveWriteMountPrincipal resolves the browser principal once, before a write's attempts, as
// resolveWriteMountLogin resolves a login: an issuer refresh or discovery that Login makes belongs
// to the request's identity, not to the link work that might run again. It writes nothing; the
// handler answers the principal or its refusal where it reads it. A request that carries a machine
// credential resolves nothing here, since its handler refuses it before it reads a principal.
func (r *router) resolveWriteMountPrincipal(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if strings.TrimSpace(req.Header.Get("Authorization")) == "" {
			var resolved resolvedBrowserPrincipal
			resolved.email, resolved.principal, resolved.verified, resolved.err = r.readBrowserPrincipal(req)
			req = req.WithContext(context.WithValue(req.Context(), browserPrincipalKey{}, resolved))
		}
		next(w, req)
	}
}

// sourceGeneration is the session generation of req's session cookie under a cookie identity, and
// nil under any other identity, whose person is no session: an IAP assertion is judged afresh on
// every request.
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
