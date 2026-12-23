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
	"github.com/sjawhar/envoy/internal/cipherclient"
)

const (
	GITHUB_MERGE_BOT_STAGE           = "GITHUB_MERGE_BOT_STAGE"
	GITHUB_MERGE_BOT_STAGE_WORKFLOWS = "GITHUB_MERGE_BOT_STAGE_WORKFLOWS"
	GITHUB_MERGE_BOT_LAND            = "GITHUB_MERGE_BOT_LAND"
	GITHUB_MERGE_BOT_LAND_WORKFLOWS  = "GITHUB_MERGE_BOT_LAND_WORKFLOWS"
	GITHUB_DISPATCH_CHECKS           = "GITHUB_DISPATCH_CHECKS"
	GITHUB_MERGE_WINDOW_LABEL        = "GITHUB_MERGE_WINDOW_LABEL"
)

var Profiles = []string{
	GITHUB_MERGE_BOT_STAGE, GITHUB_MERGE_BOT_STAGE_WORKFLOWS,
	GITHUB_MERGE_BOT_LAND, GITHUB_MERGE_BOT_LAND_WORKFLOWS,
	GITHUB_DISPATCH_CHECKS, GITHUB_MERGE_WINDOW_LABEL,
}

const Account = "dispatch-cipher@theorem-agent-infra.iam.gserviceaccount.com"

const SessionName = "dispatch-merge-bot"

const (
	WriterAppID          int64 = 5341240
	WriterAppSlug              = "legion-implementer"
	WriterInstallationID int64 = 177587268
)

const requestReason = "Dispatch's merge bot writes to GitHub with this profile"

const grantReuse = time.Minute

type Config struct {
	BrokerURL         string
	ProxyURL          string
	CAFile            string
	IAMCredentialsURL string
	HTTP              *http.Client
	Log               *slog.Logger
}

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
		Broker: broker, Account: Account, Session: SessionName, Reason: requestReason,
		IAMCredentialsURL: cfg.IAMCredentialsURL, HTTP: cfg.HTTP, Log: cfg.Log,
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

var ErrNoCertificate = errors.New("brokertokens: the airlock certificate file holds no PEM certificate")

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
