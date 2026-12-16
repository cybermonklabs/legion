package tokens

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/budget"
)

// answerLimit is more than any answer these calls read: a page of 100 installations, or a token
// naming the 500 repositories a delegation may name.
const answerLimit = 8 << 20

// AppJWT is the App's JSON Web Token, as GitHub takes one: RS256, issued a minute in the past for
// clock drift, expiring nine minutes on, inside GitHub's ten.
func (t *Tokens) AppJWT() (string, error) {
	now := t.now()
	return jwt.Signed(t.signer).Claims(jwt.Claims{
		Issuer:   t.appID,
		IssuedAt: jwt.NewNumericDate(now.Add(-time.Minute)),
		Expiry:   jwt.NewNumericDate(now.Add(9 * time.Minute)),
	}).Serialize()
}

// call sends one request to GitHub with bearer as its credential (the App's JWT where bearer is
// ""), records its receipt under route, and decodes an answer of status want into v. A URL target
// must be on the API's own host, which a listing's next page is.
func (t *Tokens) call(ctx context.Context, method, target, route string, installation int64, bearer string, body any, want int, v any) (http.Header, error) {
	address, err := t.api.Parse(t.api.Path + target)
	if strings.HasPrefix(target, "https://") || strings.HasPrefix(target, "http://") {
		address, err = url.Parse(target)
	}
	if err != nil || address.Scheme != t.api.Scheme || address.Host != t.api.Host {
		return nil, fmt.Errorf("tokens: %s %s: a target off the API's host", method, route)
	}
	jwtPaid := bearer == ""
	if jwtPaid {
		if bearer, err = t.AppJWT(); err != nil {
			return nil, fmt.Errorf("tokens: sign the App's JWT: %w", err)
		}
	}
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, address.String(), reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+bearer)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	began := time.Now()
	resp, err := t.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("tokens: %s %s: %w", method, route, err)
	}
	defer resp.Body.Close()
	if t.budget != nil {
		resource, reset, used, remaining, limit, _ := budget.ReceiptOf(resp.Header)
		t.budget.Upstream(budget.Receipt{
			Installation: installation, Resource: resource, Reset: reset, Used: used, Remaining: remaining, Limit: limit,
			Status: resp.StatusCode, JWT: jwtPaid, Source: gatewaywire.SourceGitHub,
			CallerKind: "gateway", Caller: "gateway", Route: route, Method: method, Duration: time.Since(began),
		})
	}
	// GitHub's error text is never quoted: an upstream that is not GitHub could fill it with what
	// the request carried.
	if resp.StatusCode != want {
		return nil, fmt.Errorf("tokens: %s %s answered %d, want %d", method, route, resp.StatusCode, want)
	}
	if v == nil {
		return resp.Header, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, answerLimit+1))
	if err != nil {
		return nil, fmt.Errorf("tokens: %s %s: read the answer: %w", method, route, err)
	}
	if len(raw) > answerLimit {
		return nil, fmt.Errorf("tokens: %s %s: an answer over %d bytes", method, route, answerLimit)
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return nil, fmt.Errorf("tokens: %s %s: the answer does not decode", method, route)
	}
	return resp.Header, nil
}

// mintAnswer is GitHub's answer to a token request.
type mintAnswer struct {
	Token               string            `json:"token"`
	ExpiresAt           time.Time         `json:"expires_at"`
	Permissions         map[string]string `json:"permissions"`
	RepositorySelection string            `json:"repository_selection"`
	Repositories        []struct {
		Name string `json:"name"`
	} `json:"repositories"`
}

// mintBody is GitHub's access_tokens body; nil asks for the installation's whole token.
type mintBody struct {
	Repositories []string          `json:"repositories,omitempty"`
	Permissions  map[string]string `json:"permissions"`
}

// mint asks GitHub for a token of installation.
func (t *Tokens) mint(ctx context.Context, installation int64, body *mintBody) (mintAnswer, error) {
	var answer mintAnswer
	var payload any
	if body != nil {
		payload = body
	}
	_, err := t.call(ctx, http.MethodPost, fmt.Sprintf("/app/installations/%d/access_tokens", installation),
		"/app/installations/{installation_id}/access_tokens", installation, "", payload, http.StatusCreated, &answer)
	if err != nil {
		return mintAnswer{}, err
	}
	if answer.Token == "" || answer.ExpiresAt.IsZero() {
		return mintAnswer{}, fmt.Errorf("tokens: installation %d: GitHub's token answer names no token or no expiry", installation)
	}
	return answer, nil
}

// revoke asks GitHub to revoke a token the gateway minted and will not use, so it does not stay
// live for nobody until it lapses. It runs to a bound of its own, whatever ctx does.
func (t *Tokens) revoke(ctx context.Context, installation int64, token string) error {
	bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := t.call(bounded, http.MethodDelete, "/installation/token", "/installation/token", installation, token, nil, http.StatusNoContent, nil)
	return err
}
