package githubapp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

var (
	ErrNoAppKey                    = errors.New("the app has no private key configured")
	ErrNoInstallation              = errors.New("the GitHub App is not installed")
	ErrInstallationSuspended       = errors.New("the GitHub App installation is suspended")
	ErrInstallationListingTooLarge = errors.New("GitHub App installation listing is too large")
	ErrNoContentsRead              = errors.New("the installation lacks Contents: read")
	ErrNoActionsRead               = errors.New("the installation lacks Actions: read")
	ErrNoPullRequestsRead          = errors.New("the installation lacks Pull requests: read")
	ErrNoBranch                    = errors.New("the branch does not exist")
	ErrTreeTruncated               = errors.New("the directory tree is too large for the GitHub tree API")
	ErrRepositoryUnreadable        = errors.New("the GitHub App cannot read the repository")
)

const (
	responseLimit     = 1 << 20
	blobResponseLimit = 2 << 20
)

const (
	mediaTypeJSON = "application/vnd.github+json"
	mediaTypeSHA  = "application/vnd.github.sha"
)

var RequestTimeout = 20 * time.Second

const LimitRecordTimeout = 5 * time.Second

func (c *Client) limitRecordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.limitClock.WithTimeout(context.WithoutCancel(ctx), LimitRecordTimeout)
}

func (c *Client) limitWait(ctx context.Context, scope string, read limitRead) (time.Duration, time.Time, error) {
	bounded, cancel := clock.Real().WithTimeout(ctx, LimitRecordTimeout)
	defer cancel()
	return read(c.limits, bounded, scope)
}

type limitRead func(Limits, context.Context, string) (time.Duration, time.Time, error)

type ResponseTooLargeError struct {
	Limit    int64
	Endpoint string
}

func (err *ResponseTooLargeError) Error() string {
	if err.Endpoint != "" {
		return fmt.Sprintf("GitHub response body of %s exceeds the %d-byte limit", err.Endpoint, err.Limit)
	}
	return fmt.Sprintf("GitHub response body exceeds the %d-byte limit", err.Limit)
}

const defaultBase = "https://api.github.com"

const tokenExpirySlack = 5 * time.Minute

var readPermissions = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read",
	"metadata": "read", "pull_requests": "read", "statuses": "read",
}

type Installation struct {
	ID           int64
	AppID        int64
	AppSlug      string
	Permissions  auth.AppPerms
	Granted      map[string]string
	AccountLogin string
	SuspendedAt  time.Time
}

func (i Installation) Live() bool { return i.SuspendedAt.IsZero() }

type Source struct {
	InstallationID int64
	AppSlug        string
}

type cachedToken struct {
	token       string
	expires     time.Time
	permissions auth.AppPerms
}

type mintedToken struct {
	installation int64
	expires      time.Time
}

type ttlCache[K comparable, V any] struct {
	ttl   time.Duration
	now   func() time.Time
	bound func(ctx context.Context, calls int) (context.Context, context.CancelFunc)
	mu    sync.Mutex
	items map[K]ttlCacheEntry[V]
	group singleflight.Group
}

type ttlCacheEntry[V any] struct {
	value V
	at    time.Time
}

func newTTLCache[K comparable, V any](ttl time.Duration, now func() time.Time, bound func(ctx context.Context, calls int) (context.Context, context.CancelFunc)) *ttlCache[K, V] {
	return &ttlCache[K, V]{ttl: ttl, now: now, bound: bound, items: map[K]ttlCacheEntry[V]{}}
}

func (c *ttlCache[K, V]) fresh(key K) (V, bool) {
	c.mu.Lock()
	entry, ok := c.items[key]
	c.mu.Unlock()
	if ok && c.now().Sub(entry.at) < c.ttl {
		return entry.value, true
	}
	var zero V
	return zero, false
}

func (c *ttlCache[K, V]) remember(key K, value V) {
	c.mu.Lock()
	c.items[key] = ttlCacheEntry[V]{value: value, at: c.now()}
	c.mu.Unlock()
}

func (c *ttlCache[K, V]) get(ctx context.Context, key K, calls int, fetch func(context.Context) (V, error)) (V, error) {
	var zero V
	if value, ok := c.fresh(key); ok {
		return value, nil
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	results := c.group.DoChan(fmt.Sprintf("%t:%v", restRequestPermit(ctx) != nil, key), func() (any, error) {
		if value, ok := c.fresh(key); ok {
			return value, nil
		}
		shared, cancel := c.bound(context.WithoutCancel(ctx), calls)
		defer cancel()
		fetched, err := fetch(shared)
		if err != nil {
			if shared.Err() != nil {
				err = fmt.Errorf("the shared GitHub lookup %v ran past its own deadline: %w", key, err)
			}
			return nil, err
		}
		c.remember(key, fetched)
		return fetched, nil
	})
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case result := <-results:
		if result.Err != nil {
			return zero, result.Err
		}
		return result.Val.(V), nil
	}
}

func (c *ttlCache[K, V]) forget(key K) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

type Limits interface {
	Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	Record(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
	RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
	Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
}

func (c *Client) reportHold(limit ratelimit.Limit, struck int) {
	held, ok := c.heldScope(limit.Scope)
	if !ok {
		return
	}
	if !limit.RESTOnly || held.Stops != githubrate.StopsAll {
		c.addHold(limit, held, struck)
		return
	}
	resources := []string{githubrate.Core}
	if held.Kind == githubrate.ScopeInstallation {
		resources = append(resources, searchResource, codeSearchResource)
	}
	for _, resource := range resources {
		one, named := held, limit
		one.Stops, one.StopsName = githubrate.StopsResource, resource
		named.Scope = limit.Scope + "/" + resource
		c.addHold(named, one, struck)
	}
}

func (c *Client) ReportCallerHold(caller string) func(limit ratelimit.Limit, struck int) {
	return func(limit ratelimit.Limit, struck int) {
		held, _ := c.heldScope(c.appScope)
		held.Stops, held.StopsName = githubrate.StopsCaller, caller
		c.addHold(limit, held, struck)
	}
}

func (c *Client) addHold(limit ratelimit.Limit, held ratelimit.Held, struck int) {
	if c == nil || c.rate == nil {
		return
	}
	if holds := c.rate.Accumulator(); holds != nil {
		holds.AddHold(held.Key, ratelimit.HoldOf(limit, held, struck))
	}
}

func (c *Client) heldScope(scope string) (ratelimit.Held, bool) {
	if scope == c.appScope || (scope == GraphQLScope && c.appScope == AppScope) {
		held := ratelimit.Held{Key: githubrate.AppKey(c.rateApp), Kind: githubrate.ScopeApp, ID: c.rateApp, Stops: githubrate.StopsAll}
		if scope == GraphQLScope {
			held.Stops, held.StopsName = githubrate.StopsResource, githubrate.GraphQL
		}
		return held, true
	}
	rest, graphQL := strings.CutPrefix(scope, graphQLScopePrefix)
	var held ratelimit.Held
	if id, ok := strings.CutPrefix(rest, installationScopePrefix); ok {
		held = ratelimit.Held{Key: id, Kind: githubrate.ScopeInstallation, ID: id, Stops: githubrate.StopsAll}
	} else if id, ok := strings.CutPrefix(rest, userScopePrefix); ok {
		held = ratelimit.Held{Key: githubrate.None, Kind: githubrate.ScopeUser, ID: id, Stops: githubrate.StopsAll}
	} else {
		return ratelimit.Held{}, false
	}
	if graphQL {
		held.Stops, held.StopsName = githubrate.StopsResource, githubrate.GraphQL
	}
	return held, true
}

const (
	installationScopePrefix = "installation:"
	userScopePrefix         = "user:"
	graphQLScopePrefix      = "graphql:"
)

type graphQLSlots interface {
	TakeGraphQLSlot(ctx context.Context, installation int64, bulk bool) (release func(), err error)
}

const AppScope = "app"

func AppIDScope(id int64) string { return "app:" + strconv.FormatInt(id, 10) }

func InstallationScope(id int64) string { return installationScopePrefix + strconv.FormatInt(id, 10) }

const GraphQLScope = "graphql"

func GraphQLInstallationScope(id int64) string { return graphQLScope(InstallationScope(id)) }

func UserScope(id int64) string { return userScopePrefix + strconv.FormatInt(id, 10) }

func GraphQLUserScope(id int64) string { return graphQLScope(UserScope(id)) }

type Credential struct {
	token string
	user  int64
}

func InstallationCredential(token string) Credential { return Credential{token: token} }

func UserCredential(token string, githubUserID int64) Credential {
	return Credential{token: token, user: githubUserID}
}

func (as Credential) GitHubUserID() int64 { return as.user }

func (c *Client) scopeOf(as Credential) string {
	if as.user != 0 {
		return UserScope(as.user)
	}
	return c.TokenScope(as.token)
}

func (c *Client) bearer(as Credential) string {
	if as.user != 0 {
		c.rate.RegisterUser(as.token)
	}
	return as.token
}

func graphQLScope(installation string) string {
	if installation == "" {
		return GraphQLScope
	}
	return graphQLScopePrefix + installation
}

type Option func(*Client)

func WithLimits(limits Limits) Option {
	return func(c *Client) { c.limits = limits }
}

func WithAppIDScope(id int64) Option {
	return func(c *Client) { c.appScope = AppIDScope(id) }
}

func WithRateCounter(counter *githubrate.Counter) Option {
	return func(c *Client) { c.rate = counter }
}

func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.http = httpClient }
}

func WithRateLimitClock(c clock.Clock) Option {
	return func(client *Client) { client.limitClock = c }
}

func WithRequestTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.requestTimeout = timeout }
}

func WithRequestDeadline(deadline clock.Deadline) Option {
	return func(c *Client) { c.requestDeadline = deadline }
}

type Client struct {
	app              auth.AppConfig
	key              *rsa.PrivateKey
	base             string
	http             *http.Client
	now              func() time.Time
	apiOrigin        *url.URL
	rest             *github.Client
	repositoryTokens RepositoryTokenSource
	limits           Limits
	rate             *githubrate.Counter
	rateApp          string
	limitClock       clock.Clock
	appScope         string
	requestTimeout   time.Duration
	requestDeadline  clock.Deadline

	mu                sync.Mutex
	tokens            map[int64]cachedToken
	installationOf    map[string]mintedToken
	repositories      *ttlCache[string, int64]
	installations     *ttlCache[string, []Installation]
	grants            *ttlCache[int64, map[string]string]
	installationRepos *ttlCache[int64, []string]
}

func (c *Client) RequestDeadline() clock.Deadline {
	if c == nil {
		return clock.Deadline{}
	}
	return c.requestDeadline
}

func (c *Client) callTimeout() time.Duration {
	if c.requestTimeout > 0 {
		return c.requestTimeout
	}
	return RequestTimeout
}

const (
	installationLookupCalls       = 1
	listingDeadlinePages          = 21
	installationListCalls         = listingDeadlinePages
	installationRepositoriesCalls = installationLookupCalls + 1 + listingDeadlinePages
)

func (c *Client) sharedFetchTimeout(calls int) time.Duration {
	return time.Duration(calls)*(LimitRecordTimeout+c.callTimeout()) + LimitRecordTimeout
}

func (c *Client) sharedFetchContext(ctx context.Context, calls int) (context.Context, context.CancelFunc) {
	return c.requestDeadline.WithTimeout(clock.Real(), ctx, c.sharedFetchTimeout(calls))
}

const installationsCacheKey = "installations"

const installationsCacheTTL = 10 * time.Minute

func New(app *auth.AppConfig, base string, options ...Option) (*Client, error) {
	if app == nil || app.PEM == "" {
		return nil, nil
	}
	key, err := githubappjwt.ParseKey(app.PEM)
	if err != nil {
		return nil, fmt.Errorf("parse GitHub App private key: %w", err)
	}
	if base == "" {
		base = defaultBase
	}
	c := &Client{
		app:            *app,
		key:            key,
		base:           strings.TrimSuffix(base, "/"),
		now:            time.Now,
		rateApp:        app.ClientID,
		limitClock:     clock.Real(),
		appScope:       AppScope,
		tokens:         map[int64]cachedToken{},
		installationOf: map[string]mintedToken{},
	}
	if app.ID > 0 {
		c.rateApp = strconv.FormatInt(app.ID, 10)
	}
	if err := c.configureREST(options); err != nil {
		return nil, err
	}
	nowFunc := func() time.Time { return c.now() }
	c.repositories = newTTLCache[string, int64](installationsCacheTTL, nowFunc, c.sharedFetchContext)
	c.installations = newTTLCache[string, []Installation](installationsCacheTTL, nowFunc, c.sharedFetchContext)
	c.grants = newTTLCache[int64, map[string]string](installationsCacheTTL, nowFunc, c.sharedFetchContext)
	c.installationRepos = newTTLCache[int64, []string](installationsCacheTTL, nowFunc, c.sharedFetchContext)
	return c, nil
}

type RepositoryTokenSource func(ctx context.Context, owner, repo string) (token string, installationID int64, expiresAt time.Time, err error)

func NewRepositoryReader(base string, source RepositoryTokenSource, options ...Option) (*Client, error) {
	if source == nil {
		return nil, errors.New("GitHub repository reader needs an installation token source")
	}
	if base == "" {
		base = defaultBase
	}
	c := &Client{
		base:             strings.TrimSuffix(base, "/"),
		now:              time.Now,
		limitClock:       clock.Real(),
		appScope:         AppScope,
		installationOf:   map[string]mintedToken{},
		repositoryTokens: source,
	}
	if err := c.configureREST(options); err != nil {
		return nil, err
	}
	return c, nil
}

func (c *Client) configureREST(options []Option) error {
	for _, option := range options {
		option(c)
	}
	if c.http == nil {
		c.http = &http.Client{Transport: ownTransport()}
	}
	if err := c.buildREST(); err != nil {
		return fmt.Errorf("configure GitHub REST client: %w", err)
	}
	return nil
}

func NewCancelClient(app *auth.AppConfig, base string, options ...Option) (*CancelClient, error) {
	if app == nil || app.ClientID == "" || app.PEM == "" || app.ID <= 0 {
		return nil, errors.New("the merge-group cancel App needs its client ID, its private key and its numeric App ID")
	}
	client, err := New(app, base, append(options, WithAppIDScope(app.ID))...)
	if err != nil {
		return nil, err
	}
	return &CancelClient{client: client, tokens: map[cancelTokenKey]cancelToken{}}, nil
}

func ownTransport() http.RoundTripper {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		return base.Clone()
	}
	return http.DefaultTransport
}

func (c *Client) appJWT() (string, error) {
	if c == nil || c.key == nil {
		return "", ErrNoAppKey
	}
	token, err := githubappjwt.Sign(c.app.ClientID, c.key, c.now())
	if err == nil {
		c.rate.RegisterApp(token)
	}
	return token, err
}

func (c *Client) Installation(ctx context.Context, owner, repo string) (Installation, error) {
	installation, err := c.installation(ctx, owner, repo)
	if err != nil {
		return Installation{}, err
	}
	if installation.Permissions.Contents != "read" && installation.Permissions.Contents != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoContentsRead, owner, repo)
	}
	return installation, nil
}

func (c *Client) DeliveryPermissions(ctx context.Context, owner, repo string) (Installation, error) {
	installation, err := c.installation(ctx, owner, repo)
	if err != nil {
		return Installation{}, err
	}
	if installation.Permissions.Actions != "read" && installation.Permissions.Actions != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoActionsRead, owner, repo)
	}
	if installation.Permissions.PullRequests != "read" && installation.Permissions.PullRequests != "write" {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoPullRequestsRead, owner, repo)
	}
	return installation, nil
}

func (c *Client) Installed(ctx context.Context, owner, repo string) (bool, error) {
	if _, err := c.installation(ctx, owner, repo); err != nil {
		if errors.Is(err, ErrNoInstallation) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}

func (c *Client) installation(ctx context.Context, owner, repo string) (Installation, error) {
	if c == nil {
		return Installation{}, ErrNoAppKey
	}
	jwt, err := c.appJWT()
	if err != nil {
		return Installation{}, err
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) + "/installation"
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
	if err != nil {
		return Installation{}, err
	}
	if status == http.StatusNotFound {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrNoInstallation, owner, repo)
	}
	if err := checkStatus(status, body); err != nil {
		return Installation{}, fmt.Errorf("GET %s: %w", ShownBody(target), err)
	}
	var payload installationPayload
	if err := json.Unmarshal(body, &payload); err != nil {
		return Installation{}, fmt.Errorf("decode installation: %w", ShownErr(err))
	}
	installation := payload.installation()
	if !installation.Live() {
		return Installation{}, fmt.Errorf("%w on %s/%s", ErrInstallationSuspended, owner, repo)
	}
	c.grants.remember(installation.ID, installation.Granted)
	return installation, nil
}

func (c *Client) installationID(ctx context.Context, owner, repo string) (int64, error) {
	if c == nil || c.key == nil {
		return 0, ErrNoAppKey
	}
	return readInstallation(ctx, c.repositories, owner+"/"+repo, func(ctx context.Context) (int64, error) {
		installation, err := c.installation(ctx, owner, repo)
		return installation.ID, err
	})
}

type installationPayload struct {
	ID      int64  `json:"id"`
	AppID   int64  `json:"app_id"`
	AppSlug string `json:"app_slug"`
	Account struct {
		Login string `json:"login"`
	} `json:"account"`
	Permissions installationPermissions `json:"permissions"`
	SuspendedAt time.Time               `json:"suspended_at"`
}

func (p installationPayload) installation() Installation {
	return Installation{
		ID: p.ID, AppID: p.AppID, AppSlug: p.AppSlug, Permissions: p.Permissions.read,
		Granted: p.Permissions.granted(), SuspendedAt: p.SuspendedAt,
	}
}

type installationPermissions struct {
	read  auth.AppPerms
	named map[string]string
}

func (p *installationPermissions) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.read); err != nil {
		return err
	}
	var named map[string]any
	if err := json.Unmarshal(data, &named); err != nil {
		return err
	}
	p.named = make(map[string]string, len(named))
	for permission, access := range named {
		if access, ok := access.(string); ok {
			p.named[permission] = access
		}
	}
	return nil
}

func (p installationPermissions) granted() map[string]string {
	if p.named == nil {
		return map[string]string{}
	}
	return p.named
}

const maxInstallationEntries = 100_000

const installationListingPages = maxInstallationEntries/installationsPerPage + 1

var (
	errInstallationPages           = fmt.Errorf("%w: the App's installations did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
	errInstallationRepositoryPages = fmt.Errorf("%w: the installation's repositories did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
)

const installationsPerPage = 100

func (c *Client) ListInstallations(ctx context.Context) ([]Installation, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installations.get(ctx, installationsCacheKey, installationListCalls, c.listInstallations)
}

func (c *Client) ReadInstallations(ctx context.Context) ([]Installation, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	return c.listInstallations(ctx)
}

func (c *Client) listInstallations(ctx context.Context) ([]Installation, error) {
	jwt, err := c.appJWT()
	if err != nil {
		return nil, err
	}
	var installations []Installation
	walk := pageWalk{perPage: installationsPerPage, maxPages: installationListingPages, capped: errInstallationPages}
	err = c.walkPages("/app/installations", walk, func(target string, page int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, jwt, target, restOptions{scope: c.appScope}, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list installations (page %d): %w", page, err)
		}
		var payload []installationPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, false, fmt.Errorf("decode installations (page %d): %w", page, ShownErr(err))
		}
		if len(payload) > maxInstallationEntries-len(installations) {
			return nil, false, fmt.Errorf("%w: the App has more than %d installations", ErrInstallationListingTooLarge, maxInstallationEntries)
		}
		for _, entry := range payload {
			installation := entry.installation()
			installation.AccountLogin = entry.Account.Login
			installations = append(installations, installation)
		}
		return response, len(payload) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	for _, installation := range installations {
		if installation.Live() {
			c.grants.remember(installation.ID, installation.Granted)
		}
	}
	return installations, nil
}

func (c *Client) AppIdentity(ctx context.Context) (id int64, slug string, err error) {
	if c == nil {
		return 0, "", ErrNoAppKey
	}
	jwt, err := c.appJWT()
	if err != nil {
		return 0, "", err
	}
	target := c.base + "/app"
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
	if err != nil {
		return 0, "", err
	}
	if err := checkStatus(status, body); err != nil {
		return 0, "", fmt.Errorf("GET %s: %w", target, err)
	}
	var payload struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return 0, "", fmt.Errorf("decode the App: %w", ShownErr(err))
	}
	if payload.ID <= 0 || payload.Slug == "" {
		return 0, "", fmt.Errorf("GET %s answered no App id or slug", target)
	}
	return payload.ID, payload.Slug, nil
}

func (c *Client) RepositoryToken(ctx context.Context, owner, repo string) (string, error) {
	if c != nil && c.repositoryTokens != nil {
		token, installation, expiry, err := c.repositoryTokens(ctx, owner, repo)
		if err != nil {
			return "", err
		}
		if token == "" || installation <= 0 || !expiry.After(c.now()) {
			return "", errors.New("the repository token source returned no live installation token")
		}
		c.mu.Lock()
		if previous, ok := c.installationOf[token]; !ok || previous.installation != installation || !previous.expires.Equal(expiry) {
			c.rememberTokenLocked(token, installation, expiry)
		}
		c.mu.Unlock()
		return token, nil
	}
	token, _, err := c.RepositoryTokenWithStatuses(ctx, owner, repo)
	return token, err
}

func (c *Client) RepositoryTokenWithStatuses(ctx context.Context, owner, repo string) (string, bool, error) {
	if c == nil {
		return "", false, ErrNoAppKey
	}
	name := owner + "/" + repo
	installationID, err := c.installationID(ctx, owner, repo)
	if err != nil {
		return "", false, err
	}
	minted, err := c.token(ctx, installationID)
	if err != nil {
		var refused *restPermitRefusal
		if !errors.As(err, &refused) {
			c.repositories.forget(name)
		}
		return "", false, err
	}
	return minted.token, minted.permissions.Statuses == "read", nil
}

const installationRepositoriesPerPage = 100

func (c *Client) ListInstallationRepositoriesByID(ctx context.Context, installationID int64) ([]string, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installationRepos.get(ctx, installationID, installationRepositoriesCalls, func(ctx context.Context) ([]string, error) {
		return c.ReadInstallationRepositoriesByID(ctx, installationID)
	})
}

func (c *Client) ReadInstallationRepositoriesByID(ctx context.Context, installationID int64) ([]string, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	token, err := c.Token(ctx, installationID)
	if err != nil {
		return nil, fmt.Errorf("mint token for installation %d: %w", installationID, err)
	}
	return listInstallationRepositories(ctx, c, token)
}

func listInstallationRepositories(ctx context.Context, c *Client, token string) ([]string, error) {
	var names []string
	walk := pageWalk{perPage: installationRepositoriesPerPage, maxPages: installationListingPages, capped: errInstallationRepositoryPages}
	err := c.walkPages("/installation/repositories", walk, func(target string, page int) (*github.Response, bool, error) {
		body, status, _, response, err := c.readListPage(ctx, token, target, restOptions{scope: c.TokenScope(token)}, nil)
		if err == nil {
			err = checkStatus(status, body)
		}
		if err != nil {
			return nil, false, fmt.Errorf("list installation repositories (page %d): %w", page, err)
		}
		var payload struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, false, fmt.Errorf("decode installation repositories (page %d): %w", page, ShownErr(err))
		}
		if len(payload.Repositories) > maxInstallationEntries-len(names) {
			return nil, false, fmt.Errorf("%w: installation covers more than %d repositories", ErrInstallationListingTooLarge, maxInstallationEntries)
		}
		for _, repository := range payload.Repositories {
			names = append(names, repository.FullName)
		}
		return response, len(payload.Repositories) == 0, nil
	})
	if err != nil {
		return nil, err
	}
	return names, nil
}

func (c *Client) Read(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	return c.ReadWithin(ctx, token, path, responseLimit)
}

func (c *Client) ReadWithin(ctx context.Context, token, path string, limit int64) ([]byte, int, http.Header, error) {
	return c.ReadConditionalWithin(ctx, token, path, "", limit)
}

func (c *Client) ReadConditionalWithin(ctx context.Context, token, path, etag string, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{scope: c.TokenScope(token), etag: etag, limit: limit, raw: true})
}

func (c *Client) GraphQL(ctx context.Context, token string, query string, variables map[string]any) ([]byte, int, http.Header, error) {
	body, status, header, _, err := c.GraphQLTimed(ctx, token, query, variables, GraphQLTargeted)
	return body, status, header, err
}

type GraphQLLane bool

const (
	GraphQLTargeted GraphQLLane = false
	GraphQLBulk     GraphQLLane = true
)

type GraphQLTimes struct {
	GitHub time.Duration
	Wait   time.Duration
	Sent   bool
}

func (c *Client) GraphQLTimed(ctx context.Context, token, query string, variables map[string]any, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	return c.graphQLAs(ctx, InstallationCredential(token), query, variables, responseLimit, lane)
}

func (c *Client) graphQLAs(ctx context.Context, as Credential, query string, variables map[string]any, limit int64, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	var times GraphQLTimes
	if c == nil {
		return nil, 0, nil, times, ErrNoAppKey
	}
	payload, err := json.Marshal(map[string]any{"query": query, "variables": variables})
	if err != nil {
		return nil, 0, nil, times, fmt.Errorf("encode GraphQL request: %w", err)
	}
	var installation string
	var installationID int64
	if as.user != 0 {
		installation = UserScope(as.user)
	} else if token, ok := c.mintedToken(as.token); ok {
		installationID = token.installation
		installation = InstallationScope(installationID)
	}
	graphQL := graphQLScope(installation)
	scopes := []string{GraphQLScope, graphQL}
	if as.user != 0 {
		scopes = []string{graphQL}
	}
	if held := c.heldGraphQL(ctx, scopes); held != nil {
		noteFailure(ctx, held)
		c.countRefused(ctx, held.Scope, "Bearer "+as.token, githubrate.GraphQL)
		return nil, 0, nil, times, held
	}
	if slots, ok := c.limits.(graphQLSlots); ok && installationID != 0 {
		waitCtx, cancel := c.requestDeadline.WithTimeout(clock.Real(), ctx, c.callTimeout())
		began := c.limitClock.Now()
		release, err := slots.TakeGraphQLSlot(waitCtx, installationID, bool(lane))
		times.Wait = c.limitClock.Now().Sub(began)
		cancel()
		if err != nil {
			err = fmt.Errorf("wait for installation %d's GraphQL slot: %w", installationID, err)
			noteFailure(ctx, err)
			return nil, 0, nil, times, err
		}
		defer release()
		if err := ctx.Err(); err != nil {
			return nil, 0, nil, times, err
		}
		if held := c.heldGraphQL(ctx, scopes); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, held.Scope, "Bearer "+as.token, githubrate.GraphQL)
			return nil, 0, nil, times, held
		}
	}
	target := c.base + "/graphql"
	ctx, retainAnswer := c.rate.GraphQLBufferedReceipt(ctx)
	body, status, header, err := c.send(ctx, installation, target, c.bearer(as), payload, limit, &times)
	retainAnswer(body, err == nil)
	pace := err == nil && c.limits != nil
	var evidence graphQLLimitEvidence
	if pace {
		evidence = readGraphQLLimitEvidence(body, status/100 == 2)
	}
	if err != nil {
		return body, status, header, times, err
	}
	if c.limits == nil {
		if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
			noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
		}
		return body, status, header, times, nil
	}
	limited, secondary := evidence.pacingLimit(status, header, body, c.limitNow())
	if limited == nil {
		return body, status, header, times, nil
	}
	c.recordGraphQLLimit(ctx, installation, as.user != 0, limited, secondary)
	noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
	return body, status, header, times, limited
}

func (c *Client) heldGraphQL(ctx context.Context, scopes []string) *RateLimitError {
	if c.limits == nil {
		return nil
	}
	for _, scope := range slices.Compact(scopes) {
		wait, recorded, err := c.limitWait(ctx, scope, Limits.Wait)
		switch {
		case err != nil:
			slog.Warn("dispatch githubapp: the shared GitHub GraphQL rate limit was not read; the query is sent", "scope", scope, "error", err)
		case wait > 0:
			return &RateLimitError{Wait: wait, Scope: scope, Held: true, Recorded: recorded}
		}
	}
	return nil
}

func (c *Client) recordGraphQLLimit(ctx context.Context, installation string, user bool, limited *RateLimitError, secondary bool) {
	record, cancel := c.limitRecordContext(ctx)
	defer cancel()
	if secondary && installation != "" {
		limited.Scope = installation
		if !user {
			if limit, err := c.limits.Record(record, GraphQLScope, limited.Wait, githubrate.CauseSecondaryLimit); err != nil {
				slog.Error("dispatch githubapp: GitHub's secondary rate limit was not recorded for the App's queries; other processes may query inside it", "scope", GraphQLScope, "wait", limited.Wait, "error", err)
			} else {
				c.reportHold(limit, 0)
			}
		}
		struck, err := c.limits.Strike(record, installation, limited.Wait, githubrate.CauseSecondaryLimit)
		if err != nil {
			slog.Error("dispatch githubapp: GitHub's secondary rate limit was not recorded; other processes may ask GitHub inside it", "scope", installation, "wait", limited.Wait, "error", err)
			return
		}
		c.reportHold(struck, struck.Strikes)
		limited.Wait = max(limited.Wait, struck.Wait)
		return
	}
	graphQL := graphQLScope(installation)
	limited.Scope = graphQL
	recorded, err := c.limits.Record(record, graphQL, limited.Wait, limitCause(secondary))
	if err != nil {
		slog.Error("dispatch githubapp: GitHub's GraphQL rate limit was not recorded; other processes may query inside it", "scope", graphQL, "wait", limited.Wait, "error", err)
		return
	}
	c.reportHold(recorded, 0)
}

func limitCause(secondary bool) ratelimit.Cause {
	if secondary {
		return githubrate.CauseSecondaryLimit
	}
	return githubrate.CausePrimaryLimit
}

func (c *Client) installationGrant(ctx context.Context, id int64, jwt string) (map[string]string, error) {
	return readInstallation(ctx, c.grants, id, func(ctx context.Context) (map[string]string, error) {
		target := c.base + "/app/installations/" + strconv.FormatInt(id, 10)
		body, status, _, err := c.readREST(ctx, http.MethodGet, target, jwt, restOptions{scope: c.appScope})
		if err != nil {
			return nil, err
		}
		if err := checkStatus(status, body); err != nil {
			return nil, fmt.Errorf("GET %s: %w", ShownBody(target), err)
		}
		var payload installationPayload
		if err := json.Unmarshal(body, &payload); err != nil {
			return nil, fmt.Errorf("decode installation grant: %w", ShownErr(err))
		}
		return payload.Permissions.granted(), nil
	})
}

func (c *Client) Token(ctx context.Context, installationID int64) (string, error) {
	minted, err := c.token(ctx, installationID)
	return minted.token, err
}

func (c *Client) token(ctx context.Context, installationID int64) (cachedToken, error) {
	if c == nil || c.key == nil {
		return cachedToken{}, ErrNoAppKey
	}
	c.mu.Lock()
	cached, ok := c.tokens[installationID]
	c.mu.Unlock()
	if ok && c.now().Before(cached.expires.Add(-tokenExpirySlack)) {
		return cached, nil
	}
	jwt, err := c.appJWT()
	if err != nil {
		return cachedToken{}, err
	}
	installationGranted, err := c.installationGrant(ctx, installationID, jwt)
	if err != nil {
		return cachedToken{}, err
	}
	asked := make(map[string]string, len(readPermissions))
	for permission := range readPermissions {
		if access := installationGranted[permission]; access == "read" || access == "write" {
			asked[permission] = "read"
		}
	}
	if len(asked) == 0 {
		return cachedToken{}, fmt.Errorf("installation %d grants none of the reads Dispatch asks for (%s), so no token is minted: GitHub answers a mint that names no permission with every permission the installation holds", installationID, strings.Join(slices.Sorted(maps.Keys(readPermissions)), ", "))
	}
	target := c.base + "/app/installations/" + strconv.FormatInt(installationID, 10) + "/access_tokens"
	requestBody, err := json.Marshal(struct {
		Permissions map[string]string `json:"permissions"`
	}{asked})
	if err != nil {
		return cachedToken{}, fmt.Errorf("encode installation token permissions: %w", err)
	}
	call, err := c.newRESTRequest(ctx, http.MethodPost, target, jwt,
		restOptions{scope: c.appScope, wantStatus: http.StatusCreated}, requestBody)
	if err != nil {
		return cachedToken{}, err
	}
	defer call.close()
	var payload *struct {
		Token       string          `json:"token"`
		ExpiresAt   time.Time       `json:"expires_at"`
		Permissions json.RawMessage `json:"permissions"`
	}
	response, err := c.rest.Do(call.request, &payload)
	var reply *http.Response
	if response != nil {
		reply = response.Response
		var tooLarge *ResponseTooLargeError
		var readErr *restReadError
		if err != nil && reply.StatusCode == http.StatusCreated && !errors.As(err, &tooLarge) && !errors.As(err, &readErr) {
			return cachedToken{}, fmt.Errorf("decode installation token: %w", ShownErr(err))
		}
	}
	body, status, _, err := call.result(reply, nil, err)
	if err != nil {
		return cachedToken{}, err
	}
	if status != http.StatusCreated {
		c.grants.forget(installationID)
		return cachedToken{}, fmt.Errorf("POST %s: %s", ShownBody(target), StatusText(status, body))
	}
	if payload == nil {
		return cachedToken{}, errors.New("decode installation token: empty answer")
	}
	var granted map[string]string
	var permissions auth.AppPerms
	if len(payload.Permissions) > 0 {
		if err := json.Unmarshal(payload.Permissions, &granted); err != nil {
			return cachedToken{}, fmt.Errorf("decode installation token permissions: %w", ShownErr(err))
		}
		if err := json.Unmarshal(payload.Permissions, &permissions); err != nil {
			return cachedToken{}, fmt.Errorf("decode installation token permissions: %w", ShownErr(err))
		}
	}
	if past := pastReads(granted, asked); past != "" {
		return cachedToken{}, fmt.Errorf("POST %s: GitHub answered a token wider than the reads asked for: it holds %s", ShownBody(target), past)
	}
	fresh := cachedToken{token: payload.Token, expires: payload.ExpiresAt, permissions: permissions}
	c.mu.Lock()
	c.rememberTokenLocked(payload.Token, installationID, payload.ExpiresAt)
	c.tokens[installationID] = fresh
	c.mu.Unlock()
	return fresh, nil
}

func (c *Client) rememberTokenLocked(token string, installationID int64, expires time.Time) {
	if c.rate != nil {
		c.rate.Register(token, strconv.FormatInt(installationID, 10))
	}
	now := c.now()
	for remembered, minted := range c.installationOf {
		if !now.Before(minted.expires) {
			delete(c.installationOf, remembered)
		}
	}
	c.installationOf[token] = mintedToken{installation: installationID, expires: expires}
}

var githubPermissionName = regexp.MustCompile(`^[a-z_]{1,64}$`)

func pastReads(permissions, asked map[string]string) string {
	var past string
	found := false
	for permission, access := range permissions {
		if access == "none" || access == "read" && asked[permission] == "read" {
			continue
		}
		if !found || permission < past {
			past, found = permission, true
		}
	}
	if !found {
		return ""
	}
	if !githubPermissionName.MatchString(past) {
		return "a permission whose name GitHub does not give"
	}
	switch access := permissions[past]; access {
	case "read", "write", "admin":
		return past + ": " + access
	default:
		return past + " at an access GitHub does not give"
	}
}

func (c *Client) CheckSource(ctx context.Context, owner, repo string) (Source, error) {
	if c == nil {
		return Source{}, ErrNoAppKey
	}
	installation, err := c.Installation(ctx, owner, repo)
	if err != nil {
		return Source{}, err
	}
	token, err := c.Token(ctx, installation.ID)
	if err != nil {
		return Source{}, err
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: InstallationScope(installation.ID)})
	if err != nil {
		return Source{}, err
	}
	if status == http.StatusNotFound {
		return Source{}, fmt.Errorf("%w: its token cannot read %s/%s", ErrNoInstallation, owner, repo)
	}
	if status != http.StatusOK {
		return Source{}, fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
	}
	return Source{InstallationID: installation.ID, AppSlug: installation.AppSlug}, nil
}

func (c *Client) AppID() int64 {
	if c == nil {
		return 0
	}
	return c.app.ID
}

func (c *Client) TokenScope(token string) string {
	if minted, ok := c.mintedToken(token); ok {
		return InstallationScope(minted.installation)
	}
	return ""
}

func (c *Client) RegisterInstallationToken(token string, installation int64, expires time.Time) {
	if c == nil || token == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rememberTokenLocked(token, installation, expires)
}

func (c *Client) SeeInstallation(app, installation int64, account string) {
	if c == nil {
		return
	}
	c.rate.SeeInstallation(strconv.FormatInt(app, 10), strconv.FormatInt(installation, 10), account)
}

func (c *Client) mintedToken(token string) (mintedToken, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	minted, ok := c.installationOf[token]
	return minted, ok
}

func (c *Client) RateBucket(installationID int64, resource string, bucket githubrate.Bucket) (githubrate.Bucket, error) {
	if c == nil || c.rate == nil {
		return bucket, nil
	}
	return c.rate.Observe(strconv.FormatInt(installationID, 10), resource, bucket)
}

func (c *Client) OwnCalls(installationID int64) (core, graphql, points, bound map[string]int) {
	if c == nil || c.rate == nil {
		return map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	}
	return c.rate.OwnWithPoints(strconv.FormatInt(installationID, 10), true)
}

func (c *Client) AppJWTCalls() map[string]int {
	if c == nil || c.rate == nil {
		return map[string]int{}
	}
	return c.rate.AppJWT()
}

func (c *Client) SecondaryUntil(installationID int64) time.Time {
	if c == nil || c.rate == nil {
		return time.Time{}
	}
	return c.rate.SecondaryUntil(strconv.FormatInt(installationID, 10))
}

func (c *Client) ReadPastHold(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{
		scope: c.TokenScope(token), limit: responseLimit, pastHold: true, raw: true,
	})
}

func (c *Client) send(ctx context.Context, scope, target, token string, body []byte, limit int64, times *GraphQLTimes) ([]byte, int, http.Header, error) {
	if held := c.heldLimit(ctx, scope, Limits.SharedWait); held != nil {
		noteFailure(ctx, held)
		c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
		return nil, 0, nil, held
	}
	const method = http.MethodPost
	bounded, cancel := c.requestDeadline.WithTimeout(clock.Real(), ctx, c.callTimeout())
	defer cancel()
	request, err := http.NewRequestWithContext(bounded, method, target, bytes.NewReader(body))
	if err != nil {
		return nil, 0, nil, fmt.Errorf("build %s %s: %w", method, ShownBody(target), ShownErr(err))
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Accept", mediaTypeJSON)
	request.Header.Set("Content-Type", "application/json")
	if err := bounded.Err(); err != nil {
		return nil, 0, nil, err
	}
	githubreads.NoteSent(ctx)
	times.Sent = true
	began := c.limitClock.Now()
	response, err := c.http.Do(request)
	if err != nil {
		times.GitHub = c.limitClock.Now().Sub(began)
		err = fmt.Errorf("%s %s: %w", method, ShownBody(target), ShownErr(err))
		noteFailure(ctx, err)
		return nil, 0, nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	times.GitHub = c.limitClock.Now().Sub(began)
	if err != nil {
		err = fmt.Errorf("read %s %s response: %w", method, ShownBody(target), ShownErr(err))
		noteFailure(ctx, err)
		return responseBody, response.StatusCode, response.Header, err
	}
	if int64(len(responseBody)) > limit {
		err := fmt.Errorf("%s %s: %w", method, ShownBody(target), &ResponseTooLargeError{Limit: limit, Endpoint: method + " /graphql"})
		noteFailure(ctx, err)
		return responseBody, response.StatusCode, response.Header, err
	}
	if status := response.StatusCode; status != http.StatusTooManyRequests && httpoutage.Is(status) || status == http.StatusUnauthorized {
		noteFailure(ctx, &failedAnswer[[]byte]{method: method, target: target, status: status, detail: responseBody})
	}
	return responseBody, response.StatusCode, response.Header, nil
}

func noteFailure(ctx context.Context, err error) {
	if ctx.Err() == nil {
		githubreads.NoteFailure(ctx, err)
	}
}

type failedAnswer[Detail string | []byte] struct {
	method, target string
	status         int
	detail         Detail
	limit          *RateLimitError
}

func (f *failedAnswer[Detail]) Error() string {
	if f.limit != nil {
		return f.method + " " + ShownBody(f.target) + ": " + f.limit.Error()
	}
	return f.method + " " + ShownBody(f.target) + ": " + StatusText(f.status, f.detail)
}

func limitNoted(method, target string, limited *RateLimitError) *failedAnswer[string] {
	return &failedAnswer[string]{method: method, target: target, limit: limited}
}

func (c *Client) Ref(ctx context.Context, token, owner, repo, branch string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/commits/" + url.PathEscape(branch)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), accept: mediaTypeSHA})
	if err != nil {
		return "", err
	}
	if status == http.StatusNotFound || status == http.StatusUnprocessableEntity {
		return "", fmt.Errorf("%w: %s on %s/%s", ErrNoBranch, branch, owner, repo)
	}
	if status != http.StatusOK {
		return "", fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
	}
	sha := strings.TrimSpace(string(body))
	if !commitid.Valid(sha) {
		return "", fmt.Errorf("commit for %s/%s@%s: GitHub answered no commit SHA (%d bytes)", owner, repo, branch, len(body))
	}
	return sha, nil
}

func (c *Client) Branch(ctx context.Context, token, owner, repo, branch string) (string, error) {
	if c == nil {
		return "", ErrNoAppKey
	}
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/git/ref/heads/" + url.PathEscape(branch)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token)})
	if err != nil {
		return "", err
	}
	noBranch := fmt.Errorf("%w: %s on %s/%s", ErrNoBranch, branch, owner, repo)
	switch status {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity:
		return "", noBranch
	default:
		return "", fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := json.Unmarshal(body, &ref); err != nil {
		return "", fmt.Errorf("decode branch %s of %s/%s: %w", branch, owner, repo, ShownErr(err))
	}
	if ref.Ref != "refs/heads/"+branch || !commitid.Valid(ref.Object.SHA) {
		return "", noBranch
	}
	return ref.Object.SHA, nil
}

type Dir struct {
	SHA   string
	Files []DirFile
}

type DirFile struct {
	Name string
	Path string
	SHA  string
	Size int64
}

func (c *Client) Dir(ctx context.Context, token, owner, repo, sha, dir string, keep func(name string, kind notes.Kind) bool) (Dir, error) {
	if c == nil {
		return Dir{}, ErrNoAppKey
	}
	dir = strings.Trim(dir, "/")
	target := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo) +
		"/git/trees/" + url.PathEscape(sha+":"+dir)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token)})
	if err != nil {
		return Dir{}, err
	}
	if status == http.StatusNotFound {
		return Dir{}, nil
	}
	if status != http.StatusOK {
		return Dir{}, fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
	}
	var tree struct {
		SHA       string `json:"sha"`
		Truncated bool   `json:"truncated"`
		Tree      []struct {
			Path string `json:"path"`
			Mode string `json:"mode"`
			Type string `json:"type"`
			SHA  string `json:"sha"`
			Size int64  `json:"size"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		return Dir{}, fmt.Errorf("decode tree %s:%s: %w", sha, dir, ShownErr(err))
	}
	if tree.Truncated {
		return Dir{}, fmt.Errorf("%w: %s/%s@%s:%s", ErrTreeTruncated, owner, repo, sha, dir)
	}
	if tree.SHA == "" {
		return Dir{}, fmt.Errorf("tree %s:%s carries no sha", sha, dir)
	}
	listing := Dir{SHA: tree.SHA}
	for _, entry := range tree.Tree {
		if !keep(entry.Path, notes.GitKind(entry.Type, entry.Mode)) {
			continue
		}
		listing.Files = append(listing.Files, DirFile{
			Name: entry.Path, Path: dir + "/" + entry.Path, SHA: entry.SHA, Size: entry.Size,
		})
	}
	return listing, nil
}

func (c *Client) CommitTree(ctx context.Context, token, owner, repo, sha string) (string, error) {
	commit, err := c.GitCommit(ctx, token, owner, repo, sha)
	return commit.Tree, err
}

type GitCommit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
}

func (c *Client) GitCommit(ctx context.Context, token, owner, repo, sha string) (GitCommit, error) {
	if c == nil {
		return GitCommit{}, ErrNoAppKey
	}
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/git/commits/"+url.PathEscape(sha), owner+"/"+repo)
	if err != nil {
		return GitCommit{}, err
	}
	var commit struct {
		SHA  string `json:"sha"`
		Tree struct {
			SHA string `json:"sha"`
		} `json:"tree"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
		Committer struct {
			Date string `json:"date"`
		} `json:"committer"`
	}
	if err := json.Unmarshal(body, &commit); err != nil {
		return GitCommit{}, fmt.Errorf("decode commit tree: %w", err)
	}
	if commit.SHA != sha || !commitid.Valid(commit.Tree.SHA) {
		return GitCommit{}, fmt.Errorf("commit %s: GitHub answered another commit or no whole root tree", sha)
	}
	committed, _ := time.Parse(time.RFC3339, commit.Committer.Date)
	answer := GitCommit{Tree: commit.Tree.SHA, Parents: make([]string, len(commit.Parents)), CommittedAt: committed.UTC()}
	for i, p := range commit.Parents {
		if !commitid.Valid(p.SHA) {
			return GitCommit{}, fmt.Errorf("commit %s: GitHub answered a parent that is no whole commit", sha)
		}
		answer.Parents[i] = p.SHA
	}
	return answer, nil
}

func (c *Client) DirFiles(ctx context.Context, token, owner, repo string, listing Dir) (map[string][]byte, error) {
	if c == nil {
		return nil, ErrNoAppKey
	}
	var listed int64
	for _, file := range listing.Files {
		listed += file.Size
	}
	if len(listing.Files) > 0 {
		if err := notes.CheckSet(ShownBody(path.Dir(listing.Files[0].Path)), len(listing.Files), listed); err != nil {
			return nil, err
		}
	}
	for _, file := range listing.Files {
		if err := notes.CheckSize(ShownBody(file.Path), file.Size); err != nil {
			return nil, err
		}
	}
	repoBase := c.base + "/repos/" + url.PathEscape(owner) + "/" + url.PathEscape(repo)
	files := make(map[string][]byte, len(listing.Files))
	for _, file := range listing.Files {
		content, err := c.blob(ctx, token, repoBase, file.Path, file.SHA)
		if err != nil {
			return nil, err
		}
		files[file.Name] = content
	}
	return files, nil
}

func (c *Client) blob(ctx context.Context, token, repoBase, path, sha string) ([]byte, error) {
	target := repoBase + "/git/blobs/" + url.PathEscape(sha)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), limit: blobResponseLimit})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET %s (%s): %s", ShownBody(target), ShownBody(path), StatusText(status, body))
	}
	var payload struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode blob %s (%s): %w", ShownBody(sha), ShownBody(path), ShownErr(err))
	}
	return decodeContent(fmt.Sprintf("blob %s (%s)", ShownBody(sha), ShownBody(path)), path, payload.Encoding, payload.Content)
}

func decodeContent(what, path, encoding, content string) ([]byte, error) {
	if encoding != "base64" {
		return nil, fmt.Errorf("%s has encoding %q, want base64", what, ShownBody(encoding))
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content, "\n", ""))
	if err != nil {
		return nil, fmt.Errorf("decode the content of %s: %w", what, err)
	}
	if err := notes.CheckSize(ShownBody(path), int64(len(decoded))); err != nil {
		return nil, err
	}
	return decoded, nil
}
