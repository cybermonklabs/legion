// Package brokertokens obtains GitHub tokens for Dispatch from the secrets broker.
//
// The broker serves the profiles Dispatch writes to GitHub with to one requester, dispatch-writer,
// which it maps from the identity token of Account. Dispatch's own Kubernetes ServiceAccount may
// mint that token at IAM Credentials and nothing else, so the token is the whole of what makes a
// session Dispatch's. Each profile is held behind the broker's airlock proxy: a release hands over
// a placeholder, never the token, and a GitHub call or a git push reaches GitHub only through the
// proxy, which swaps the placeholder for the token it holds. NewPod opens the same client on the
// session of a pod's own projected ServiceAccount token, for a service the broker binds to that
// ServiceAccount rather than to dispatch-writer.
package brokertokens

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/github"
)

// The broker's profiles of App 5341240 on cybermonklabs/legion that name dispatch-writer as their
// requester, by the names its profiles file gives them. The *_WORKFLOWS profiles add workflows
// write, which GitHub requires of a push or a merge that changes a workflow file.
const (
	GITHUB_MERGE_BOT_STAGE           = "GITHUB_MERGE_BOT_STAGE"
	GITHUB_MERGE_BOT_STAGE_WORKFLOWS = "GITHUB_MERGE_BOT_STAGE_WORKFLOWS"
	GITHUB_MERGE_BOT_LAND            = "GITHUB_MERGE_BOT_LAND"
	GITHUB_MERGE_BOT_LAND_WORKFLOWS  = "GITHUB_MERGE_BOT_LAND_WORKFLOWS"
	GITHUB_DISPATCH_CHECKS           = "GITHUB_DISPATCH_CHECKS"
	GITHUB_MERGE_WINDOW_LABEL        = "GITHUB_MERGE_WINDOW_LABEL"
)

// Profiles is every profile above: the one list of the names Dispatch asks the broker for.
var Profiles = []string{
	GITHUB_MERGE_BOT_STAGE, GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
	GITHUB_MERGE_BOT_LAND, GITHUB_MERGE_BOT_LAND_WORKFLOWS,
	GITHUB_DISPATCH_CHECKS, GITHUB_MERGE_WINDOW_LABEL,
}

// Account is the service account whose identity token Dispatch trades.
const Account = github.BrokerAccount

// SessionName is the session every trade of Dispatch's names. The broker's entry for a VM service
// fixes no session, and refuses a machine's trade that names none.
const SessionName = "dispatch-merge-bot"

// WriterAppID and WriterAppSlug name App 5341240, legion-implementer, whose installation token
// each of the profiles above holds: GitHub names it as the actor of every push, check run and
// merge made with one of them. WriterInstallationID is that App's installation on cybermonklabs,
// whose rate budget every profile spends, as `GET /orgs/cybermonklabs/installations` names it.
// Dispatch holds no JWT of that App, which GitHub requires to read the id, so it is written here.
// A reinstall gives the App a new id; until this changes with it, the writes' calls are counted
// under the old installation and share a rate-limit hold under the old scope, and each write still
// goes out with its grant as before.
const (
	WriterAppID          int64 = 5341240
	WriterAppSlug              = "legion-implementer"
	WriterInstallationID int64 = 177587268
)

// requestReason is the reason each request signs, which the broker records beside the grant.
const requestReason = "Dispatch's merge bot writes to GitHub with this profile"

// grantReuse is how long a released grant answers again without asking the broker: a grant the
// broker ended, or one whose session lapsed, is asked for again within this window.
const grantReuse = time.Minute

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
	// Log reports registration, failed renewal, and stale-policy retries. Nil is slog.Default().
	Log *slog.Logger
}

// Client holds Dispatch's session at the broker and the grants released on it.
type Client struct {
	broker  cipheraddr.Address
	session *cipherclient.AccountSession
	proxy   *url.URL
	caPEM   []byte
	roots   *x509.CertPool
	now     func() time.Time
	log     *slog.Logger

	// held is a lock of one slot, taken across a Grant's request and release at the broker, so a
	// Grant waits for it only while its own context lives.
	held   chan struct{}
	grants map[string]Grant
}

// New is the client cfg describes. It refuses a configuration that could never release a grant,
// and reads CAFile now, so a deployment that names no certificate is refused at boot.
func New(cfg Config) (*Client, error) {
	return open(cfg.BrokerURL, cfg.ProxyURL, cfg.CAFile, cfg.Log, func(broker cipheraddr.Address) cipherclient.AccountSessionConfig {
		return cipherclient.AccountSessionConfig{
			Broker: broker, Account: Account, Session: SessionName, Reason: requestReason,
			IAMCredentialsURL: cfg.IAMCredentialsURL, HTTP: cfg.HTTP, Log: cfg.Log,
		}
	})
}

// PodConfig is one Client on a pod's own session.
type PodConfig struct {
	// BrokerURL is the broker's base URL.
	BrokerURL string
	// Token is the pod's projected ServiceAccount token, which logs the pod in.
	Token cipherclient.ProjectedToken
	// Service is the broker service the pod logs in as.
	Service string
	// Reason is the reason each request signs.
	Reason string
	// ProxyURL is the airlock proxy every call with a grant goes through.
	ProxyURL string
	// CAFile is the airlock authority's certificate.
	CAFile string
	// HTTP is the client the broker calls go out on; nil is http.DefaultClient.
	HTTP *http.Client
	// Log reports registration, failed renewal, and stale-policy retries. Nil is slog.Default().
	Log *slog.Logger
}

// NewPod is the client cfg describes, with New's refusals and the pod session's own.
func NewPod(cfg PodConfig) (*Client, error) {
	return open(cfg.BrokerURL, cfg.ProxyURL, cfg.CAFile, cfg.Log, func(broker cipheraddr.Address) cipherclient.AccountSessionConfig {
		return cipherclient.AccountSessionConfig{
			Broker: broker, PodToken: cfg.Token, PodService: cfg.Service, Reason: cfg.Reason, HTTP: cfg.HTTP, Log: cfg.Log,
		}
	})
}

func open(brokerURL, proxyURL, caFile string, log *slog.Logger, session func(cipheraddr.Address) cipherclient.AccountSessionConfig) (*Client, error) {
	switch {
	case strings.TrimSpace(brokerURL) == "":
		return nil, errors.New("brokertokens: no broker URL")
	case strings.TrimSpace(proxyURL) == "":
		return nil, errors.New("brokertokens: no airlock proxy URL")
	case strings.TrimSpace(caFile) == "":
		return nil, errors.New("brokertokens: no airlock certificate file")
	}
	proxy, err := url.Parse(strings.TrimSpace(proxyURL))
	if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Host == "" || proxy.User != nil {
		return nil, errors.New("brokertokens: the airlock proxy URL is no absolute http(s) URL with a host and no user")
	}
	caPEM, roots, err := ReadCertificates(caFile)
	if err != nil {
		return nil, err
	}
	broker := cipheraddr.New(cipherclient.WithoutTrailingSlashes(strings.TrimSpace(brokerURL)))
	opened, err := cipherclient.NewAccountSession(session(broker))
	if err != nil {
		return nil, err
	}
	return &Client{
		broker:  broker,
		session: opened,
		proxy:   proxy,
		caPEM:   caPEM,
		roots:   roots,
		now:     time.Now,
		log:     log,
		held:    make(chan struct{}, 1),
		grants:  map[string]Grant{},
	}, nil
}

// ErrNoCertificate is ReadCertificates' refusal of a file that holds no PEM certificate.
var ErrNoCertificate = errors.New("brokertokens: the airlock certificate file holds no PEM certificate")

// ReadCertificates is the PEM certificates path holds, as read and as a pool. A file that cannot
// be read, or that holds none (ErrNoCertificate), is refused, naming neither the path nor its
// content.
func ReadCertificates(path string) ([]byte, *x509.CertPool, error) {
	pemBytes, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, errors.New("brokertokens: the airlock certificate file cannot be read")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pemBytes) {
		return nil, nil, ErrNoCertificate
	}
	return pemBytes, roots, nil
}

// Grant is profile's grant on Dispatch's session: the one released within grantReuse, or a new
// request and release. A request the broker denies, or holds for an approver, is an error naming
// the profile and the broker's reason; one held for an approver is cancelled, since Dispatch
// waits for nobody. A call that registered a session drops every grant held, since they ended
// with the session before it. A Grant waits for another only while its own ctx lives.
func (c *Client) Grant(ctx context.Context, profile string) (Grant, error) {
	select {
	case c.held <- struct{}{}:
	case <-ctx.Done():
		return Grant{}, fmt.Errorf("the broker at %s released no grant of %s: wait for another call's grant: %w", c.broker, profile, ctx.Err())
	}
	defer func() { <-c.held }()
	if held, ok := c.grants[profile]; ok && c.now().Before(held.reuseUntil) {
		return held, nil
	}
	delete(c.grants, profile)
	release, err := c.session.AirlockGrant(ctx, profile)
	if release.Registered {
		clear(c.grants)
	}
	if err != nil {
		return Grant{}, fmt.Errorf("the broker at %s released no grant of %s: %w", c.broker, profile, err)
	}
	grant := c.grantOf(profile, release)
	c.grants[profile] = grant
	return grant, nil
}

// grantOf is profile's release as a Grant: the airlock proxy of Dispatch's own settings with the
// release's password, and the authority of Dispatch's own certificate file. It answers again until
// grantReuse has passed or the grant ends, whichever comes first.
func (c *Client) grantOf(profile string, release cipherclient.AirlockRelease) Grant {
	proxy := *c.proxy
	proxy.User = url.UserPassword(cipheraddr.AirlockProxyUser, release.ProxyPassword)
	grant := Grant{
		ID:          release.GrantID,
		Profile:     profile,
		Placeholder: release.Placeholder,
		ExpiresAt:   release.ExpiresAt,
		proxy:       &proxy,
		caPEM:       c.caPEM,
		reuseUntil:  c.now().Add(grantReuse),
	}
	if !release.ExpiresAt.IsZero() && release.ExpiresAt.Before(grant.reuseUntil) {
		grant.reuseUntil = release.ExpiresAt
	}
	return grant
}
