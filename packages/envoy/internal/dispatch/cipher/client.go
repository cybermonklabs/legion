// Package cipher relays Dispatch's credential pages to the secrets broker's named-caller
// API (its account routes: https://cybermonklabs.github.io/legion/broker/reference/api/). Dispatch lists
// the credential requests waiting on a person, and the expired ones nobody has dismissed, each
// secret request linking to the broker's own page, where that person, signed in to the broker,
// decides it; it relays a machine login's decision with the code the person typed; it relays a
// person's dismissal of an expired request; it relays a person's revoke of a grant, a machine
// login or one of their own sign-ins; and it reads the broker's public RFC 8414 metadata, so a
// page can know which grants this broker serves and whether it serves a Dispatch sign-in. Reads
// and the machine-login lookup carry and return json.RawMessage, so a broker read-shape change
// never requires a Dispatch code change.
// Every decision (a machine login's approve or deny, a dismissal, a revoke) instead carries a
// body Dispatch builds itself: the person it names is the login Dispatch's own session resolved,
// so nothing the browser sends can name who decided.
//
// Dispatch authenticates to the broker as itself: every call carries Dispatch's own projected
// Kubernetes ServiceAccount token, which the broker verifies against its cluster issuer and
// matches against BROKER_API_ACCOUNTS. That names the caller and nothing more: the broker takes a
// machine login's approver, and the person a dismissal or a revoke names, from the body, on the
// word of that listed caller. It decides no secret request on that word: it refuses an approve
// or deny of one with 403 DECIDE_ON_BROKER_PAGE carrying the record's approve_url, an *Error the
// routes relay like any other.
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
)

// CallTimeout is the window every broker call of Dispatch gets, the dial and the answer's body
// included, matching envoy.Client's default; WithTimeout replaces it. The broker bounds two routes
// Dispatch relays, GET /v1/pending and POST /v1/grants/{id}/revoke-by-approver, below it
// (wire.RelayedDeadline), so a store that stalls on either ends the call as the broker's 500, with
// its failure line, before Dispatch gives up.
const CallTimeout = 5 * time.Second

// Client relays Dispatch's UI calls to the broker, authenticating each one with the projected
// ServiceAccount token Account reads. A nil *Client (the broker URL is unconfigured) means the
// feature is off; the api's pending list answers null then, and every other api handler 404
// FEATURE_OFF.
type Client struct {
	URL      string
	Account  *ciphertoken.AccountToken
	HTTP     *http.Client
	metadata brokerMetadata
}

// Option configures a Client.
type Option func(*Client)

// WithTimeout replaces the window every broker call gets.
func WithTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.HTTP.Timeout = timeout }
}

// New returns a client for the secrets broker's named-caller API. tokenFile names the file
// holding Dispatch's own projected Kubernetes ServiceAccount token, which every call presents:
// the broker reads the calling service's identity from it (BROKER_API_ACCOUNTS) and then takes a
// machine login's approver, and a revoke's, from the login Dispatch sends — resolved by
// Dispatch's own session, not read from an env var here. A file it cannot read is named by its
// setting, TokenFileSetting, never by its path.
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

// TokenFileSetting is the setting that holds the file New reads Dispatch's ServiceAccount token
// from: cmd/dispatch reads the file's path from it, and names it in a refusal, by this constant.
const TokenFileSetting = "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE"

// Error carries the broker's status and its {"code","error"} body so handlers can forward
// both verbatim to the browser, and the Retry-After the broker sent with them, which /api/v2
// passes on beside its own body (relayBrokerRefusalV2). Only a non-2xx broker response produces
// one; a call that stopped before reaching the broker is an *AccountTokenError when Dispatch could
// not read its own token, and a plain wrapped error for a transport failure (connection refused,
// timeout, context canceled), which the routes answer 503 AGENT_SECRETS_UNAVAILABLE.
type Error struct {
	Status     int
	Code       string
	Body       json.RawMessage
	RetryAfter string
}

func (e *Error) Error() string {
	return fmt.Sprintf("agent-secrets: broker returned %d", e.Status)
}

// AccountTokenError is a call that never reached the broker because Dispatch could not read its
// own ServiceAccount token: the file is missing or unreadable, or holds nothing. It is the reader's
// own error type, shared with every other call Dispatch makes to the broker, because what is
// wrong is Dispatch's deployment rather than the broker, and the routes must say so rather than
// send the operator to a broker that was never asked.
type AccountTokenError = ciphertoken.AccountTokenError

func (c *Client) do(ctx context.Context, method, path string, body json.RawMessage) (json.RawMessage, error) {
	return c.send(ctx, method, path, body, false)
}

func (c *Client) send(ctx context.Context, method, path string, body json.RawMessage, browser bool) (json.RawMessage, error) {
	token, err := c.Account.Read()
	if err != nil {
		return nil, err
	}
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.URL+path, reader)
	if err != nil {
		return nil, fmt.Errorf("agent-secrets: build %s %s request: %w", method, path, err)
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
		return nil, fmt.Errorf("agent-secrets: %s %s: %w", method, path, err)
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, fmt.Errorf("agent-secrets: read %s %s response: %w", method, path, err)
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		brokerErr := &Error{Status: response.StatusCode, Body: responseBody, RetryAfter: response.Header.Get("Retry-After")}
		var decoded struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(responseBody, &decoded); err == nil {
			brokerErr.Code = decoded.Code
		}
		return nil, brokerErr
	}
	return json.RawMessage(responseBody), nil
}

// Pending lists the credential requests awaiting the named approver's decision, and the expired
// ones nobody has dismissed: it always asks the broker for both states, the pending rows first
// and then the expired ones, each newest first. Asking here, rather than taking the states from
// the browser, keeps Dispatch's own list URL what every page and recording already asks for. A
// broker from before records had a state ignores the two values and answers its pending rows,
// none of which then carries a state.
func (c *Client) Pending(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}, "state": {"pending", "expired"}}
	return c.do(ctx, http.MethodGet, "/v1/pending?"+query.Encode(), nil)
}

// Decision is every approve, deny, dismiss and revoke body Dispatch sends: Approver is the
// deciding human's canonical login as Dispatch's session resolved it, and Code, for a machine
// login, is the typed confirmation code the human entered.
// Scopes is the approval set for a Dispatch sign-in or a box-approve request.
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

// Approve relays a person's approval of a machine login, which carries its typed code. The broker
// refuses one of a secret request, writing nothing, with 403 DECIDE_ON_BROKER_PAGE naming the page
// where a person signed in to the broker decides it.
func (c *Client) Approve(ctx context.Context, recordID string, d Decision, browser bool) (json.RawMessage, error) {
	body, err := d.body()
	if err != nil {
		return nil, err
	}
	return c.send(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/approve", body, browser)
}

// Deny relays a person's refusal of a machine login, which carries its typed code. The broker
// refuses one of a secret request as it refuses Approve.
func (c *Client) Deny(ctx context.Context, recordID string, d Decision, browser bool) (json.RawMessage, error) {
	body, err := d.body()
	if err != nil {
		return nil, err
	}
	return c.send(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/deny", body, browser)
}

// MachineLookup resolves a machine login or sign-in request by the code its body names.
func (c *Client) MachineLookup(ctx context.Context, body json.RawMessage, browser bool) (json.RawMessage, error) {
	return c.send(ctx, http.MethodPost, "/v1/machine-logins/lookup", body, browser)
}

// Grants lists the named person's live grants: each one, on any session, whose recorded approver
// is the person or a group that lists them, and each one of a session that acts for them now,
// automatic or approved.
func (c *Client) Grants(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}}
	return c.do(ctx, http.MethodGet, "/v1/grants?"+query.Encode(), nil)
}

// RevokeByApprover relays an approver's or operator's revocation of a grant; the broker decides
// whether approver may revoke it.
func (c *Client) RevokeByApprover(ctx context.Context, grantID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/grants/"+url.PathEscape(grantID)+"/revoke-by-approver", body)
}

// Dismiss relays a person's dismissal of an expired credential request, a secret request or a
// machine login whose deadline passed before anybody decided it, which takes it off every list
// for good. It carries the approver alone, as a revoke does: a dismissal decides nothing and
// releases nothing, and the broker allows it only for a person whose list holds the record.
func (c *Client) Dismiss(ctx context.Context, recordID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(recordID)+"/dismiss", body)
}

// MachineLogins lists the machine logins the named person may revoke that can still reach a
// secret: their own machines', the logins of their own pods (pods whose Kubernetes account the
// broker's BROKER_POD_OPERATORS maps to them, and pods of a role namespace whose owner label named
// them at their login), and every service's whoever approved it, unexpired or expired with a
// session still running.
func (c *Client) MachineLogins(ctx context.Context, approver string) (json.RawMessage, error) {
	query := url.Values{"approver": {approver}}
	return c.do(ctx, http.MethodGet, "/v1/launcher-credentials?"+query.Encode(), nil)
}

// RevokeMachineLogin relays a person's revoke of a machine login; the broker allows anyone signed
// in for a service's login, only the person who approved it for a person's machine login, and only
// the login's person for a person's pod login, although such a login carries a service: the person
// BROKER_POD_OPERATORS maps the pod's account to, or, for a pod of a role namespace, the person its
// owner label named at its login.
func (c *Client) RevokeMachineLogin(ctx context.Context, credentialID, approver string) (json.RawMessage, error) {
	body, err := Decision{Approver: approver}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/launcher-credentials/"+url.PathEscape(credentialID)+"/revoke-by-approver", body)
}

// SignIns lists the sign-ins the named person made on their machines with `agent-secrets login`:
// one row per box key they signed in with and have not revoked. The person is the one Dispatch's
// own session resolved, so nobody asks for anyone else's.
func (c *Client) SignIns(ctx context.Context, person string) (json.RawMessage, error) {
	query := url.Values{"person": {person}}
	return c.do(ctx, http.MethodGet, "/v1/person-signins?"+query.Encode(), nil)
}

// RevokeSignIn relays a person's revoke of one of their own sign-ins: that box key trades no
// token at the broker's exchange again, and every access token already minted under it ends with
// it. The broker answers a sign-in of anyone else as an unknown id, so nobody reaches another
// person's by trying ids.
func (c *Client) RevokeSignIn(ctx context.Context, signInID, person string) (json.RawMessage, error) {
	body, err := signInRevoke{Person: person}.body()
	if err != nil {
		return nil, err
	}
	return c.do(ctx, http.MethodPost, "/v1/person-signins/"+url.PathEscape(signInID)+"/revoke", body)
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

const metadataPath = "/.well-known/oauth-authorization-server"

const deviceCodeGrant = "urn:ietf:params:oauth:grant-type:device_code"

const metadataTTL = 5 * time.Second

// Capabilities is what the broker's RFC 8414 metadata says it serves of what Dispatch's pages
// offer: DeviceGrant, whether it serves RFC 8628's device grant, so whether any machine prints a
// code for a person to type (grant_types_supported names the device code); and DispatchSignIn,
// whether it serves a Dispatch sign-in (scopes_supported names oauthwire.ScopeDispatch, which a
// broker names only with BROKER_DISPATCH_SIGNIN=on, and a broker from before sign-ins never).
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

// Capabilities answers what this broker serves of what Dispatch's pages offer — its device grant
// and its Dispatch sign-in — from a cached read of its RFC 8414 metadata (metadataTTL).
//
// It answers unreadCapabilities for a broker it could not read and has never read. A broker read
// before is answered with what it said then.
//
// The read runs on ctx with its cancellation dropped, bounded by the call's own window
// (CallTimeout): the answer is every caller's, so one browser going away must not cancel the
// read the others are waiting on and leave them each to start another.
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
