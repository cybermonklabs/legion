// Package brokertokens is Dispatch's session at the secrets broker as the service
// dispatch-writer, and the grants of GitHub profiles it holds on that session.
//
// The broker serves the profiles Dispatch writes to GitHub with to one requester, dispatch-writer,
// which it maps from the identity token of Account. Dispatch's own Kubernetes ServiceAccount may
// mint that token at IAM Credentials and nothing else, so the token is the whole of what makes a
// session Dispatch's. Each profile is held behind the broker's airlock proxy: a release hands over
// a placeholder, never the token, and a GitHub call or a git push reaches GitHub only through the
// proxy, which swaps the placeholder for the token it holds.
package brokertokens

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redirects"
)

// The broker's profiles of App 5341240 on cybermonklabs/legion that name dispatch-writer as their
// requester, by the names its profiles file gives them. The *_WORKFLOWS profiles add workflows
// write, which GitHub requires of a push or a queue entry that changes a workflow file.
const (
	GITHUB_MERGE_BOT_STAGE           = "GITHUB_MERGE_BOT_STAGE"
	GITHUB_MERGE_BOT_STAGE_WORKFLOWS = "GITHUB_MERGE_BOT_STAGE_WORKFLOWS"
	GITHUB_MERGE_BOT_QUEUE           = "GITHUB_MERGE_BOT_QUEUE"
	GITHUB_MERGE_BOT_QUEUE_WORKFLOWS = "GITHUB_MERGE_BOT_QUEUE_WORKFLOWS"
	GITHUB_DISPATCH_CHECKS           = "GITHUB_DISPATCH_CHECKS"
	GITHUB_MERGE_WINDOW_LABEL        = "GITHUB_MERGE_WINDOW_LABEL"
)

// WriterAppID and WriterAppSlug name App 5341240, legion-implementer, whose installation token
// each of the profiles above holds: GitHub names it as the actor of every push, check run and
// queue entry made with one of them.
const (
	WriterAppID   int64 = 5341240
	WriterAppSlug       = "legion-implementer"
)

// Account is the service account whose identity token Dispatch trades: the broker lists it as the
// one account of the service dispatch-writer.
const Account = "dispatch-cipher@theorem-agent-infra.iam.gserviceaccount.com"

// SessionName is the session every trade of Dispatch's names. The broker's entry for a VM service
// fixes no session, and refuses a machine's trade that names none.
const SessionName = "dispatch-merge-bot"

// requestReason is the reason each request signs, which the broker records beside the grant.
const requestReason = "Dispatch's merge bot writes to GitHub with this profile"

// grantReuse is how long a released grant answers again without asking the broker: a grant the
// broker ended, or one whose session lapsed, is asked for again within this window.
const grantReuse = time.Minute

// callTimeout bounds one call to the broker.
const callTimeout = 30 * time.Second

// accountIdentity is Account's identity token as the trade presents it, minted anew once the one
// minted last is older than the mint's cache, which is far shorter than the token lives.
type accountIdentity struct{ mint *ciphertoken.GoogleAccount }

func (a accountIdentity) Token(context.Context) (string, string, error) {
	token, err := a.mint.Read()
	return token, oauthwire.SubjectTokenTypeGoogle, err
}

func (a accountIdentity) Describe() string {
	return "the Google identity token of " + Account
}

// Config is one Client.
type Config struct {
	// BrokerURL is DISPATCH_BROKER_URL, the broker's base URL.
	BrokerURL string
	// ProxyURL is DISPATCH_BROKER_PROXY_URL, the airlock proxy every GitHub call and git push goes
	// through.
	ProxyURL string
	// CAFile is DISPATCH_BROKER_CA_FILE: the airlock authority's certificate, which the proxy's
	// certificate for each GitHub host chains to.
	CAFile string
	// IAMCredentialsURL is where Account's identity token is minted: Google's own when empty.
	IAMCredentialsURL string
	// HTTP is the client the broker and IAM calls go out on; nil is http.DefaultClient.
	HTTP *http.Client
	// Log says each session registered; nil is slog.Default().
	Log *slog.Logger
}

// Client holds Dispatch's session at the broker and the grants released on it.
type Client struct {
	broker  cipheraddr.Address
	proxy   *url.URL
	caPEM   []byte
	roots   *x509.CertPool
	iamURL  string
	http    *http.Client
	log     *slog.Logger
	now     func() time.Time
	runtime string

	mu      sync.Mutex
	session *session
	grants  map[string]Grant
}

// session is one enrollment of a key of this process's own.
type session struct {
	key        *ecdsa.PrivateKey
	enrollment string
	renewAt    time.Time
}

// New is the client cfg describes. It refuses a configuration that could never release a grant,
// and reads CAFile now, so a deployment that names no certificate is refused at boot.
func New(cfg Config) (*Client, error) {
	switch {
	case strings.TrimSpace(cfg.BrokerURL) == "":
		return nil, errors.New("brokertokens: no broker URL")
	case strings.TrimSpace(cfg.ProxyURL) == "":
		return nil, errors.New("brokertokens: no airlock proxy URL")
	case strings.TrimSpace(cfg.CAFile) == "":
		return nil, errors.New("brokertokens: no airlock certificate file")
	}
	proxy, err := url.Parse(strings.TrimSpace(cfg.ProxyURL))
	if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Host == "" || proxy.User != nil {
		return nil, errors.New("brokertokens: the airlock proxy URL is no absolute http(s) URL with a host and no user")
	}
	caPEM, roots, err := ReadCertificates(cfg.CAFile)
	if err != nil {
		return nil, err
	}
	runtime, err := os.Hostname()
	if err != nil {
		return nil, fmt.Errorf("brokertokens: read this host's name, which names the session's runtime: %w", err)
	}
	httpClient := cfg.HTTP
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	log := cfg.Log
	if log == nil {
		log = slog.Default()
	}
	return &Client{
		broker:  cipheraddr.New(strings.TrimRight(strings.TrimSpace(cfg.BrokerURL), "/")),
		proxy:   proxy,
		caPEM:   caPEM,
		roots:   roots,
		iamURL:  cfg.IAMCredentialsURL,
		http:    redirects.Refused(httpClient),
		log:     log,
		now:     time.Now,
		runtime: runtime,
		grants:  map[string]Grant{},
	}, nil
}

// ReadCertificates is the PEM certificates path holds, as read and as a pool. A file that cannot
// be read, or that holds none, is refused, naming neither the path nor its content.
func ReadCertificates(path string) ([]byte, *x509.CertPool, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, errors.New("brokertokens: the airlock certificate file cannot be read")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, nil, errors.New("brokertokens: the airlock certificate file holds no PEM certificate")
	}
	return pemBytes, roots, nil
}

// Grant is profile's grant on Dispatch's session: the one released within grantReuse, or a new
// request and release. A request the broker denies, or holds for an approver, is an error naming
// the profile and the broker's reason; one held for an approver is cancelled, since Dispatch
// waits for nobody.
func (c *Client) Grant(ctx context.Context, profile string) (Grant, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if held, ok := c.grants[profile]; ok && c.now().Before(held.reuseUntil) {
		return held, nil
	}
	delete(c.grants, profile)
	grant, err := c.grant(ctx, profile)
	if err != nil {
		return Grant{}, fmt.Errorf("the broker at %s released no grant of %s: %w", c.broker, profile, err)
	}
	c.grants[profile] = grant
	return grant, nil
}

// grant is one request of profile and the release of its grant, on a live session. A session the
// broker says is not live is registered again, once.
func (c *Client) grant(ctx context.Context, profile string) (Grant, error) {
	s, err := c.liveSession(ctx)
	if err != nil {
		return Grant{}, err
	}
	answer, err := c.request(ctx, s, profile)
	if notLive(err) {
		if s, err = c.register(ctx); err != nil {
			return Grant{}, err
		}
		answer, err = c.request(ctx, s, profile)
	}
	if err != nil {
		return Grant{}, err
	}
	switch {
	case answer.State == "granted" && answer.GrantID != nil:
	case answer.State == "pending":
		if cancelErr := c.cancel(ctx, s, answer.RequestID); cancelErr != nil {
			return Grant{}, fmt.Errorf("the broker holds the request for an approver, and cancelling it failed: %w", cancelErr)
		}
		return Grant{}, errors.New("the broker held the request for an approver, so Dispatch cancelled it")
	default:
		detail := ""
		if answer.Detail != nil {
			detail = ": " + c.broker.Words(*answer.Detail)
		}
		return Grant{}, fmt.Errorf("the request is %s%s", c.broker.Words(answer.State), detail)
	}
	return c.release(ctx, s, profile, *answer.GrantID)
}

// liveSession is the session held, renewed once half its lease has passed, or a new one. A
// session whose renewal the broker refuses as not live is registered again; any other failed
// renewal keeps it, and the request on it says whether it is still live.
func (c *Client) liveSession(ctx context.Context) (*session, error) {
	if c.session == nil {
		return c.register(ctx)
	}
	if c.now().Before(c.session.renewAt) {
		return c.session, nil
	}
	err := c.renew(ctx, c.session)
	if notLive(err) {
		return c.register(ctx)
	}
	if err != nil {
		c.log.WarnContext(ctx, "dispatch: broker session renewal failed", "broker", c.broker, "enrollment", c.session.enrollment, "error", err)
	}
	return c.session, nil
}

// register makes a session of a new key: Account's identity token, minted for the Google exchange
// audience the broker names, traded for a launcher credential, under which the key is enrolled.
// Every grant held on an earlier session goes with it.
func (c *Client) register(ctx context.Context) (*session, error) {
	c.session = nil
	clear(c.grants)
	audience, err := c.audience(ctx)
	if err != nil {
		return nil, err
	}
	mint := ciphertoken.NewGoogleAccount(audience)
	mint.ServiceAccount, mint.IAMCredentialsURL, mint.HTTP = Account, c.iamURL, c.http
	key, err := proof.NewKey()
	if err != nil {
		return nil, err
	}
	trader, err := cipherclient.New(cipherclient.Config{
		BrokerURL: c.broker, Key: key, Subject: accountIdentity{mint}, Session: SessionName, HTTP: c.http, Log: c.log,
	})
	if err != nil {
		return nil, err
	}
	token, err := trader.Token(ctx)
	if err != nil {
		return nil, fmt.Errorf("trade %s's identity token: %w", Account, err)
	}
	if token.CredentialID == "" {
		return nil, errors.New("the broker took the identity token and named no launcher credential")
	}
	credential := token.CredentialID
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(map[string]string{"kind": "session", "runtime_id": c.runtime, "thumbprint": thumbprint})
	if err != nil {
		return nil, err
	}
	raw, err := c.call(ctx, http.MethodPost, "/v1/enrollments", body, func(method, target string) (string, error) {
		return proof.SignLauncher(key, credential, method, target, c.now())
	})
	if err != nil {
		return nil, fmt.Errorf("enroll the session: %w", err)
	}
	var enrolled struct {
		EnrollmentID   string    `json:"enrollment_id"`
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &enrolled); err != nil || enrolled.EnrollmentID == "" || url.PathEscape(enrolled.EnrollmentID) != enrolled.EnrollmentID {
		return nil, errors.New("the broker enrolled the session and named no usable enrollment")
	}
	c.session = &session{key: key, enrollment: enrolled.EnrollmentID, renewAt: c.renewalAt(enrolled.LeaseExpiresAt)}
	c.log.InfoContext(ctx, "dispatch: broker session registered", "broker", c.broker, "account", Account, "enrollment", enrolled.EnrollmentID)
	return c.session, nil
}

// renewalAt is when a lease that ends at end is renewed: half of what is left of it.
func (c *Client) renewalAt(end time.Time) time.Time {
	now := c.now()
	if !end.After(now) {
		return now
	}
	return now.Add(end.Sub(now) / 2)
}

// audience is the Google exchange audience GET /v1/settings names, which Account's token is
// minted for.
func (c *Client) audience(ctx context.Context) (string, error) {
	raw, err := c.call(ctx, http.MethodGet, "/v1/settings", nil, nil)
	if err != nil {
		return "", fmt.Errorf("read the broker's Google exchange audience: %w", err)
	}
	var settings struct {
		GoogleExchangeAudience string `json:"google_exchange_audience"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return "", errors.New("the broker's settings are not JSON")
	}
	if settings.GoogleExchangeAudience == "" {
		return "", errors.New("the broker names no Google exchange audience, so it takes no machine's identity token")
	}
	return settings.GoogleExchangeAudience, nil
}

// renew extends s's lease.
func (c *Client) renew(ctx context.Context, s *session) error {
	raw, err := c.sessionCall(ctx, s, http.MethodPost, "/v1/enrollments/"+s.enrollment+"/renew", nil)
	if err != nil {
		return err
	}
	var renewed struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}
	if err := json.Unmarshal(raw, &renewed); err != nil {
		return errors.New("the broker's renewal is not JSON")
	}
	s.renewAt = c.renewalAt(renewed.LeaseExpiresAt)
	return nil
}

// requestAnswer is POST /v1/requests's answer, as far as Dispatch reads it.
type requestAnswer struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	Detail    *string `json:"detail"`
}

// request asks for profile alone on s, for as long as s lives.
func (c *Client) request(ctx context.Context, s *session, profile string) (requestAnswer, error) {
	object, err := record.Sign(s.key, c.broker.Raw(), record.SecretDetails([]string{profile}, nil), requestReason, "", nil, c.now())
	if err != nil {
		return requestAnswer{}, fmt.Errorf("sign the request: %w", err)
	}
	body, err := json.Marshal(map[string]string{"request": object})
	if err != nil {
		return requestAnswer{}, err
	}
	raw, err := c.sessionCall(ctx, s, http.MethodPost, "/v1/requests", body)
	if err != nil {
		return requestAnswer{}, err
	}
	var answer requestAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return requestAnswer{}, errors.New("the broker's answer to the request is not JSON")
	}
	return answer, nil
}

// cancel ends request id, which the broker holds for an approver.
func (c *Client) cancel(ctx context.Context, s *session, id string) error {
	if id == "" || url.PathEscape(id) != id {
		return errors.New("the broker named no usable request id")
	}
	_, err := c.sessionCall(ctx, s, http.MethodPost, "/v1/requests/"+id+"/cancel", nil)
	return err
}

// releaseAnswer is POST /v1/grants/{id}/values's answer, as far as Dispatch reads it.
type releaseAnswer struct {
	Values    map[string]string `json:"values"`
	ExpiresAt *time.Time        `json:"expires_at"`
	Airlock   *struct {
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Value string `json:"value"`
		} `json:"names"`
	} `json:"airlock"`
}

// release releases grant id of profile. Only the airlock's form is taken: Dispatch dials the
// proxy and trusts the certificate its own settings name, and takes the proxy's password and the
// placeholder alone from the answer.
func (c *Client) release(ctx context.Context, s *session, profile, id string) (Grant, error) {
	if url.PathEscape(id) != id {
		return Grant{}, errors.New("the broker named no usable grant id")
	}
	raw, err := c.sessionCall(ctx, s, http.MethodPost, "/v1/grants/"+id+"/values", nil)
	if err != nil {
		return Grant{}, fmt.Errorf("release the grant: %w", err)
	}
	var answer releaseAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Grant{}, errors.New("the broker's release is not JSON")
	}
	if _, handed := answer.Values[profile]; handed {
		return Grant{}, errors.New("the broker handed the value over itself, where Dispatch reaches GitHub through the airlock proxy alone")
	}
	if answer.Airlock == nil || answer.Airlock.ProxyPassword == "" || answer.Airlock.Names[profile].Value == "" {
		return Grant{}, errors.New("the broker released no placeholder behind the airlock proxy")
	}
	proxy := *c.proxy
	proxy.User = url.UserPassword(cipheraddr.AirlockProxyUser, answer.Airlock.ProxyPassword)
	grant := Grant{
		Profile:     profile,
		Placeholder: answer.Airlock.Names[profile].Value,
		proxy:       &proxy,
		caPEM:       c.caPEM,
		reuseUntil:  c.now().Add(grantReuse),
	}
	if answer.ExpiresAt != nil {
		grant.ExpiresAt = *answer.ExpiresAt
		grant.reuseUntil = minTime(grant.reuseUntil, grant.ExpiresAt)
	}
	return grant, nil
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// sessionCall is call with s's session proof.
func (c *Client) sessionCall(ctx context.Context, s *session, method, path string, body []byte) ([]byte, error) {
	return c.call(ctx, method, path, body, func(method, target string) (string, error) {
		return proof.Sign(s.key, s.enrollment, method, target, c.now())
	})
}

// Refusal is a broker answer that is not 2xx: its status and its error envelope's code as the
// broker sent them. It prints the code and the broker's words as the broker's address lets them
// print, since whoever answers at an address that carries a credential can repeat it.
type Refusal struct {
	Status int
	Code   string
	said   string
	shown  string
}

func (r *Refusal) Error() string {
	if r.Code == "" {
		return fmt.Sprintf("the broker answered HTTP %d", r.Status)
	}
	return fmt.Sprintf("the broker answered HTTP %d %s", r.Status, r.shown)
}

// notLive reports whether err is the broker's refusal of a session it no longer holds: the renew
// route's ENROLLMENT_NOT_LIVE, or every other route's PROOF_INVALID saying "not live".
func notLive(err error) bool {
	var refusal *Refusal
	return errors.As(err, &refusal) && (refusal.Code == "ENROLLMENT_NOT_LIVE" ||
		refusal.Code == "PROOF_INVALID" && strings.Contains(refusal.said, "not live"))
}

// call sends one broker call, signed by sign where it is set, and answers the body of a 2xx
// answer; any other answer is a *Refusal.
func (c *Client) call(ctx context.Context, method, path string, body []byte, sign func(method, target string) (string, error)) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, callTimeout)
	defer cancel()
	target := c.broker.Raw() + path
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, reader)
	if err != nil {
		return nil, c.broker.Error(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if sign != nil {
		signed, err := sign(method, target)
		if err != nil {
			return nil, fmt.Errorf("sign the proof: %w", err)
		}
		req.Header.Set("Proof", signed)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", method, c.broker.Call(target), c.broker.Cause(err))
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("%s %s: read the answer: %w", method, c.broker.Call(target), c.broker.Cause(err))
	}
	if resp.StatusCode/100 == 2 {
		return raw, nil
	}
	var envelope struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(raw, &envelope)
	return nil, fmt.Errorf("%s %s: %w", method, c.broker.Call(target), &Refusal{
		Status: resp.StatusCode, Code: envelope.Code, said: envelope.Error,
		shown: c.broker.Words(envelope.Code + ": " + envelope.Error),
	})
}
