// Package iamidtoken mints a Google service account's identity token with IAM Credentials'
// generateIdToken. It is the one copy of that call: cipherclient's pool and external-account
// identities and account sessions make it, and so does ciphertoken.GoogleAccount.
package iamidtoken

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/googleidentity"
	"github.com/sjawhar/envoy/internal/redact"
)

// DefaultIAMCredentialsURL is the origin of IAM Credentials that Mint calls when it is given none.
const DefaultIAMCredentialsURL = "https://iamcredentials.googleapis.com"

// CallTimeout bounds each call PostGoogle makes.
const CallTimeout = 20 * time.Second

// Mint returns the identity token of serviceAccount for audience, with its email, that
// generateIdToken at iamURL (empty: DefaultIAMCredentialsURL) mints when bearer, an access token
// that may mint it, asks. Its errors name the account as named.
func Mint(ctx context.Context, client *http.Client, iamURL, serviceAccount, named, audience, bearer string) (string, error) {
	origin := iamURL
	if origin == "" {
		origin = DefaultIAMCredentialsURL
	}
	endpoint := strings.TrimSuffix(origin, "/") + "/v1/projects/-/serviceAccounts/" +
		url.PathEscape(serviceAccount) + ":generateIdToken"
	body, err := json.Marshal(map[string]any{"audience": audience, "includeEmail": true})
	if err != nil {
		return "", fmt.Errorf("build the generateIdToken request: %w", err)
	}
	var answer struct {
		Token string `json:"token"`
	}
	at := "IAM Credentials' generateIdToken at " + redact.URL(origin) + " for " + named
	if err := PostGoogle(ctx, client, endpoint, bearer, body, &answer); err != nil {
		return "", fmt.Errorf("mint this machine's identity token with %s: %w", at, err)
	}
	if answer.Token == "" {
		return "", fmt.Errorf("%s answered no token", at)
	}
	return answer.Token, nil
}

// PostGoogle posts body as JSON to a Google endpoint, with bearer as its bearer token when it is
// given, and decodes the answer into out. An answer that is not 2xx is a
// *googleidentity.StatusError, and the call ends at CallTimeout.
func PostGoogle(ctx context.Context, client *http.Client, endpoint, bearer string, body []byte, out any) error {
	ctx, cancel := context.WithTimeout(ctx, CallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return redact.Class(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return redact.Class(err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return redact.Class(err)
	}
	if resp.StatusCode/100 != 2 {
		return &googleidentity.StatusError{Status: resp.StatusCode, Text: redact.Answered(resp.StatusCode, answer)}
	}
	if json.Unmarshal(answer, out) != nil {
		return errors.New("the answer is not the JSON this call reads")
	}
	return nil
}
