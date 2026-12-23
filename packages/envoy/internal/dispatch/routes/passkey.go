package routes

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// The __Host- cookie is Secure, host-only and Path=/. Plain HTTP local deployments use
	// the unprefixed name, as the ordinary session cookie does.
	passkeyCeremonyCookie         = "__Host-dispatch_passkey_ceremony"
	passkeyCeremonyCookieInsecure = "dispatch_passkey_ceremony"
	passkeyCeremonyMaxAge         = int(identity.PasskeyCeremonyTimeout / time.Second)
	passkeyCeremonyFormat         = "p1"
	passkeyCeremonyPurpose        = "dispatch passkey ceremony v1"
	// A no-attestation credential is well under this bound, including its credential id.
	maxPasskeyBody      = 64 << 10
	codePasskeyRefused  = "PASSKEY_REFUSED"
	codeCeremonyExpired = "CEREMONY_EXPIRED"
	codePasskeyError    = "PASSKEY_ERROR"
)

var passkeyCeremonies = [...]struct {
	path    routing.Path
	handler func(*router) http.HandlerFunc
}{
	{passkeyRegisterBeginPath, func(r *router) http.HandlerFunc {
		return r.limitPasskeyRequests(r.passkeyBegins, r.passkeyRegisterBegin)
	}},
	{passkeyRegisterFinishPath, func(r *router) http.HandlerFunc {
		return r.limitPasskeyRequests(r.passkeyFinishes, r.passkeyRegisterFinish)
	}},
	{passkeyLoginBeginPath, func(r *router) http.HandlerFunc {
		return r.limitPasskeyRequests(r.passkeyBegins, r.passkeyLoginBegin)
	}},
	{passkeyLoginFinishPath, func(r *router) http.HandlerFunc {
		return r.limitPasskeyRequests(r.passkeyFinishes, r.passkeyLoginFinish)
	}},
}

// mountPasskeys mounts the ceremonies in every deployment. Their own gate serves only a
// CookieIdentity deployment, before the former-address check, origin check and the per-address begin and finish bounds.
func (r *router) mountPasskeys(mux api.RouteMux) {
	for _, ceremony := range passkeyCeremonies {
		ceremony.path.HandleFunc(mux, accesslog.HandlerFunc(ceremony.path.Pattern(), r.passkeyHere(ceremony.handler(r))))
	}
}

// isPasskeyCeremony is the set of writes with their own ordered deployment and origin gates.
// The global cookie-origin guard leaves them to that gate even if they carry a credential.
func isPasskeyCeremony(req *http.Request) bool {
	if req.Method != http.MethodPost {
		return false
	}
	for _, ceremony := range passkeyCeremonies {
		if req.URL.Path == ceremony.path.Pattern() {
			return true
		}
	}
	return false
}

func (r *router) passkeyHere(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		if r.ctx.Passkeys == nil {
			writeCodeError(w, http.StatusServiceUnavailable, "passkey sign-in is not configured on this server", "SIGNIN_UNCONFIGURED")
			return
		}
		if r.ctx.hosts.atFormer(req) {
			writeNoRoute(w, req)
			return
		}
		if !r.sameBrowserOrigin(req) {
			writeAPIRefusal(w, req, apicode.OriginRefused, "invalid request origin")
			return
		}
		next(w, req)
	}
}

// passkeyRegisterBegin reads the link's fragment and answers creation options and its email.
// It spends no link and writes no row: the next request's state is in the signed cookie.
func (r *router) passkeyRegisterBegin(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxPasskeyBody)).Decode(&body); err != nil {
		writeCodeError(w, http.StatusBadRequest, "the body is {\"token\": the link's fragment}", codePasskeyRefused)
		return
	}
	options, ceremony, err := r.ctx.Passkeys.BeginEnrollment(req.Context(), r.ctx.hosts.publicOrigin(req), body.Token)
	if err != nil {
		writePasskeyRefusal(w, err, true)
		return
	}
	if !r.setPasskeyCeremony(w, ceremony) {
		return
	}
	api.WriteJSON(w, http.StatusOK, options)
}

// passkeyRegisterFinish verifies and enrolls the browser's credential and spends its link.
func (r *router) passkeyRegisterFinish(w http.ResponseWriter, req *http.Request) {
	ceremony, ok := r.takePasskeyCeremony(w, req)
	if !ok {
		return
	}
	email, generation, err := r.ctx.Passkeys.FinishEnrollment(req.Context(), r.ctx.hosts.publicOrigin(req), ceremony, http.MaxBytesReader(w, req.Body, maxPasskeyBody))
	if err != nil {
		writePasskeyRefusal(w, err, true)
		return
	}
	r.passkeySignedIn(w, req, email, generation)
}

// passkeyLoginBegin answers discoverable request options naming no email or credential.
func (r *router) passkeyLoginBegin(w http.ResponseWriter, req *http.Request) {
	assertion, ceremony, err := r.ctx.Passkeys.BeginSignIn(r.ctx.hosts.publicOrigin(req))
	if err != nil {
		writePasskeyRefusal(w, err, false)
		return
	}
	if !r.setPasskeyCeremony(w, ceremony) {
		return
	}
	api.WriteJSON(w, http.StatusOK, assertion)
}

func (r *router) passkeyLoginFinish(w http.ResponseWriter, req *http.Request) {
	ceremony, ok := r.takePasskeyCeremony(w, req)
	if !ok {
		return
	}
	email, generation, err := r.ctx.Passkeys.FinishSignIn(req.Context(), r.ctx.hosts.publicOrigin(req), ceremony, http.MaxBytesReader(w, req.Body, maxPasskeyBody))
	if err != nil {
		writePasskeyRefusal(w, err, false)
		return
	}
	r.passkeySignedIn(w, req, email, generation)
}

func (r *router) passkeySignedIn(w http.ResponseWriter, req *http.Request, email string, generation int64) {
	stands, err := r.ctx.Passkeys.SessionStands(req.Context(), email, generation)
	if err != nil {
		slog.Error("dispatch: read the passkey session's confirmation failed", "error", err)
		writeCodeError(w, http.StatusInternalServerError, "read the passkey session's confirmation", codeSessionFailed)
		return
	}
	if !stands {
		writeCodeError(w, http.StatusConflict, "the passkey sign-in ended meanwhile; start again", "SIGNIN_SUPERSEDED")
		return
	}
	w.Header().Add("Set-Cookie", auth.IssueSessionCookie(email, generation, r.ctx.SigningKey, !r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	api.WriteJSON(w, http.StatusOK, map[string]string{"login": email})
}

func (r *router) setPasskeyCeremony(w http.ResponseWriter, ceremony identity.PasskeyCeremony) bool {
	value, err := signPasskeyCeremony(r.ctx.SigningKey, ceremony)
	if err != nil {
		slog.Error("dispatch: the passkey ceremony could not be signed", "error", err)
		writeCodeError(w, http.StatusInternalServerError, "the passkey ceremony could not be started", codePasskeyError)
		return false
	}
	http.SetCookie(w, passkeyCeremonyCookieFor(value, passkeyCeremonyMaxAge, !r.ctx.InsecureCookie))
	return true
}

// takePasskeyCeremony clears the cookie before reading it. The database's used-challenge row
// also makes a copied cookie single-use across browsers and processes.
func (r *router) takePasskeyCeremony(w http.ResponseWriter, req *http.Request) (identity.PasskeyCeremony, bool) {
	http.SetCookie(w, passkeyCeremonyCookieFor("", -1, !r.ctx.InsecureCookie))
	cookie, err := req.Cookie(passkeyCeremonyCookieName(!r.ctx.InsecureCookie))
	if err != nil {
		writePasskeyRefusal(w, identity.ErrPasskeyCeremonyExpired, false)
		return identity.PasskeyCeremony{}, false
	}
	ceremony, ok := verifyPasskeyCeremony(r.ctx.SigningKey, cookie.Value, r.now())
	if !ok {
		writePasskeyRefusal(w, identity.ErrPasskeyCeremonyExpired, false)
		return identity.PasskeyCeremony{}, false
	}
	return ceremony, true
}

func passkeyCeremonyCookieName(secure bool) string {
	if secure {
		return passkeyCeremonyCookie
	}
	return passkeyCeremonyCookieInsecure
}

func passkeyCeremonyCookieFor(value string, maxAge int, secure bool) *http.Cookie {
	return &http.Cookie{
		Name: passkeyCeremonyCookieName(secure), Value: value, Path: "/",
		HttpOnly: true, Secure: secure, SameSite: http.SameSiteStrictMode, MaxAge: maxAge,
	}
}

// signPasskeyCeremony retains the versioned JSON cookie format under a purpose-specific key.
func signPasskeyCeremony(keys auth.SigningKeys, ceremony identity.PasskeyCeremony) (string, error) {
	return signValue(keys, passkeyCeremonyFormat, passkeyCeremonyPurpose, ceremony)
}

func verifyPasskeyCeremony(keys auth.SigningKeys, value string, now time.Time) (identity.PasskeyCeremony, bool) {
	var ceremony identity.PasskeyCeremony
	if !openValue(keys, passkeyCeremonyFormat, passkeyCeremonyPurpose, value, &ceremony) || ceremony.Session.Challenge == "" || ceremony.Expired(now) {
		return identity.PasskeyCeremony{}, false
	}
	return ceremony, true
}

// passkeyRefusals keeps each link, credential and verification refusal's code and status.
// ErrNotInvited has a different code at enrollment and sign-in, handled below.
var passkeyRefusals = []struct {
	match  error
	code   string
	status int
}{
	{store.ErrInvitationUnknown, "INVITATION_UNKNOWN", http.StatusNotFound},
	{store.ErrInvitationUsed, "INVITATION_USED", http.StatusGone},
	{store.ErrInvitationExpired, "INVITATION_EXPIRED", http.StatusGone},
	{store.ErrEnrollmentSuperseded, codeCeremonyExpired, http.StatusBadRequest},
	{identity.ErrWorkspaceAddress, "WORKSPACE_ADDRESS", http.StatusForbidden},
	{identity.ErrInvitationsUnreadable, apicode.MembershipUnreadable.V1Name(), apicode.MembershipUnreadable.V1Status()},
	{identity.ErrPasskeyMemberOwns, "PASSKEY_MEMBER_OWNS", http.StatusConflict},
	{store.ErrPasskeyUnknown, "PASSKEY_UNKNOWN", http.StatusUnauthorized},
	{store.ErrPasskeySignCount, "PASSKEY_SIGN_COUNT", http.StatusUnauthorized},
	{identity.ErrPasskeyCeremonyExpired, codeCeremonyExpired, http.StatusBadRequest},
	{store.ErrPasskeyCeremonyUsed, codeCeremonyExpired, http.StatusBadRequest},
	{identity.ErrPasskeyRefused, codePasskeyRefused, http.StatusBadRequest},
}

func writePasskeyRefusal(w http.ResponseWriter, err error, enrollment bool) {
	if errors.Is(err, identity.ErrNotInvited) {
		code := "NOT_LISTED"
		if enrollment {
			code = "INVITATION_NOT_LISTED"
		}
		writeCodeError(w, http.StatusForbidden, identity.ErrNotInvited.Error(), code)
		return
	}
	for _, refusal := range passkeyRefusals {
		if errors.Is(err, refusal.match) {
			writeCodeError(w, refusal.status, refusal.match.Error(), refusal.code)
			return
		}
	}
	slog.Error("dispatch: a passkey ceremony failed", "error", err)
	writeCodeError(w, http.StatusInternalServerError, "the passkey ceremony could not be completed", codePasskeyError)
}
