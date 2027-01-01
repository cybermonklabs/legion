package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
)

func main() {
	os.Exit(run())
}

func run() int {
	if len(os.Args) != 7 {
		return fail("expected broker URL, session, projected machine token file, introspection account file, key path, and phase")
	}
	broker, session, machine, accountFile, keyFile, phase := os.Args[1], os.Args[2], os.Args[3], os.Args[4], os.Args[5], os.Args[6]
	if phase != "live" && phase != "outage" {
		return fail("unknown trade phase")
	}
	key, err := fixtureKey(keyFile)
	if err != nil {
		return fail("load the fixture proof key: %T", err)
	}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: cipheraddr.New(broker),
		Key:       key, Session: session,
		Subject: cipherclient.NewProjectedToken(machine),
	})
	if err != nil {
		return fail("construct the projected-account broker client: %T", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	access, err := client.Token(ctx)
	if err != nil {
		var unavailable *cipherclient.UnavailableError
		var refused *cipherclient.RefusedError
		switch {
		case errors.As(err, &unavailable):
			if phase == "outage" && unavailable.Status == http.StatusServiceUnavailable && unavailable.OAuthError == "temporarily_unavailable" {
				fmt.Fprintln(os.Stderr, "mixed trade: 503 temporarily_unavailable")
				return 3
			}
			return fail("token exchange returned an availability error, HTTP %d", unavailable.Status)
		case errors.As(err, &refused):
			if phase == "outage" && refused.Status == http.StatusServiceUnavailable && refused.Code == "temporarily_unavailable" {
				fmt.Fprintln(os.Stderr, "mixed trade: 503 temporarily_unavailable")
				return 3
			}
			return fail("token exchange was refused, HTTP %d", refused.Status)
		default:
			return fail("token exchange could not finish: %T", err)
		}
	}
	if phase == "outage" {
		return fail("token exchange unexpectedly minted a token with Dispatch stopped")
	}
	account, err := os.ReadFile(accountFile)
	if err != nil || strings.TrimSpace(string(account)) == "" {
		return fail("read the fixture introspection account")
	}
	form := url.Values{"token": {access.AccessToken}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, broker+"/v1/oauth/introspect", strings.NewReader(form.Encode()))
	if err != nil {
		return fail("make the introspection request: %T", err)
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(account)))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		return fail("read the introspection response: %T", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fail("introspection returned HTTP %d", response.StatusCode)
	}
	var got oauthwire.Introspection
	if err := json.NewDecoder(io.LimitReader(response.Body, 32<<10)).Decode(&got); err != nil {
		return fail("decode the introspection response: %T", err)
	}
	evidence := struct {
		Active   bool     `json:"active"`
		Person   string   `json:"person"`
		Scope    string   `json:"project_scope"`
		Projects []string `json:"projects"`
	}{got.Active, got.Person, got.ProjectScope, got.Projects}
	if err := json.NewEncoder(os.Stdout).Encode(evidence); err != nil {
		return fail("write the introspection evidence: %T", err)
	}
	return 0
}

func fixtureKey(path string) (*ecdsa.PrivateKey, error) {
	data, err := os.ReadFile(path)
	if err == nil {
		return x509.ParseECPrivateKey(data)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	data, err = x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return key, os.WriteFile(path, data, 0600)
}

func fail(message string, args ...any) int {
	fmt.Fprintf(os.Stderr, "mixed trade: "+message+"\n", args...)
	return 1
}
