package oidctest

import (
	"bytes"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/clock"
)

func (i *Issuer) handleToken(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	i.mu.Lock()
	flow := i.codeFlow
	if flow == nil {
		i.mu.Unlock()
		http.Error(w, "code flow not enabled", http.StatusNotFound)
		return
	}
	flow.tokenRequests = append(flow.tokenRequests, clientAuthentication(r))
	c, delay := flow.tokenClock, flow.tokenDelay
	person := flow.refreshPerson(r.PostForm)
	personDelay := flow.refreshDelays[person]
	i.mu.Unlock()
	if !wait(r, c, delay) || !wait(r, clock.Real(), personDelay) {
		return
	}
	i.mu.Lock()
	if failure := flow.token; failure.status != 0 || failure.drop {
		if r.PostForm.Get("grant_type") == "refresh_token" {
			flow.refreshes++
		}
		i.mu.Unlock()
		switch {
		case failure.drop:
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
				}
			}
		case failure.cut != cutNone:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Length", "200")
			w.WriteHeader(failure.status)
			_, _ = w.Write([]byte(`{"access_t`))
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			if failure.stalled != nil {
				select {
				case failure.stalled <- struct{}{}:
				default:
				}
			}
			breakOff(w, r, failure.cut)
		case failure.code == "":
			http.Error(w, http.StatusText(failure.status), failure.status)
		default:
			tokenError(w, failure.status, failure.code)
		}
		return
	}
	if status := flow.refreshFailures[person]; status != 0 {
		flow.refreshes++
		i.mu.Unlock()
		http.Error(w, http.StatusText(status), status)
		return
	}
	bodyClock, bodyDelay := flow.tokenBodyClock, flow.tokenBodyDelay
	body, status, message := func() (map[string]any, int, string) {
		defer i.mu.Unlock()
		return i.tokenGrant(flow, r)
	}()
	switch status {
	case http.StatusOK:
		writeTokenGrant(w, r, body, bodyClock, bodyDelay)
	case http.StatusInternalServerError:
		http.Error(w, message, status)
	default:
		tokenError(w, status, message)
	}
}

func (i *Issuer) tokenGrant(flow *codeFlow, r *http.Request) (map[string]any, int, string) {
	clientID, clientSecret, basic, err := basicCredentials(r)
	if err != nil {
		return nil, http.StatusUnauthorized, "invalid_client"
	}
	if !basic {
		clientID, clientSecret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	client, served := flow.clients[clientID]
	if !served || clientSecret != client.clientSecret {
		return nil, http.StatusUnauthorized, "invalid_client"
	}
	var (
		claims  map[string]any
		refresh string
	)
	switch r.PostForm.Get("grant_type") {
	case "authorization_code":
		grant, ok := flow.codes[r.PostForm.Get("code")]
		delete(flow.codes, r.PostForm.Get("code"))
		if !ok || grant.clientID != clientID || grant.redirectURI != r.PostForm.Get("redirect_uri") {
			return nil, http.StatusBadRequest, "invalid_grant"
		}
		verifier := r.PostForm.Get("code_verifier")
		if grant.challenge != "" && (verifier == "" || oauth2.S256ChallengeFromVerifier(verifier) != grant.challenge) {
			return nil, http.StatusBadRequest, "invalid_grant"
		}
		claims = maps.Clone(grant.claims)
		if grant.nonce != "" {
			claims["nonce"] = grant.nonce
		}
		if !flow.omitRefresh {
			refresh = randomValue()
			flow.grants[refresh] = &refreshGrant{clientID: clientID, claims: maps.Clone(grant.claims), email: emailOf(grant.claims)}
		}
	case "refresh_token":
		flow.refreshes++
		grant, ok := flow.grants[r.PostForm.Get("refresh_token")]
		if !ok || grant.revoked || grant.clientID != clientID {
			return nil, http.StatusBadRequest, "invalid_grant"
		}
		claims = maps.Clone(grant.claims)
	case deviceCodeGrantType:
		code := r.PostForm.Get("device_code")
		grant, waiting := flow.deviceCodes[code]
		switch {
		case !waiting || grant.clientID != clientID:
			return nil, http.StatusBadRequest, "invalid_grant"
		case !i.clock.Now().Before(grant.expires):
			delete(flow.deviceCodes, code)
			return nil, http.StatusBadRequest, "expired_token"
		case grant.claims == nil:
			return nil, http.StatusBadRequest, "authorization_pending"
		}
		delete(flow.deviceCodes, code)
		claims = maps.Clone(grant.claims)
		if !flow.omitRefresh {
			refresh = randomValue()
			flow.grants[refresh] = &refreshGrant{clientID: clientID, claims: maps.Clone(grant.claims), email: emailOf(grant.claims)}
		}
	default:
		return nil, http.StatusBadRequest, "unsupported_grant_type"
	}
	now := i.clock.Now()
	claims["iss"] = i.issuerClaim
	claims["aud"] = clientID
	claims["iat"] = now.Add(-time.Minute).Unix()
	claims["exp"] = now.Add(time.Hour).Unix()
	if flow.spoil != nil {
		flow.spoil(claims)
	}
	idToken, err := sign(client.key, claims)
	if err != nil {
		return nil, http.StatusInternalServerError, err.Error()
	}
	body := map[string]any{
		"access_token": randomValue(),
		"id_token":     idToken,
		"token_type":   "Bearer",
		"expires_in":   3600,
	}
	if refresh != "" {
		body["refresh_token"] = refresh
	}
	return body, http.StatusOK, ""
}

// refreshPerson is the address, lowercased (personKey), of the sign-in the refresh token form
// names was issued to: empty for a form that is no refresh, names a token the issuer never issued,
// or one issued to a sign-in with no email, so no person's delay or failure applies to it. The
// caller holds i.mu.
func (f *codeFlow) refreshPerson(form url.Values) string {
	if form.Get("grant_type") != "refresh_token" {
		return ""
	}
	grant, ok := f.grants[form.Get("refresh_token")]
	if !ok || grant.email == "" {
		return ""
	}
	return personKey(grant.email)
}

// emailOf is the email claims sign a person in as, empty when they carry none.
func emailOf(claims map[string]any) string {
	email, _ := claims["email"].(string)
	return email
}

// writeTokenGrant writes a granted answer. With a delay (SlowTokenBodyOn) it sends the headers,
// with the whole body's Content-Length, and the first half of the body, then waits delay on c, or
// until the client hangs up, before it sends the rest.
func writeTokenGrant(w http.ResponseWriter, r *http.Request, body map[string]any, c clock.Clock, delay time.Duration) {
	w.Header().Set("Content-Type", "application/json")
	if delay <= 0 {
		_ = json.NewEncoder(w).Encode(body)
		return
	}
	var encoded bytes.Buffer
	_ = json.NewEncoder(&encoded).Encode(body)
	payload := encoded.Bytes()
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	w.WriteHeader(http.StatusOK)
	first := len(payload) / 2
	if _, err := w.Write(payload[:first]); err != nil {
		return
	}
	if http.NewResponseController(w).Flush() != nil || !wait(r, c, delay) {
		return
	}
	_, _ = w.Write(payload[first:])
}

func clientAuthentication(r *http.Request) string {
	if _, _, basic := r.BasicAuth(); basic {
		return "client_secret_basic"
	}
	if r.PostForm.Has("client_secret") {
		return "client_secret_post"
	}
	return "none"
}

func basicCredentials(r *http.Request) (clientID, clientSecret string, basic bool, err error) {
	rawID, rawSecret, basic := r.BasicAuth()
	if !basic {
		return "", "", false, nil
	}
	if clientID, err = url.QueryUnescape(rawID); err != nil {
		return "", "", true, err
	}
	if clientSecret, err = url.QueryUnescape(rawSecret); err != nil {
		return "", "", true, err
	}
	return clientID, clientSecret, true, nil
}

func (i *Issuer) handleRevoke(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	i.mu.Lock()
	flow := i.codeFlow
	if flow == nil {
		i.mu.Unlock()
		http.Error(w, "code flow not enabled", http.StatusNotFound)
		return
	}
	clientID, clientSecret, basic, err := basicCredentials(r)
	client, served := flow.clients[clientID]
	if err != nil || !basic || !served || clientSecret != client.clientSecret {
		i.mu.Unlock()
		tokenError(w, http.StatusUnauthorized, "invalid_client")
		return
	}
	token := r.PostForm.Get("token")
	if token == "" {
		i.mu.Unlock()
		tokenError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	flow.revocation.requests = append(flow.revocation.requests, token)
	status, code, redirect, delay := flow.revocation.status, flow.revocation.code, flow.revocation.redirect, flow.revocation.delay
	i.mu.Unlock()
	if !wait(r, clock.Real(), delay) {
		return
	}
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusTemporaryRedirect)
		return
	}
	if status != 0 {
		if code == "" {
			http.Error(w, http.StatusText(status), status)
		} else {
			tokenError(w, status, code)
		}
		return
	}
	i.mu.Lock()
	if grant, ok := flow.grants[token]; ok && grant.clientID == clientID {
		grant.revoked = true
	}
	i.mu.Unlock()
	w.WriteHeader(http.StatusOK)
}

func breakOff(w http.ResponseWriter, r *http.Request, how cutAnswer) {
	switch how {
	case cutReset:
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				if tcp, ok := conn.(*net.TCPConn); ok {
					_ = tcp.SetLinger(0)
				}
				_ = conn.Close()
				return
			}
		}
	case cutStall:
		<-r.Context().Done()
		return
	}
	panic(http.ErrAbortHandler)
}
