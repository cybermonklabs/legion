// Package brokertokens obtains GitHub tokens for Dispatch from the secrets broker.
//
// The broker serves the profiles Dispatch writes to GitHub with to one requester, dispatch-writer,
// which it maps from the identity token of the Google service account that Config.Account names:
// the deployment's own, never one written here. Dispatch's own Kubernetes ServiceAccount may mint
// that token at IAM Credentials and nothing else, so the token is the whole of what makes a
// session Dispatch's. Each profile is held behind the broker's airlock proxy: a release hands over
// a placeholder, never the token, and a GitHub call or a git push reaches GitHub only through the
// proxy, which swaps the placeholder for the token it holds.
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
)

// The broker's profiles of App 5341240 that name dispatch-writer as their requester, by the names
// its profiles file gives them. The *_WORKFLOWS profiles add workflows write, which GitHub requires
// of a push or a merge that changes a workflow file. The four GITHUB_MERGE_BOT_* names are those of
// a repository that MergeBotProfiles names no prefix for.
const (
	GITHUB_MERGE_BOT_STAGE           = "GITHUB_MERGE_BOT_STAGE"
	GITHUB_MERGE_BOT_STAGE_WORKFLOWS = "GITHUB_MERGE_BOT_STAGE_WORKFLOWS"
	GITHUB_MERGE_BOT_LAND            = "GITHUB_MERGE_BOT_LAND"
	GITHUB_MERGE_BOT_LAND_WORKFLOWS  = "GITHUB_MERGE_BOT_LAND_WORKFLOWS"
	GITHUB_DISPATCH_CHECKS           = "GITHUB_DISPATCH_CHECKS"
	GITHUB_MERGE_WINDOW_LABEL        = "GITHUB_MERGE_WINDOW_LABEL"
)

// Profiles is every profile above: the names Dispatch asks the broker for, where a repository's
// stage and land profiles take the names MergeBotProfiles.Of gives them.
var Profiles = []string{
	GITHUB_MERGE_BOT_STAGE, GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
	GITHUB_MERGE_BOT_LAND, GITHUB_MERGE_BOT_LAND_WORKFLOWS,
	GITHUB_DISPATCH_CHECKS, GITHUB_MERGE_WINDOW_LABEL,
}

// MergeBotPrefix begins the names of the stage and land profiles of a repository that
// MergeBotProfiles names no prefix for.
const MergeBotPrefix = "GITHUB_MERGE_BOT"

// MergeBotProfiles is the prefix of each repository's stage and land profiles, by its lowercased
// owner/name, as DISPATCH_MERGE_BOT_PROFILES sets it: repository R with prefix P stages with
// P_STAGE and P_STAGE_WORKFLOWS and merges with P_LAND and P_LAND_WORKFLOWS, so each repository can
// hold its own grants. A repository it does not name takes MergeBotPrefix. GITHUB_DISPATCH_CHECKS
// and GITHUB_MERGE_WINDOW_LABEL serve every repository.
type MergeBotProfiles map[string]string

// Of is repo's name of profile: one of the four GITHUB_MERGE_BOT_* profiles with repo's prefix in
// place of MergeBotPrefix, and any other profile as it is.
func (p MergeBotProfiles) Of(repo, profile string) string {
	switch profile {
	case GITHUB_MERGE_BOT_STAGE, GITHUB_MERGE_BOT_STAGE_WORKFLOWS, GITHUB_MERGE_BOT_LAND, GITHUB_MERGE_BOT_LAND_WORKFLOWS:
	default:
		return profile
	}
	prefix, ok := p[strings.ToLower(repo)]
	if !ok {
		return profile
	}
	return prefix + strings.TrimPrefix(profile, MergeBotPrefix)
}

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

const requestReason = "Dispatch's merge bot writes to GitHub with this profile"

const grantReuse = time.Minute

// Config is one Client.
type Config struct {
	BrokerURL         string
	ProxyURL          string
	CAFile            string
	Account           string
	IAMCredentialsURL string
	HTTP              *http.Client
	Log               *slog.Logger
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

	held   chan struct{}
	grants map[string]Grant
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
	broker := cipheraddr.New(cipherclient.WithoutTrailingSlashes(strings.TrimSpace(cfg.BrokerURL)))
	session, err := cipherclient.NewAccountSession(cipherclient.AccountSessionConfig{
		Broker: broker, Account: strings.TrimSpace(cfg.Account), Session: SessionName, Reason: requestReason,
		IAMCredentialsURL: cfg.IAMCredentialsURL, HTTP: overHTTP1(cfg.HTTP), Log: cfg.Log,
	})
	if err != nil {
		return nil, err
	}
	return &Client{
		broker:  broker,
		session: session,
		proxy:   proxy,
		caPEM:   caPEM,
		roots:   roots,
		now:     time.Now,
		log:     cfg.Log,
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
	// arch: sends id=dispatch-broker-github in="Dispatch server" to="Secrets broker" via="HTTP or HTTPS, and an HTTP proxy (forward or CONNECT)" crosses="GitHub credential profile requests and GitHub calls carried by Airlock" direction="two-way" when="DISPATCH_MERGE_BOT_MODES or DISPATCH_MERGE_WINDOW_CI_GATE"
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

func (c *Client) grantOf(profile string, release cipherclient.AirlockRelease) Grant {
	proxy := *c.proxy
	proxy.User = url.UserPassword(cipheraddr.AirlockProxyUser, release.ProxyPassword)
	grant := Grant{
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
