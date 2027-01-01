package routes

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/oidc"
)

const oauthStateTTL = oauthStateMaxAge * time.Second

func (r *router) authStart(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w, req)
		return
	}
	state := auth.RandomToken("", 24)
	nonce := auth.RandomToken("", 24)
	authURL, err := r.ctx.SignIn.AuthURL(req.Context(), r.ctx.hosts.callbackURL(req), state, nonce)
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: sign-in not started: the sign-in issuer is not discovered", apirefusal.LogFields(err)...)
		}
		identity.WriteError(w, req, apirefusal.V1, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	value, err := signOAuthState(r.ctx.SigningKey, oauthState{
		State: state,
		Nonce: nonce,
		Next:  signInNext(req.URL.Query().Get("next")),
		Exp:   time.Now().Add(oauthStateTTL).Unix(),
	})
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninStartFailed, "state")
		return
	}
	http.SetCookie(w, oauthStateCookieFor(value, oauthStateMaxAge, !r.ctx.InsecureCookie))
	// arch: sends id=web-oidc in="Dispatch web page" to="Other outside services" via="HTTP or HTTPS OpenID Connect redirect" crosses="Browser login consent and authorization code" direction="two-way" when="DISPATCH_SIGNIN_ISSUER"
	http.Redirect(w, req, authURL, http.StatusFound)
}

func init() { apirefusal.Forwards(issuerRefusalFields) }

func issuerRefusalFields(code string, err error) []any {
	fields := append([]any{"code", code, "operation", "GET /auth/callback"}, apirefusal.LogFields(err)...)
	return append(fields, auth.IssuerRefusalFields(err)...)
}

func (r *router) authCallback(w http.ResponseWriter, req *http.Request) {
	if r.ctx.SignIn == nil {
		signInUnconfigured(w, req)
		return
	}
	code, state, err := auth.ParseCallback(req)
	if err != nil {
		var issuer *auth.CallbackError
		if errors.As(err, &issuer) {
			slog.Warn("dispatch: the sign-in issuer refused the sign-in", issuerRefusalFields(apicode.AuthParamsInvalid.ServerName(), err)...)
			apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, "sign-in callback was refused by the sign-in issuer")
			return
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthParamsInvalid, err.Error())
		return
	}
	http.SetCookie(w, oauthStateCookieFor("", -1, !r.ctx.InsecureCookie))
	cookie, err := req.Cookie(oauthStateCookie)
	if err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthStateInvalid, "invalid or expired state — start over at /auth/start")
		return
	}
	pending, ok := verifyOAuthState(r.ctx.SigningKey, cookie.Value, time.Now())
	if !ok || subtle.ConstantTimeCompare([]byte(state), []byte(pending.State)) != 1 {
		apirefusal.Write(w, req, apirefusal.V1, apicode.AuthStateInvalid, "invalid or expired state — start over at /auth/start")
		return
	}
	// arch: sends id=dispatch-oidc in="Dispatch server" to="Other outside services" via="HTTP or HTTPS OpenID Connect" crosses="Discovery, authorization code exchange, and identity verification for Dispatch sign-in" direction="two-way" when="DISPATCH_SIGNIN_ISSUER"
	session, err := r.ctx.SignIn.Exchange(req.Context(), r.ctx.hosts.callbackURL(req), code, pending.Nonce)
	clientLeft := accesslog.ClosedByClient(w, err)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		if !clientLeft {
			slog.Warn("dispatch: sign-in code exchange failed: the sign-in issuer is undiscovered, could not answer, or its key set could not be read", issuerRefusalFields(apicode.SigninUnavailable.V1Name(), err)...)
		}
		identity.WriteError(w, req, apirefusal.V1, fmt.Errorf("%w: %w", identity.ErrSignInUnavailable, err))
		return
	}
	if err != nil {
		if !clientLeft {
			slog.Warn("dispatch: sign-in code exchange failed", issuerRefusalFields(apicode.SigninFailed.ServerName(), err)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninFailed, "sign-in failed: the sign-in issuer's answer could not be used")
		return
	}
	email, err := r.ctx.SignInRule.Person(session.Claims)
	if err != nil {
		slog.Warn("dispatch: sign-in refused", append(r.ctx.SignInRule.RefusalLogFields(session.Claims), "reason", identity.RefusalReason(err))...)
		writeSignInRefusedPage(w, req.Host, email, pending.Next, err)
		return
	}
	subject := r.ctx.SignInRule.Subject(session.Claims)
	run, err := r.writeSignIn(req.Context(), email, subject, session)
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: record sign-in failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninRecordFailed, "record sign-in")
		return
	}
	if !r.issueSession(w, req, email, subject, run) {
		return
	}
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	http.Redirect(w, req, sanitizeNext(pending.Next), http.StatusFound)
}

func (r *router) writeSignIn(ctx context.Context, email, subject string, session oidc.Session) (string, error) {
	principal, verified := identity.VerifiedPrincipal(session.Claims)
	if r.ctx.principals == nil || !verified {
		return "", r.ctx.SignInRule.WriteSignIn(ctx, r.ctx.People, email, subject, session.RefreshToken, session.Claims.Name)
	}
	return r.ctx.SignInRule.WriteVerifiedSignIn(ctx, r.ctx.principals, email, subject, session.RefreshToken, session.Claims.Name, principal)
}

func (r *router) issueSession(w http.ResponseWriter, req *http.Request, email, subject, run string) bool {
	generation := int64(0)
	if r.ctx.Sessions != nil {
		var err error
		generation, err = r.ctx.Sessions.EnsureSession(req.Context(), email)
		if err != nil {
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: ensure session generation failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SessionFailed, "session generation")
			return false
		}
	}
	if r.ctx.SignInRule != nil {
		if err := r.ctx.SignInRule.ConfirmCookie(req.Context(), r.ctx.People, email, subject); err != nil {
			if errors.Is(err, identity.ErrSignInSuperseded) {
				slog.Warn("dispatch: sign-in superseded: another Google account signed in to the address before its cookie", "email", email)
				apirefusal.Write(w, req, apirefusal.V1, apicode.SigninSuperseded, "another Google account signed in to this address meanwhile; start over at /auth/start")
				return false
			}
			if !accesslog.ClosedByClient(w, err) {
				slog.Error("dispatch: read the account the sign-in recorded failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SigninRecordFailed, "record sign-in")
			return false
		}
	}
	if run == "" {
		w.Header().Add("Set-Cookie", auth.IssueSessionCookie(email, generation, r.ctx.SigningKey, !r.ctx.InsecureCookie))
		return true
	}
	session, principal := auth.IssuePrincipalSession(email, generation, run, r.ctx.SigningKey, !r.ctx.InsecureCookie)
	w.Header().Add("Set-Cookie", session)
	w.Header().Add("Set-Cookie", principal)
	return true
}

func (r *router) authLogout(w http.ResponseWriter, req *http.Request) {
	email, ok := r.login(w, req)
	if !ok {
		return
	}
	if r.ctx.Sessions != nil {
		if err := r.ctx.Sessions.RevokeSessions(req.Context(), email); err != nil {
			r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
			if !core.AnswersConflict(req, err) && !accesslog.ClosedByClient(w, err) {
				slog.Warn("dispatch: revoke sessions failed", append([]any{"email", email}, apirefusal.LogFields(err)...)...)
			}
			apirefusal.Write(w, req, apirefusal.V1, apicode.SessionFailed, "revoke session")
			return
		}
	}
	if err := r.ctx.People.End(req.Context(), email); err != nil && !accesslog.ClosedByClient(w, err) {
		slog.Warn("dispatch: forget the sign-in's refresh token failed", apirefusal.LogFields(err)...)
	}
	r.ctx.apiDeps.IdentityCache.ForgetLogin(email)
	w.Header().Add("Set-Cookie", auth.ClearSessionCookie(!r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	core.WriteJSON(w, http.StatusOK, okAnswer{OK: true})
}

type okAnswer struct {
	OK bool `json:"ok"`
}

type whoamiAnswer struct {
	ConversationTreeOff bool     `json:"conversation_tree_off,omitempty"`
	EventHead           string   `json:"event_head"`
	Former              bool     `json:"former,omitempty"`
	Kind                string   `json:"kind"`
	Login               string   `json:"login"`
	Origins             []string `json:"origins,omitempty"`
	PrincipalKey        string   `json:"principal_key,omitempty"`
}

func (r *router) authWhoami(w http.ResponseWriter, req *http.Request) {
	former := r.ctx.hosts.atFormer(req)
	var formerHostOrigins []string
	if former {
		formerHostOrigins = r.ctx.hosts.origins[:1]
	}
	email, signIn, ok := r.pageLogin(w, req, formerHostOrigins)
	if !ok {
		return
	}
	answer := whoamiAnswer{ConversationTreeOff: r.ctx.conversationTreeOff, Former: former, Kind: "user", Login: email, Origins: r.ctx.hosts.origins}
	if signIn {
		principal, verified, err := r.principalOf(req, email)
		if err != nil {
			core.WriteSignInRefusal(w, req, routing.FormOfPath(req), err)
			return
		}
		if verified {
			payload := strconv.Itoa(len(principal.Issuer)) + ":" + principal.Issuer + strconv.Itoa(len(principal.Subject)) + ":" + principal.Subject
			answer.PrincipalKey = r.ctx.SigningKey.SignFor("dispatch browser answer partition v1", payload)
		}
	}
	head, err := r.eventHead(req.Context())
	if err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Warn("dispatch: whoami could not read the event log's head", apirefusal.LogFields(err)...)
		}
		if errors.Is(err, access.ErrEventHeadUnproven) {
			apirefusal.Write(w, req, apirefusal.V1, apicode.EventHeadUnavailable, "no event id is proven final yet; ask again")
			return
		}
		apirefusal.Write(w, req, apirefusal.V1, apicode.EventHeadReadFailed, "the event log's head could not be read")
		return
	}
	answer.EventHead = strconv.FormatInt(head, 10)
	core.WriteJSON(w, http.StatusOK, answer)
}

func (r *router) login(w http.ResponseWriter, req *http.Request) (string, bool) {
	login, err := access.TimeSignIn(r.ctx.Identity, req)
	if err != nil {
		core.ForgetEndedCaller(req.Context(), w.Header(), err)
		core.WriteSignInRefusal(w, req, routing.FormOfPath(req), err)
		return "", false
	}
	accesslog.Note(req.Context(), accesslog.KindUser, login)
	core.HoldSignedInPerson(req.Context(), login)
	return login, true
}

func signInUnconfigured(w http.ResponseWriter, req *http.Request) {
	apirefusal.Write(w, req, apirefusal.V1, apicode.SigninUnconfigured, "Google sign-in is not configured on this server (DISPATCH_SIGNIN_ISSUER, DISPATCH_SIGNIN_CLIENT_ID, DISPATCH_SIGNIN_CLIENT_SECRET, one of DISPATCH_SIGNIN_GROUP or DISPATCH_SIGNIN_DOMAIN)")
}

func (r *router) googleSignInHere(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.ctx.hosts.atFormer(req) {
			r.writeNoRoute(w, req)
			return
		}
		next(w, req)
	}
}

func sanitizeNext(raw string) string {
	if raw == "" || strings.Contains(raw, "\\") || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return "/"
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.IsAbs() || parsed.Host != "" || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return "/"
	}
	path, err := url.PathUnescape(parsed.EscapedPath())
	if err != nil || strings.Contains(path, "\\") || strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return "/"
	}
	return raw
}

func oauthStateCookieFor(value string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name:     oauthStateCookie,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

func writeSignInRefusedPage(w http.ResponseWriter, host, email, next string, reason error) {
	message := "This sign-in does not name a person by email. Sign in again, or with a different account."
	switch {
	case errors.Is(reason, identity.ErrNotMember):
		message = html.EscapeString(email) + " is not in the group that may use Dispatch. Ask an administrator to add you, then sign in again."
	case errors.Is(reason, identity.ErrNotInDomain):
		message = html.EscapeString(email) + " is not in the domain that may use Dispatch. Sign in with your Google Workspace account."
	case errors.Is(reason, identity.ErrEmailNotVerified):
		message = html.EscapeString(email) + ": email not verified. Google has not verified this account's email address, so Dispatch cannot name you by it."
	case errors.Is(reason, identity.ErrNoEmail):
		message = "No email: this sign-in carries no email address Dispatch can name you by. Sign in with your Google Workspace account."
	}
	setPageHeaders(w.Header(), host, "", framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusForbidden)
	fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatch: sign-in refused</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>Sign-in refused</h1>
<p>%s</p>
<p><a href="%s">Sign in with a different account</a></p>
</body></html>
`, message, html.EscapeString("/auth/start?next="+url.QueryEscape(next)))
}
