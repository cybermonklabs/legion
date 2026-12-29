package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strings"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/dispatch/brokertokens"
)

const (
	stubBrokerSettings    = "GET /v1/settings"
	stubBrokerTrade       = "POST /v1/oauth/token"
	stubBrokerEnroll      = "POST /v1/enrollments"
	stubBrokerRenew       = "POST /v1/enrollments/{id}/renew"
	stubBrokerRequest     = "POST /v1/requests"
	stubBrokerRelease     = "POST /v1/grants/{id}/values"
	stubBrokerAudience    = "loadgen-stub-broker"
	stubBrokerLease       = 15 * time.Minute
	stubBrokerAccessLife  = 15 * time.Minute
	stubBrokerProofSkew   = time.Minute
	stubBrokerPlaceholder = "agent-secrets-placeholder-"
)

// Each id carries what a later call needs of the session or the grant it names, since cluster.sh
// restarts the stand-in before each replay while the copy's Dispatch keeps the session it holds.
const (
	stubBrokerCredentialID = "credential-"
	stubBrokerEnrollmentID = "enrollment-"
	stubBrokerGrantID      = "grant-"
)

var stubBrokerSessionRoutes = map[string]func(s *stubBroker, r *http.Request) (int, any){
	stubBrokerSettings: func(*stubBroker, *http.Request) (int, any) {
		return http.StatusOK, map[string]string{"google_exchange_audience": stubBrokerAudience}
	},
	stubBrokerTrade:   (*stubBroker).trade,
	stubBrokerEnroll:  (*stubBroker).enroll,
	stubBrokerRenew:   (*stubBroker).renew,
	stubBrokerRequest: (*stubBroker).request,
	stubBrokerRelease: (*stubBroker).release,
}

func stubBrokerCallURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	return scheme + "://" + r.Host + r.URL.EscapedPath()
}

func stubBrokerOAuthError(code, why string) (int, any) {
	return http.StatusBadRequest, map[string]string{"error": code, "error_description": why}
}

func (s *stubBroker) trade(r *http.Request) (int, any) {
	r.Body = io.NopCloser(io.LimitReader(r.Body, stubBrokerRequestLimit))
	thumbprint, err := stubBrokerDPoP(r.Header.Get("DPoP"), stubBrokerCallURL(r))
	if err != nil {
		return stubBrokerOAuthError("invalid_dpop_proof", err.Error())
	}
	if err := r.ParseForm(); err != nil || r.PostForm.Get("subject_token_type") != oauthwire.SubjectTokenTypeGoogle || r.PostForm.Get(oauthwire.FormSession) == "" {
		return stubBrokerOAuthError("invalid_request", "the trade names no Google identity token or no session")
	}
	if err := stubBrokerWriterToken(r.PostForm.Get("subject_token")); err != nil {
		return stubBrokerOAuthError("invalid_grant", err.Error())
	}
	return http.StatusOK, map[string]any{
		"access_token": s.mac("access " + thumbprint), "token_type": "DPoP", "expires_in": int(stubBrokerAccessLife.Seconds()),
		"credential_id": stubBrokerCredentialID + thumbprint, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
	}
}

func stubBrokerDPoP(compact, target string) (string, error) {
	signed, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil || len(signed.Signatures) != 1 || signed.Signatures[0].Protected.JSONWebKey == nil {
		return "", errors.New("no DPoP proof with an embedded key")
	}
	jwk := signed.Signatures[0].Protected.JSONWebKey
	payload, err := signed.Verify(jwk)
	if err != nil {
		return "", errors.New("the DPoP proof does not verify under its own key")
	}
	var claims struct {
		Method string `json:"htm"`
		URL    string `json:"htu"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Method != http.MethodPost || claims.URL != target {
		return "", errors.New("the DPoP proof is not for POST " + target)
	}
	key, ok := jwk.Key.(*ecdsa.PublicKey)
	if !ok {
		return "", errors.New("the DPoP proof's key is no EC key")
	}
	return proof.Thumbprint(key)
}

func stubBrokerWriterToken(compact string) error {
	signed, err := jose.ParseSigned(compact, []jose.SignatureAlgorithm{jose.RS256})
	if err != nil {
		return errors.New("the subject token is no Google identity token")
	}
	// The key is loadgen stub-identity's, which this process does not hold.
	var claims struct {
		Audience string `json:"aud"`
		Email    string `json:"email"`
	}
	if json.Unmarshal(signed.UnsafePayloadWithoutVerification(), &claims) != nil || claims.Audience != stubBrokerAudience {
		return errors.New("the identity token is for another audience")
	}
	if claims.Email != brokertokens.Account {
		return errors.New("no entry lists the Google account " + claims.Email)
	}
	return nil
}

func (s *stubBroker) session(r *http.Request) (string, bool) {
	verifier := proof.Verifier{
		Skew:   stubBrokerProofSkew,
		Replay: func(context.Context, string, time.Time) (bool, error) { return true, nil },
		Lookup: func(_ context.Context, id string) (proof.Enrollment, bool, error) {
			thumbprint, ok := strings.CutPrefix(id, stubBrokerEnrollmentID)
			return proof.Enrollment{Thumbprint: thumbprint}, ok, nil
		},
		LookupLauncher: func(_ context.Context, id string) (string, bool, error) {
			thumbprint, ok := strings.CutPrefix(id, stubBrokerCredentialID)
			return thumbprint, ok, nil
		},
	}
	subject, err := verifier.Verify(r.Context(), r.Header.Get("Proof"), r.Method, stubBrokerCallURL(r), time.Now())
	if err != nil {
		return "", false
	}
	if (r.Method+" "+r.URL.Path == stubBrokerEnroll) != (subject.LauncherID != "") {
		return "", false
	}
	return subject.Thumbprint, true
}

func stubBrokerProofInvalid() (int, any) {
	return http.StatusUnauthorized, stubBrokerRefusal{Code: "PROOF_INVALID", Error: "proof invalid"}
}

func stubBrokerInvalid(why string) (int, any) {
	return http.StatusBadRequest, stubBrokerRefusal{Code: "INVALID_REQUEST", Error: why}
}

func (s *stubBroker) enroll(r *http.Request) (int, any) {
	if _, ok := s.session(r); !ok {
		return stubBrokerProofInvalid()
	}
	var body struct {
		Kind       string `json:"kind"`
		RuntimeID  string `json:"runtime_id"`
		Thumbprint string `json:"thumbprint"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, stubBrokerRequestLimit)).Decode(&body) != nil || body.Kind != "session" || body.RuntimeID == "" || body.Thumbprint == "" {
		return stubBrokerInvalid("a session enrollment names its runtime and its key")
	}
	return http.StatusCreated, map[string]any{"enrollment_id": stubBrokerEnrollmentID + body.Thumbprint, "lease_expires_at": time.Now().Add(stubBrokerLease)}
}

func (s *stubBroker) renew(r *http.Request) (int, any) {
	if _, ok := s.session(r); !ok {
		return stubBrokerProofInvalid()
	}
	return http.StatusOK, map[string]any{"lease_expires_at": time.Now().Add(stubBrokerLease)}
}

func (s *stubBroker) request(r *http.Request) (int, any) {
	thumbprint, ok := s.session(r)
	if !ok {
		return stubBrokerProofInvalid()
	}
	var body struct {
		Request string `json:"request"`
	}
	if json.NewDecoder(io.LimitReader(r.Body, stubBrokerRequestLimit)).Decode(&body) != nil {
		return stubBrokerInvalid("the body is no request")
	}
	object, err := record.VerifyRequestObject(body.Request, strings.TrimSuffix(stubBrokerCallURL(r), r.URL.EscapedPath()), stubBrokerProofSkew, time.Now())
	if err != nil || object.Thumbprint != thumbprint || len(object.Details) != 1 {
		return stubBrokerInvalid("the request object is not the session's, or asks for other than one profile")
	}
	profile := object.Details[0].Identifier
	id := "request-" + profile
	if !slices.Contains(brokertokens.Profiles, profile) {
		return http.StatusOK, map[string]string{"request_id": id, "state": "denied", "detail": profile + ": the stand-in serves the merge bot's profiles alone"}
	}
	return http.StatusOK, map[string]string{"request_id": id, "state": "granted", "grant_id": stubBrokerGrantID + profile}
}

func (s *stubBroker) release(r *http.Request) (int, any) {
	if _, ok := s.session(r); !ok {
		return stubBrokerProofInvalid()
	}
	profile, ok := strings.CutPrefix(r.PathValue("id"), stubBrokerGrantID)
	if !ok || !slices.Contains(brokertokens.Profiles, profile) {
		return http.StatusNotFound, stubBrokerRefusal{Code: "NOT_FOUND", Error: "no such grant"}
	}
	placeholder := s.placeholder(profile)
	return http.StatusOK, map[string]any{
		"values": map[string]string{}, "expires_at": nil,
		"airlock": map[string]any{"proxy_password": placeholder, "names": map[string]any{profile: map[string]string{"value": placeholder}}},
	}
}

func (s *stubBroker) mac(text string) string {
	mac := hmac.New(sha256.New, []byte(s.token))
	_, _ = mac.Write([]byte(text))
	return hex.EncodeToString(mac.Sum(nil))
}

func (s *stubBroker) placeholder(profile string) string {
	return stubBrokerPlaceholder + s.mac("placeholder "+profile)
}

func (s *stubBroker) proxy(w http.ResponseWriter, r *http.Request) {
	_, password, _ := (&http.Request{Header: http.Header{"Authorization": r.Header["Proxy-Authorization"]}}).BasicAuth()
	granted := slices.ContainsFunc(brokertokens.Profiles, func(profile string) bool {
		return hmac.Equal([]byte(password), []byte(s.placeholder(profile)))
	})
	switch {
	case r.Method == http.MethodConnect || !granted:
		w.Header().Set("Proxy-Authenticate", `Basic realm="airlock"`)
		http.Error(w, "the stand-in's proxy takes an absolute-form request with a released placeholder, and no CONNECT", http.StatusProxyAuthRequired)
	case s.github == nil || r.URL.Scheme != s.github.Scheme || r.URL.Host != s.github.Host:
		http.Error(w, "the stand-in's proxy carries requests to the GitHub fake alone (-github-fake)", http.StatusForbidden)
	default:
		(&httputil.ReverseProxy{Rewrite: func(*httputil.ProxyRequest) {}}).ServeHTTP(w, r)
	}
}

func stubBrokerGitHub(raw string) (*url.URL, error) {
	if raw == "" {
		return nil, nil
	}
	at, err := url.Parse(raw)
	if err != nil || at.Scheme != "http" || at.Host == "" {
		return nil, errors.New("-github-fake " + raw + " is no absolute http URL")
	}
	return at, nil
}
