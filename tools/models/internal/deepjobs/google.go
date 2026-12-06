// Package deepjobs submits deep proof Jobs and reconciles their durable row outcomes.
package deepjobs

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const cloudScope = "https://www.googleapis.com/auth/cloud-platform"

// Google uses the JSON APIs directly. Base URLs are injectable for offline HTTP tests.
// Tokens are deliberately kept out of errors, including transport and JSON errors.
type Google struct {
	HTTP                                     *http.Client
	STSBase, IAMBase, ContainerBase, GCSBase string
	secrets                                  []string
}

func NewGoogle() *Google {
	return &Google{
		HTTP:          &http.Client{Transport: http.DefaultTransport.(*http.Transport).Clone(), Timeout: time.Minute},
		STSBase:       "https://sts.googleapis.com",
		IAMBase:       "https://iamcredentials.googleapis.com",
		ContainerBase: "https://container.googleapis.com",
		GCSBase:       "https://storage.googleapis.com",
	}
}

// OIDCEnvironment checks the GitHub job permission before any request is sent.
func OIDCEnvironment(getenv func(string) string) (string, string, error) {
	u, token := getenv("ACTIONS_ID_TOKEN_REQUEST_URL"), getenv("ACTIONS_ID_TOKEN_REQUEST_TOKEN")
	if strings.TrimSpace(u) == "" || strings.TrimSpace(token) == "" {
		return "", "", errors.New("GitHub OIDC needs ACTIONS_ID_TOKEN_REQUEST_URL and ACTIONS_ID_TOKEN_REQUEST_TOKEN; grant permissions: id-token: write")
	}
	parsed, err := url.Parse(u)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.User != nil {
		return "", "", errors.New("invalid ACTIONS_ID_TOKEN_REQUEST_URL; grant permissions: id-token: write")
	}
	return u, token, nil
}

// Authenticate exchanges GitHub's JWT through STS, then impersonates the submitter account.
// userinfo.email is essential: Kubernetes RBAC identifies the account by email.
func (g *Google) Authenticate(ctx context.Context, provider, account, oidcURL, requestToken string) (string, error) {
	g.secrets = append(g.secrets, requestToken)
	u, err := url.Parse(oidcURL)
	if err != nil {
		return "", errors.New("invalid GitHub OIDC URL")
	}
	q := u.Query()
	q.Set("audience", "https://iam.googleapis.com/"+provider)
	u.RawQuery = q.Encode()
	var oidc struct{ Value string }
	if _, err := requestJSON(ctx, g.HTTP, "GitHub OIDC", http.MethodGet, u.String(), "bearer "+requestToken, nil, &oidc, g.secrets, true); err != nil {
		return "", err
	}
	if oidc.Value == "" {
		return "", errors.New("GitHub OIDC returned no JWT")
	}
	g.secrets = append(g.secrets, oidc.Value)
	var sts struct {
		AccessToken string `json:"access_token"`
	}
	body := map[string]string{
		"audience":           "//iam.googleapis.com/" + provider,
		"grantType":          "urn:ietf:params:oauth:grant-type:token-exchange",
		"requestedTokenType": "urn:ietf:params:oauth:token-type:access_token",
		"scope":              cloudScope,
		"subjectTokenType":   "urn:ietf:params:oauth:token-type:jwt",
		"subjectToken":       oidc.Value,
	}
	if _, err := requestJSON(ctx, g.HTTP, "Google STS", http.MethodPost, g.STSBase+"/v1/token", "", body, &sts, g.secrets, true); err != nil {
		return "", err
	}
	if sts.AccessToken == "" {
		return "", errors.New("Google STS returned no access token")
	}
	g.secrets = append(g.secrets, sts.AccessToken)
	var iam struct{ AccessToken, ExpireTime string }
	payload := struct {
		Scope    []string `json:"scope"`
		Lifetime string   `json:"lifetime"`
	}{[]string{cloudScope, "https://www.googleapis.com/auth/userinfo.email"}, "3600s"}
	endpoint := g.IAMBase + "/v1/projects/-/serviceAccounts/" + url.PathEscape(account) + ":generateAccessToken"
	if _, err := requestJSON(ctx, g.HTTP, "IAM generateAccessToken", http.MethodPost, endpoint, "Bearer "+sts.AccessToken, payload, &iam, g.secrets, true); err != nil {
		return "", err
	}
	if iam.AccessToken == "" {
		return "", errors.New("IAM generateAccessToken returned no access token")
	}
	g.secrets = append(g.secrets, iam.AccessToken)
	return iam.AccessToken, nil
}

// Kubernetes discovers the manager endpoint and trusts only its supplied PEM CA.
func (g *Google) Kubernetes(ctx context.Context, token, project, location, cluster, namespace string) (*Kubernetes, error) {
	var answer struct {
		Endpoint   string
		MasterAuth struct{ ClusterCaCertificate string }
	}
	endpoint := g.ContainerBase + "/v1/projects/" + url.PathEscape(project) + "/locations/" + url.PathEscape(location) + "/clusters/" + url.PathEscape(cluster)
	status, err := requestJSON(ctx, g.HTTP, "GKE discovery", http.MethodGet, endpoint, "Bearer "+token, nil, &answer, g.secrets, false)
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GKE discovery: HTTP %d", status)
	}
	u, err := url.Parse("https://" + answer.Endpoint)
	if err != nil || answer.Endpoint == "" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, errors.New("GKE discovery returned an invalid endpoint")
	}
	pem, err := base64.StdEncoding.DecodeString(answer.MasterAuth.ClusterCaCertificate)
	if err != nil {
		return nil, errors.New("GKE discovery returned an invalid base64 CA")
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, errors.New("GKE discovery returned no valid PEM CA")
	}
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
	return &Kubernetes{HTTP: &http.Client{Transport: transport, Timeout: time.Minute}, Base: u.String(), Namespace: namespace, Token: token, secrets: g.secrets}, nil
}

// requestJSON accepts GET 200, POST 200/201 and GET 404 for optional objects.
// Auth error bodies are omitted: identity services can echo credentials we have not parsed yet.
func requestJSON(ctx context.Context, client *http.Client, operation, method, endpoint, authorization string, body, answer any, secrets []string, identity bool) (int, error) {
	var input io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("%s: cannot encode request", operation)
		}
		input = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, input)
	if err != nil {
		return 0, fmt.Errorf("%s: invalid request URL", operation)
	}
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
		if _, token, ok := strings.Cut(authorization, " "); ok {
			secrets = append(secrets, token)
		}
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		return 0, fmt.Errorf("%s: HTTP request failed", operation)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound && method == http.MethodGet && !identity {
		return resp.StatusCode, nil
	}
	if resp.StatusCode != http.StatusOK && !(!identity && method == http.MethodPost && resp.StatusCode == http.StatusCreated) {
		if identity {
			return resp.StatusCode, fmt.Errorf("%s: HTTP %d", operation, resp.StatusCode)
		}
		data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		text := string(data)
		for _, secret := range secrets {
			if secret != "" {
				text = strings.ReplaceAll(text, secret, "[redacted]")
			}
		}
		text = strings.Join(strings.Fields(text), " ")
		return resp.StatusCode, fmt.Errorf("%s: HTTP %d: %s", operation, resp.StatusCode, text[:min(len(text), 400)])
	}
	if answer != nil {
		if err := json.NewDecoder(io.LimitReader(resp.Body, 32<<20)).Decode(answer); err != nil {
			return resp.StatusCode, fmt.Errorf("%s: invalid JSON response", operation)
		}
	}
	return resp.StatusCode, nil
}
