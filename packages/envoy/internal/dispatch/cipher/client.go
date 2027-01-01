package cipher

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/redirects"
)

const CallTimeout = 5 * time.Second

// LossesTimeout is TellLosses's own limit. The broker can wait for a lock before it ends anything, and a
// request that is cut off starts from the beginning.
const LossesTimeout = 20 * time.Second

type Client struct {
	URL      string
	Account  *ciphertoken.AccountToken
	HTTP     *http.Client
	metadata brokerMetadata
}

// New makes a client that follows no redirect: one would take the account token and the request to another
// address, whose 2xx would then read as the broker's yes.
func New(baseURL, tokenFile string) *Client {
	return &Client{
		URL:     strings.TrimSuffix(baseURL, "/"),
		Account: ciphertoken.NewAccountToken(TokenFileSetting, tokenFile),
		HTTP:    redirects.Refused(&http.Client{Timeout: CallTimeout}),
	}
}

const TokenFileSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"

type Error struct {
	Status     int
	Code       string
	Body       json.RawMessage
	RetryAfter string
}

func (e *Error) Error() string {
	return fmt.Sprintf("agent-secrets: broker returned %d", e.Status)
}

// RefusalLogFields is the broker's status and its code when it has a code's shape, never
// the broker's body or an unvalidated code string.
func (e *Error) RefusalLogFields() []any {
	if !apicode.IsValidCodeShape(e.Code) {
		return []any{"upstream_status", e.Status}
	}
	return []any{"upstream_status", e.Status, "upstream_code", e.Code}
}

type AccountTokenError = ciphertoken.AccountTokenError

func (c *Client) do(ctx context.Context, method, path string, body json.RawMessage) (json.RawMessage, error) {
	return c.send(ctx, method, path, body, false)
}

func (c *Client) send(ctx context.Context, method, path string, body json.RawMessage, browser bool) (json.RawMessage, error) {
	_, answer, err := c.exchange(ctx, method, path, body, browser)
	return answer, err
}

func (c *Client) exchange(ctx context.Context, method, path string, body json.RawMessage, browser bool) (status int, answer json.RawMessage, err error) {
	token, err := c.Account.Read()
	if err != nil {
		return 0, nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.URL+path, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("agent-secrets: build %s %s request: %w", method, path, err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	request.Header.Set("Authorization", "Bearer "+token)
	if browser {
		request.Header.Set(cipherwire.HeaderApproverBrowser, "true")
	}
	return c.answer(request, path)
}

func (c *Client) answer(request *http.Request, path string) (status int, body json.RawMessage, err error) {
	response, err := c.HTTP.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("agent-secrets: %s %s: %w", request.Method, path, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("agent-secrets: read %s %s response: %w", request.Method, path, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		brokerErr := &Error{Status: response.StatusCode, Body: responseBody, RetryAfter: response.Header.Get("Retry-After")}
		var decoded struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(responseBody, &decoded); err == nil {
			brokerErr.Code = decoded.Code
		}
		return 0, nil, brokerErr
	}
	return response.StatusCode, json.RawMessage(responseBody), nil
}

func (c *Client) Pending(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}, "state": {"pending", "expired"}}
	return c.do(ctx, http.MethodGet, "/v1/pending?"+query.Encode(), nil)
}

type Decision struct {
	Approver string    `json:"approver"`
	Code     *string   `json:"code,omitempty"`
	Scopes   *[]string `json:"scopes,omitempty"`
}

func (d Decision) body() (json.RawMessage, error) {
	body, err := json.Marshal(d)
	if err != nil {
		return nil, fmt.Errorf("agent-secrets: encode decision: %w", err)
	}
	return body, nil
}

func (c *Client) Approve(ctx context.Context, recordID string, d Decision, browser bool) (json.RawMessage, error) {
	body, err := d.body()
	if err != nil {
		return nil, err
	}
	return c.send(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/approve", body, browser)
}

func (c *Client) Deny(ctx context.Context, recordID string, d Decision, browser bool) (json.RawMessage, error) {
	body, err := d.body()
	if err != nil {
		return nil, err
	}
	return c.send(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/deny", body, browser)
}

func (c *Client) MachineLookup(ctx context.Context, body json.RawMessage, browser bool) (json.RawMessage, error) {
	return c.send(ctx, http.MethodPost, "/v1/machine-logins/lookup", body, browser)
}

func (c *Client) Grants(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}}
	return c.do(ctx, http.MethodGet, "/v1/grants?"+query.Encode(), nil)
}

func (c *Client) RevokeByApprover(ctx context.Context, grantID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/grants/"+url.PathEscape(grantID)+"/revoke-by-approver", body)
}

func (c *Client) Dismiss(ctx context.Context, recordID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/dismiss", body)
}

func (c *Client) MachineLogins(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}}
	return c.do(ctx, http.MethodGet, "/v1/launcher-credentials?"+query.Encode(), nil)
}

func (c *Client) RevokeMachineLogin(ctx context.Context, credentialID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/launcher-credentials/"+url.PathEscape(credentialID)+"/revoke-by-approver", body)
}

func (c *Client) SignIns(ctx context.Context, person string) (json.RawMessage, error) {
	query := url.Values{"person": {person}}
	return c.do(ctx, http.MethodGet, "/v1/person-signins?"+query.Encode(), nil)
}

func (c *Client) RevokeSignIn(ctx context.Context, signInID, person string) (json.RawMessage, error) {
	body, err := signInRevoke{Person: person}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/person-signins/"+url.PathEscape(signInID)+"/revoke", body)
}

type PersonAccess struct {
	MachineLogins, SignIns, ExchangeEntries, PodOperatorMappings int
}

func (a PersonAccess) Any() bool {
	return a.MachineLogins > 0 || a.SignIns > 0 || a.ExchangeEntries > 0 || a.PodOperatorMappings > 0
}

func (c *Client) PersonAccess(ctx context.Context, person string) (PersonAccess, error) {
	query := url.Values{"person": {person}}
	status, body, err := c.exchange(ctx, http.MethodGet, "/v1/person-access?"+query.Encode(), nil, false)
	if err == nil && status != http.StatusOK {
		err = &Error{Status: status, Body: body}
	}
	if err != nil {
		return PersonAccess{}, fmt.Errorf("agent-secrets: ask what %s holds that outlives the browser: %w", person, err)
	}
	answer := cipherwire.PersonAccessResponse{MachineLogins: -1, SignIns: -1, ExchangeEntries: -1, PodOperatorMappings: -1}
	if err := json.Unmarshal(body, &answer); err != nil {
		return PersonAccess{}, fmt.Errorf("agent-secrets: read what %s holds that outlives the browser: %w", person, err)
	}
	if answer.Person != fold.Login(person) {
		return PersonAccess{}, fmt.Errorf("agent-secrets: asked what %s holds that outlives the browser, and the broker answered for %q", person, answer.Person)
	}
	if answer.MachineLogins < 0 || answer.SignIns < 0 || answer.ExchangeEntries < 0 || answer.PodOperatorMappings < 0 {
		return PersonAccess{}, fmt.Errorf("agent-secrets: the broker's answer of what %s holds that outlives the browser lacks a count: %s", person, body)
	}
	return PersonAccess{
		MachineLogins: answer.MachineLogins, SignIns: answer.SignIns,
		ExchangeEntries: answer.ExchangeEntries, PodOperatorMappings: answer.PodOperatorMappings,
	}, nil
}

type signInRevoke struct {
	Person string `json:"person"`
}

func (s signInRevoke) body() (json.RawMessage, error) {
	body, err := json.Marshal(s)
	if err != nil {
		return nil, fmt.Errorf("agent-secrets: encode sign-in revoke: %w", err)
	}
	return body, nil
}

// TellLosses tells the broker of losses. A nil error is the broker's yes to each of them, which is a 204
// alone: something else can answer any other success in its place.
func (c *Client) TellLosses(ctx context.Context, losses cipherwire.AccessLosses) error {
	body, err := json.Marshal(losses)
	if err != nil {
		return fmt.Errorf("agent-secrets: encode the losses: %w", err)
	}
	patient := *c.HTTP
	patient.Timeout = LossesTimeout
	status, _, err := (&Client{URL: c.URL, Account: c.Account, HTTP: &patient}).exchange(ctx, http.MethodPost, "/v1/access-losses", body, false)
	if err == nil && status != http.StatusNoContent {
		return &Error{Status: status}
	}
	return err
}

const metadataPath = "/.well-known/oauth-authorization-server"

const deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"

const metadataTTL = 5 * time.Second

type Capabilities struct {
	DeviceGrant    bool
	DispatchSignIn bool
}

var unreadCapabilities = Capabilities{DeviceGrant: true}

type brokerMetadata struct {
	mu     sync.Mutex
	read   bool
	served Capabilities
	until  time.Time
	flight singleflight.Group
}

func (c *Client) Capabilities(ctx context.Context) Capabilities {
	if served, fresh := c.metadata.fresh(); fresh {
		return served
	}
	answer, err, _ := c.metadata.flight.Do(metadataPath, func() (any, error) {
		if served, fresh := c.metadata.fresh(); fresh {
			return served, nil
		}
		served, err := c.readMetadata(context.WithoutCancel(ctx))
		if err != nil {
			return Capabilities{}, err
		}
		c.metadata.keep(served)
		return served, nil
	})
	if err != nil {
		if served, read := c.metadata.last(); read {
			return served
		}
		slog.Warn("dispatch: the secrets broker's authorization server metadata could not be read", apirefusal.LogFields(err)...)
		return unreadCapabilities
	}
	return answer.(Capabilities)
}

func (d *brokerMetadata) fresh() (served Capabilities, fresh bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.served, d.read && time.Now().Before(d.until)
}

func (d *brokerMetadata) last() (served Capabilities, read bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.served, d.read
}

func (d *brokerMetadata) keep(served Capabilities) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.read, d.served, d.until = true, served, time.Now().Add(metadataTTL)
}

func (c *Client) readMetadata(ctx context.Context) (Capabilities, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, c.URL+metadataPath, nil)
	if err != nil {
		return Capabilities{}, fmt.Errorf("agent-secrets: build %s %s request: %w", http.MethodGet, metadataPath, err)
	}
	_, body, err := c.answer(request, metadataPath)
	if err != nil {
		return Capabilities{}, err
	}
	var document struct {
		GrantTypesSupported []string `json:"grant_types_supported"`
		ScopesSupported     []string `json:"scopes_supported"`
	}
	if err := json.Unmarshal(body, &document); err != nil {
		return Capabilities{}, fmt.Errorf("agent-secrets: read %s: %w", metadataPath, err)
	}
	return Capabilities{
		DeviceGrant:    slices.Contains(document.GrantTypesSupported, deviceCodeGrant),
		DispatchSignIn: slices.Contains(document.ScopesSupported, cipheroauth.ScopeDispatch),
	}, nil
}
