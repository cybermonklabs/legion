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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	passkeyCeremonyCookie         = "__Host-dispatch_passkey_ceremony"
	passkeyCeremonyCookieInsecure = "dispatch_passkey_ceremony"
	passkeyCeremonyMaxAge         = int(identity.PasskeyCeremonyTimeout / time.Second)
	passkeyCeremonyFormat         = "p1"
	passkeyCeremonyPurpose        = "dispatch passkey ceremony v1"
	maxPasskeyBody                = 64 << 10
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

func (r *router) mountPasskeys(mux api.RouteMux, shares *accesslog.Shares) {
	for _, ceremony := range passkeyCeremonies {
		ceremony.path.HandleFunc(mux, accesslog.HandlerFunc(ceremony.path.Pattern(), r.passkeyHere(ceremony.handler(r)), shares))
	}
}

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
			apirefusal.Write(w, req, apirefusal.V1, apicode.SigninUnconfigured, "passkey sign-in is not configured on this server")
			return
		}
		if r.ctx.hosts.atFormer(req) {
			r.writeNoRoute(w, req)
			return
		}
		if !r.sameBrowserOrigin(req) {
			apirefusal.Write(w, req, routeRefusalForm(req), apicode.OriginRefused, "invalid request origin")
			return
		}
		next(w, req)
	}
}

func (r *router) passkeyRegisterBegin(w http.ResponseWriter, req *http.Request) {
	var body struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, req.Body, maxPasskeyBody)).Decode(&body); err != nil {
		apirefusal.Write(w, req, apirefusal.V1, apicode.PasskeyRefused, "the body is {\"token\": the link's fragment}")
		return
	}
	options, ceremony, err := r.ctx.Passkeys.BeginEnrollment(req.Context(), r.ctx.hosts.publicOrigin(req), body.Token)
	if err != nil {
		writePasskeyRefusal(w, req, err, true)
		return
	}
	if !r.setPasskeyCeremony(w, req, ceremony) {
		return
	}
	core.WriteJSON(w, http.StatusOK, options)
}

func (r *router) passkeyRegisterFinish(w http.ResponseWriter, req *http.Request) {
	ceremony, ok := r.takePasskeyCeremony(w, req)
	if !ok {
		return
	}
	email, generation, err := r.ctx.Passkeys.FinishEnrollment(req.Context(), r.ctx.hosts.publicOrigin(req), ceremony, http.MaxBytesReader(w, req.Body, maxPasskeyBody))
	if err != nil {
		writePasskeyRefusal(w, req, err, true)
		return
	}
	r.passkeySignedIn(w, req, email, generation)
}

func (r *router) passkeyLoginBegin(w http.ResponseWriter, req *http.Request) {
	assertion, ceremony, err := r.ctx.Passkeys.BeginSignIn(r.ctx.hosts.publicOrigin(req))
	if err != nil {
		writePasskeyRefusal(w, req, err, false)
		return
	}
	if !r.setPasskeyCeremony(w, req, ceremony) {
		return
	}
	core.WriteJSON(w, http.StatusOK, assertion)
}

func (r *router) passkeyLoginFinish(w http.ResponseWriter, req *http.Request) {
	ceremony, ok := r.takePasskeyCeremony(w, req)
	if !ok {
		return
	}
	email, generation, err := r.ctx.Passkeys.FinishSignIn(req.Context(), r.ctx.hosts.publicOrigin(req), ceremony, http.MaxBytesReader(w, req.Body, maxPasskeyBody))
	if err != nil {
		writePasskeyRefusal(w, req, err, false)
		return
	}
	r.passkeySignedIn(w, req, email, generation)
}

func (r *router) passkeySignedIn(w http.ResponseWriter, req *http.Request, email string, generation int64) {
	stands, err := r.ctx.Passkeys.SessionStands(req.Context(), email, generation)
	if err != nil {
		slog.Error("dispatch: read the passkey session's confirmation failed", "error", err)
		apirefusal.Write(w, req, apirefusal.V1, apicode.SessionFailed, "read the passkey session's confirmation")
		return
	}
	if !stands {
		apirefusal.Write(w, req, apirefusal.V1, apicode.SigninSuperseded, "the passkey sign-in ended meanwhile; start again")
		return
	}
	w.Header().Add("Set-Cookie", auth.IssuePasskeySessionCookie(email, generation, r.ctx.SigningKey, !r.ctx.InsecureCookie))
	w.Header().Add("Set-Cookie", auth.ClearPrincipalCookie(!r.ctx.InsecureCookie))
	accesslog.Note(req.Context(), accesslog.KindUser, email)
	core.WriteJSON(w, http.StatusOK, map[string]string{"login": email})
}

func (r *router) setPasskeyCeremony(w http.ResponseWriter, req *http.Request, ceremony identity.PasskeyCeremony) bool {
	value, err := signPasskeyCeremony(r.ctx.SigningKey, ceremony)
	if err != nil {
		slog.Error("dispatch: the passkey ceremony could not be signed", "error", err)
		apirefusal.Write(w, req, apirefusal.V1, apicode.PasskeyError, "the passkey ceremony could not be started")
		return false
	}
	http.SetCookie(w, passkeyCeremonyCookieFor(value, passkeyCeremonyMaxAge, !r.ctx.InsecureCookie))
	return true
}

func (r *router) takePasskeyCeremony(w http.ResponseWriter, req *http.Request) (identity.PasskeyCeremony, bool) {
	http.SetCookie(w, passkeyCeremonyCookieFor("", -1, !r.ctx.InsecureCookie))
	cookie, err := req.Cookie(passkeyCeremonyCookieName(!r.ctx.InsecureCookie))
	if err != nil {
		writePasskeyRefusal(w, req, identity.ErrPasskeyCeremonyExpired, false)
		return identity.PasskeyCeremony{}, false
	}
	ceremony, ok := verifyPasskeyCeremony(r.ctx.SigningKey, cookie.Value, r.now())
	if !ok {
		writePasskeyRefusal(w, req, identity.ErrPasskeyCeremonyExpired, false)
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

var passkeyRefusals = []struct {
	match error
	code  apicode.Code
}{
	{store.ErrInvitationUnknown, apicode.InvitationUnknown},
	{store.ErrInvitationUsed, apicode.InvitationUsed},
	{store.ErrInvitationExpired, apicode.InvitationExpired},
	{store.ErrInvitationWithdrawn, apicode.InvitationNotListed},
	{store.ErrEnrollmentSuperseded, apicode.PasskeyCeremonyExpired},
	{identity.ErrWorkspaceAddress, apicode.WorkspaceAddress},
	{identity.ErrInvitationsUnreadable, apicode.MembershipUnreadable},
	{identity.ErrPasskeyMemberOwns, apicode.PasskeyMemberOwns},
	{identity.ErrPasskeyFullMember, apicode.PasskeyRestrictedMemberUnavailable},
	{store.ErrPasskeyUnknown, apicode.PasskeyUnknown},
	{store.ErrPasskeySignCount, apicode.PasskeySignCount},
	{identity.ErrPasskeyCeremonyExpired, apicode.PasskeyCeremonyExpired},
	{store.ErrPasskeyCeremonyUsed, apicode.PasskeyCeremonyExpired},
	{identity.ErrPasskeyRefused, apicode.PasskeyRefused},
}

func writePasskeyRefusal(w http.ResponseWriter, req *http.Request, err error, enrollment bool) {
	if errors.Is(err, identity.ErrNotInvited) {
		code := apicode.NotListed
		if enrollment {
			code = apicode.InvitationNotListed
		}
		apirefusal.Write(w, req, apirefusal.V1, code, identity.ErrNotInvited.Error())
		return
	}
	for _, refusal := range passkeyRefusals {
		if errors.Is(err, refusal.match) {
			apirefusal.Write(w, req, apirefusal.V1, refusal.code, refusal.match.Error())
			return
		}
	}
	slog.Error("dispatch: a passkey ceremony failed", "error", err)
	apirefusal.Write(w, req, apirefusal.V1, apicode.PasskeyError, "the passkey ceremony could not be completed")
}
