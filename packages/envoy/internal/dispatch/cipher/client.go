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

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fold"
)

const CallTimeout = 5 * time.Second

type Client struct {
	URL      string
	Account  *ciphertoken.AccountToken
	HTTP     *http.Client
	metadata brokerMetadata
}

type Option func(*Client)

func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.HTTP.Timeout = timeout }
}

func New(baseURL, tokenFile string, options ...Option) *Client {
	client := &Client{
		URL:     strings.TrimSuffix(baseURL, "/"),
		Account: ciphertoken.NewAccountToken(TokenFileSetting, tokenFile),
		HTTP:    &http.Client{Timeout: CallTimeout},
	}
	for _, option := range options {
		option(client)
	}
	return client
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

type AccountTokenError = ciphertoken.AccountTokenError

func (c *Client) do(ctx context.Context, method, path string, body json.RawMessage) (json.RawMessage, error) {
	return c.send(ctx, method, path, body, false)
}

func (c *Client) send(ctx context.Context, method, path string, body json.RawMessage, browser bool) (json.RawMessage, error) {
	_, answer, err := c.sendStatus(ctx, method, path, body, browser)
	return answer, err
}

// sendStatus is send that also answers the broker's 2xx status, for a caller that takes one
// status alone.
func (c *Client) sendStatus(ctx context.Context, method, path string, body json.RawMessage, browser bool) (int, json.RawMessage, error) {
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
		request.Header.Set(wire.HeaderApproverBrowser, "true")
	}
	response, err := c.HTTP.Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("agent-secrets: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("agent-secrets: read %s %s response: %w", method, path, err)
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

// PersonAccess is what a person holds at the broker that outlives their browser session, as GET
// /v1/person-access counts it (wire.PersonAccessResponse): their own live machine logins, their
// unrevoked sign-ins on a machine, the exchange entries that name them and the Kubernetes service
// accounts BROKER_POD_OPERATORS maps to them.
type PersonAccess struct {
	MachineLogins, SignIns, ExchangeEntries, PodOperatorMappings int
}

// Any reports whether the person holds anything at the broker that outlives their browser.
func (a PersonAccess) Any() bool {
	return a.MachineLogins > 0 || a.SignIns > 0 || a.ExchangeEntries > 0 || a.PodOperatorMappings > 0
}

// PersonAccess asks the broker what person holds there that outlives their browser session (GET
// /v1/person-access), within the client's window (CallTimeout). The broker reads person as
// fold.Login spells a login and names it so in its answer. Any answer but the broker's 200 for that
// person with all four counts is an error and no counts: another 2xx is an *Error of its status,
// and so is a 404, since the route needs a broker that serves it and any other 404 is a wrong
// DISPATCH_AGENT_SECRETS_URL or a proxy in the way.
func (c *Client) PersonAccess(ctx context.Context, person string) (PersonAccess, error) {
	query := url.Values{"person": {person}}
	status, body, err := c.sendStatus(ctx, http.MethodGet, "/v1/person-access?"+query.Encode(), nil, false)
	if err == nil && status != http.StatusOK {
		err = &Error{Status: status, Body: body}
	}
	if err != nil {
		return PersonAccess{}, fmt.Errorf("agent-secrets: ask what %s holds that outlives the browser: %w", person, err)
	}
	// A count the answer leaves out keeps -1, which no count the broker writes is, so an answer
	// lacking one is refused below and never read as none.
	answer := wire.PersonAccessResponse{MachineLogins: -1, SignIns: -1, ExchangeEntries: -1, PodOperatorMappings: -1}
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

// signInRevoke is the body the broker's sign-in revoke takes. It is not a Decision because a
// sign-in has no approver: it is the person's own, and what they do to it is end it.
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
		slog.Warn("dispatch: the secrets broker's authorization server metadata could not be read", "error", err)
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
	body, err := c.do(ctx, http.MethodGet, metadataPath, nil)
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
		DispatchSignIn: slices.Contains(document.ScopesSupported, oauthwire.ScopeDispatch),
	}, nil
}
