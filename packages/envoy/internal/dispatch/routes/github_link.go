package routes

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/oidc"
)

type GitHubLink struct {
	ClientID     string
	ClientSecret string
	WebOrigin    string
	CallbackURL  string
}

const (
	githubLinkStartPath          = "/auth/github/start"
	githubLinkCallbackPath       = "/auth/github/callback"
	githubLinkCompletePath       = "/auth/github/complete"
	githubLinkSettingsPage       = "/settings"
	githubLinkCookie             = "dispatch_github_link"
	githubLinkCookiePath         = "/auth/github"
	githubLinkPersonField        = "principal_key"
	githubLinkMaxAge             = oauthStateMaxAge
	githubLinkStateFormat        = "gs1"
	githubLinkFlowFormat         = "gf1"
	githubLinkStatePurpose       = "dispatch github link state v1"
	githubLinkFlowPurpose        = "dispatch github link flow v1"
	githubLinkMaxBody            = 16 << 10
	githubLinkMaxState           = 2048
	githubLinkCompletionTimeout  = 2*githuboauth.Timeout + 15*time.Second
	githubLinkRevokeTimeout      = 10 * time.Second
	codeGitHubLinkUnconfigured   = "GITHUB_LINK_UNCONFIGURED"
	codeGitHubLinkStartFailed    = "GITHUB_LINK_START_FAILED"
	codeGitHubLinkParamsInvalid  = "GITHUB_LINK_PARAMS_INVALID"
	codeGitHubLinkStateInvalid   = "GITHUB_LINK_STATE_INVALID"
	codeGitHubLinkPersonChanged  = "GITHUB_LINK_PERSON_CHANGED"
	codeGitHubLinkRefused        = "GITHUB_LINK_REFUSED"
	codeGitHubLinkEnded          = "GITHUB_LINK_ENDED"
	codeGitHubLinkFailed         = "GITHUB_LINK_FAILED"
	codeGitHubLinkOutcomeUnknown = "GITHUB_LINK_OUTCOME_UNKNOWN"
)

const githubLinkTTL = githubLinkMaxAge * time.Second

type githubLinkState struct {
	Nonce  string `json:"nonce"`
	Origin string `json:"origin"`
	Exp    int64  `json:"exp"`
}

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

func verifyGitHubLinkState(keys auth.SigningKeys, signed string, now time.Time) (githubLinkState, bool) {
	var state githubLinkState
	if !openValue(keys, githubLinkStateFormat, githubLinkStatePurpose, signed, &state) || state.Nonce == "" || now.Unix() >= state.Exp {
		return githubLinkState{}, false
	}
	return state, true
}

func setNoStoreNoReferrer(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("Referrer-Policy", "no-referrer")
}

func (r *router) authGitHubStart(w http.ResponseWriter, req *http.Request) {
	api.NameCredential(&r.ctx.apiDeps, req)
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
			writeOnwardPage(w, req.Host, "/auth/start?next="+url.QueryEscape(githubLinkSettingsPage), "Sign in to link your GitHub account")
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
	req.Body = http.MaxBytesReader(w, req.Body, githubLinkMaxBody)
	if person := req.PostFormValue(githubLinkPersonField); person != "" && person != r.principalKey(principal) {
		setNoStoreNoReferrer(w.Header())
		http.Redirect(w, req, githubLinkSettingsPage, http.StatusSeeOther)
		return
	}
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
			slog.Error("dispatch: record a GitHub account link's start failed", "email", email, "error", err)
			writeCodeError(w, http.StatusInternalServerError, "pending link", codeGitHubLinkStartFailed)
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
	slog.Info("dispatch: GitHub account link started", "email", email, "origin", origin)
	writeOnwardPage(w, req.Host, link.WebOrigin+"/login/oauth/authorize?"+authorize.Encode(), "Continue to GitHub")
}

func writeOnwardPage(w http.ResponseWriter, host, address, action string) {
	setPageHeaders(w.Header(), host, "", framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setNoStoreNoReferrer(w.Header())
	fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta http-equiv="refresh" content="0; url=%[1]s"><title>Dispatch: linking GitHub</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<p><a href="%[1]s">%[2]s</a></p>
</body></html>
`, html.EscapeString(address), action)
}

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

var githubLinkRelayPage = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>Dispatch: linking GitHub</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>Linking your GitHub account</h1>
<p id="status">Finishing the link...</p>
<p id="again" hidden><a href="` + githubLinkSettingsPage + `">Back to Settings</a></p>
<script>` + githubLinkRelayScript + `</script>
</body></html>
`

var githubLinkRelayScripts = inlineScriptSources([]byte(githubLinkRelayPage))

func scriptInts(values []int) string {
	words := make([]string, len(values))
	for i, value := range values {
		words[i] = strconv.Itoa(value)
	}
	return "[" + strings.Join(words, ", ") + "]"
}

func (r *router) authGitHubRelay(w http.ResponseWriter, req *http.Request) {
	setPageHeaders(w.Header(), req.Host, githubLinkRelayScripts, framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setNoStoreNoReferrer(w.Header())
	_, _ = io.WriteString(w, githubLinkRelayPage)
}

func (r *router) authGitHubComplete(w http.ResponseWriter, req *http.Request) {
	setNoStoreNoReferrer(w.Header())
	http.SetCookie(w, githubLinkCookieFor("", -1, !r.ctx.InsecureCookie))
	api.NameCredential(&r.ctx.apiDeps, req)
	if strings.TrimSpace(req.Header.Get("Authorization")) != "" {
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "a GitHub account link completes in the browser that started it, and this request carries a machine credential")
		return
	}
	connections, client := r.ctx.apiDeps.GitHubConnections, r.ctx.apiDeps.GitHubOAuth
	if connections == nil || client == nil || r.ctx.GitHubLink.CallbackURL == "" {
		writeCodeError(w, http.StatusServiceUnavailable, "GitHub account linking is not configured on this server", codeGitHubLinkUnconfigured)
		return
	}
	req.Body = http.MaxBytesReader(w, req.Body, githubLinkMaxBody)
	unreadable := req.ParseForm()
	email, principal, ok := r.requireLinkPerson(w, req)
	if !ok {
		return
	}
	if unreadable != nil {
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
		slog.Error("dispatch: take a GitHub account link's pending flow failed", "email", email, "error", err)
		writeCodeError(w, http.StatusInternalServerError, "the pending link could not be read", codeGitHubLinkFailed)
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
	if _, _, ok := r.requireLinkPerson(w, req.WithContext(work)); !ok {
		revokeUnkeptGitHubToken(work, client, tokens.AccessToken)
		return
	}
	if err := connections.CompleteLink(work, claim, user, tokens, client); err != nil {
		if errors.Is(err, store.ErrGitHubLinkOutcomeUnknown) {
			slog.Error("dispatch: a GitHub account link's outcome is unknown", "email", email, "error", err)
			writeCodeError(w, http.StatusInternalServerError, "GitHub may have been linked. Open Settings to see whether it is connected.", codeGitHubLinkOutcomeUnknown)
			return
		}
		revokeUnkeptGitHubToken(work, client, tokens.AccessToken)
		if errors.Is(err, store.ErrGitHubLinkEnded) {
			writeCodeError(w, http.StatusConflict, "the GitHub link was ended while it completed; start again in Settings", codeGitHubLinkEnded)
			return
		}
		slog.Error("dispatch: record a GitHub account link failed", "email", email, "error", err)
		writeCodeError(w, http.StatusInternalServerError, "the link could not be recorded", codeGitHubLinkFailed)
		return
	}
	slog.Info("dispatch: GitHub account linked", "email", email, "github_user_id", user.ID, "origin", flow.Origin)
	core.WriteJSON(w, http.StatusOK, okAnswer{OK: true})
}

func (r *router) requireLinkPerson(w http.ResponseWriter, req *http.Request) (string, auth.Principal, bool) {
	email, principal, verified, err := r.browserPrincipal(req)
	if err != nil {
		identity.WriteError(w, err)
		return "", auth.Principal{}, false
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	if !verified {
		writeAPIRefusal(w, req, apicode.BrowserSignInRequired, "linking a GitHub account needs a verified browser sign-in, and this request carries none")
		return "", auth.Principal{}, false
	}
	return email, principal, true
}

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

func sameGeneration(a, b *int64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func writeGitHubLinkFailure(w http.ResponseWriter, email, what string, err error) {
	if errors.Is(err, githuboauth.ErrRefused) {
		slog.Warn("dispatch: GitHub refused a GitHub account link", "email", email, "step", what, "error", err)
		writeCodeError(w, http.StatusBadRequest, fmt.Sprintf("GitHub refused to %s; start again in Settings", what), codeGitHubLinkRefused)
		return
	}
	slog.Error("dispatch: a GitHub account link failed at GitHub", "email", email, "step", what, "error", err)
	writeCodeError(w, http.StatusBadGateway, fmt.Sprintf("GitHub could not %s; start again in Settings", what), codeGitHubLinkFailed)
}

func revokeUnkeptGitHubToken(ctx context.Context, client *githuboauth.Client, token string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), githubLinkRevokeTimeout)
	defer cancel()
	if err := client.Revoke(ctx, token); err != nil {
		slog.Warn("dispatch: GitHub did not revoke the token of a GitHub account link that was not kept", "error", err)
	}
}

func (r *router) browserPrincipal(req *http.Request) (string, auth.Principal, bool, error) {
	email, err := api.TimeSignIn(r.ctx.Identity, req)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	core.HoldSignedInPerson(req.Context(), email)
	principal, found, err := r.principalOf(req, email)
	if err != nil {
		return "", auth.Principal{}, false, err
	}
	return email, principal, found, nil
}

func (r *router) principalOf(req *http.Request, email string) (auth.Principal, bool, error) {
	principals, ok := r.ctx.Identity.(identity.PrincipalIdentity)
	if !ok {
		return auth.Principal{}, false, nil
	}
	return core.TimePrincipal(principals, req, email)
}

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
