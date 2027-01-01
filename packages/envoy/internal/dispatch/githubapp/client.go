// Package githubapp mints GitHub App installation tokens and proves the App
// can read a repository before Dispatch stores it as an architecture source.
//
// The RS256 App JWT is signed by internal/githubappjwt, which the secrets
// broker's github-app minter shares.
package githubapp

import (
	"bytes"
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// Typed access-check failures. Handlers surface these verbatim to the human
// configuring a source; anything else is a genuine upstream failure.
var (
	// ErrNoAppKey is the "no app credentials yet" boot state: the server has no
	// GitHub App private key, so no installation call can be signed.
	ErrNoAppKey = errors.New("the app has no private key configured")
	// ErrNoInstallation is GitHub's 404 for a repository's App installation.
	ErrNoInstallation = githubreads.OfKind(githubreads.Refused, errors.New("the GitHub App is not installed"))
	// ErrInstallationSuspended means GitHub lists the App but will not mint a token for it.
	ErrInstallationSuspended = githubreads.OfKind(githubreads.Refused, errors.New("the GitHub App installation is suspended"))
	// ErrInstallationListingTooLarge is a listing past the installation or repository entry cap.
	ErrInstallationListingTooLarge = errors.New("GitHub App installation listing is too large")
	// ErrNoContentsRead is an installation whose Contents permission is missing
	// or "none". Read and write both satisfy read.
	ErrNoContentsRead = githubreads.OfKind(githubreads.Refused, errors.New("the installation lacks Contents: read"))
	// ErrNoActionsRead is an installation whose Actions permission is missing or
	// "none" (LEGION-567's reconcile needs it to list workflow runs and jobs).
	ErrNoActionsRead = githubreads.OfKind(githubreads.Refused, errors.New("the installation lacks Actions: read"))
	// ErrNoPullRequestsRead is an installation whose Pull requests permission is
	// missing or "none" (LEGION-567's reconcile needs it to read merged PRs).
	ErrNoPullRequestsRead = githubreads.OfKind(githubreads.Refused, errors.New("the installation lacks Pull requests: read"))
	// ErrNoBranch is GitHub's 422 for a configured branch that does not exist,
	// or its 404 for a repository it cannot find or the installation cannot see;
	// Branch also answers it for a name that is not exactly a branch's (see Branch).
	ErrNoBranch = githubreads.OfKind(githubreads.NotFound, errors.New("the branch does not exist"))
	// ErrBranchRefNotFound identifies HTTP 404 on an exact branch read.
	ErrBranchRefNotFound = errors.New("exact branch ref returned HTTP 404")
	// ErrTreeTruncated is GitHub's truncated=true on a tree read: the
	// directory exceeds the tree API caps (100k entries / 7 MB), so the
	// listing is not trustworthy and the sync must fail whole.
	ErrTreeTruncated = errors.New("the directory tree is too large for the GitHub tree API")
	// ErrRepositoryUnreadable is GitHub's 403 or 404 on a repository read the installation may
	// not make, or on a repository or commit it cannot see: the answer the results read takes
	// as unknown rather than as a commit it placed elsewhere (CheckRepositoryResponse, which
	// CommitOnBranch, Repository and delivery's own pull-request reads all classify their
	// answers by).
	ErrRepositoryUnreadable = githubreads.OfKind(githubreads.Refused, errors.New("the GitHub App cannot read the repository"))
)

const (
	responseLimit     = 1 << 20
	blobResponseLimit = 2 << 20
)

const (
	mediaTypeJSON = "application/vnd.github+json"
	mediaTypeSHA  = "application/vnd.github.sha"
)

// RequestTimeout bounds one API call -- the request and reading its body -- unless the caller's
// own context ends sooner, which always wins. GitHub terminates a request it has spent about
// ten seconds processing and answers its own error (documented for both the REST and the
// GraphQL API), so a deadline at ten seconds races GitHub's own: an answer that was about to
// arrive, success or GitHub's own timeout, is cut off and reported as a bare client timeout
// instead. This is that bound plus room for the connection and for transferring a response at
// responseLimit.
// A var rather than a const so a test can change it; nothing outside a test writes it. Each client
// reads it at each call unless WithRequestTimeout gives that client a bound of its own
// (Client.requestTimeout, callTimeout).
var RequestTimeout = 20 * time.Second

//carry:part call_limits.go

// ResponseTooLargeError reports a response that did not fit inside a caller's configured limit.
type ResponseTooLargeError struct {
	Limit    int64
	Endpoint string
}

func (err *ResponseTooLargeError) Error() string {
	if err.Endpoint != "" {
		return fmt.Sprintf("GitHub response body of %s exceeds the %d-byte limit", err.Endpoint, err.Limit)
	}
	return err.LimitText()
}

// FailureKind is what sort of failure of a GitHub read the error is.
func (err *ResponseTooLargeError) FailureKind() githubreads.Kind { return githubreads.NoAnswer }

// LimitText is the error's text without the endpoint: the words a refusal gives its caller for a
// body past the limit, since the endpoint names Dispatch's own request to GitHub.
func (err *ResponseTooLargeError) LimitText() string {
	return fmt.Sprintf("GitHub response body exceeds the %d-byte limit", err.Limit)
}

//carry:part installation_tokens.go

const defaultBase = "https://api.github.com"

//carry:part installation_tokens.go

//carry:part installations.go

//carry:part installation_tokens.go

//carry:part ttl_cache.go

//carry:part call_limits.go

//carry:part graphql.go

//carry:part call_limits.go

// Option configures a Client New builds.
type Option func(*Client)

// WithLimits makes the client obey, and record, the rate limits limits holds. Without it each
// client obeys only the answers GitHub gives it. Where limits reports the holds it writes
// (ratelimit.Store) and the client also counts its calls on a Counter (WithRateCounter), each hold
// the client records goes to that Counter's Accumulator (githubrate.Counter.Accumulator), which
// the process's github_rate messages are taken from, in the message of the hold's scope
// (heldScope). Main gives the process's one Counter its Accumulator, so every client of the
// process reports its holds with no wiring of its own.
func WithLimits(limits Limits) Option {
	return func(c *Client) { c.limits = limits }
}

// WithAppIDScope holds and records every call the client signs with its App's JWT under
// AppIDScope(id) rather than AppScope, for a client of an App other than the process's primary one,
// so a limit either App meets holds that App's calls alone.
func WithAppIDScope(id int64) Option {
	return func(c *Client) { c.appScope = AppIDScope(id) }
}

// WithRateCounter makes the client count its calls to GitHub on counter, for the rate reading
// (githubrate): every request it sends goes through counter's CountingTransport and, under the
// REST answer's classifier, its ReceiptTransport (buildREST), which New wraps around the transport
// of a copy of the client's HTTP client, so the counter counts whichever HTTP client the client
// sends through (WithHTTPClient), given in either order, and never writes one a caller passed.
// Every installation token the client mints is registered with its installation, so each
// call made with that token is counted under that installation and the caller kind its context
// carries (githubrate.WithCaller). A transport alone could not do the second half, since only the
// mint knows whose token it is. Every call the client's App JWT signs is marked as that App's
// in the REST transport (githubrate.WithApp), so it is counted under the App and among the
// App's calls, and each App JWT the client signs is registered as an App credential
// (githubrate.Counter.RegisterApp), which the native cost receipts name it by. Every client of one
// process that calls GitHub takes the one Counter, so each call is counted once and an
// installation's counts hold the calls every client made with its tokens. A nil counter counts
// nothing, which is a client built without the option.
func WithRateCounter(counter *githubrate.Counter) Option {
	return func(c *Client) { c.rate = counter }
}

// WithHTTPClient sets the HTTP client every GitHub call is sent through. Without it the client
// builds one of its own on a transport of its own (ownTransport), which is what a deployment does;
// a test passes one whose transport sees each request's context.
func WithHTTPClient(httpClient *http.Client) Option {
	return func(c *Client) { c.http = httpClient }
}

// WithRequestTimeout bounds each API call in the REST transport (buildREST) and
// in send (GraphQL). A timeout that is not positive keeps the default. Without it
// the client reads RequestTimeout at each call. A test whose stand-in holds a
// call while the test stages its next step sets a longer timeout. Only the
// test's release or the caller's context then ends that call.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.requestTimeout = timeout }
}

// WithUserAgent sends agent as the User-Agent of every request the client sends: the installation
// lookups and token mints its App JWT signs, the reads and queries its tokens make, and an
// artifact's storage. Without it each request carries go-github's own. A fake GitHub that serves
// several clients at once tells one client's requests from the others' by this mark, since the
// caller kind (githubrate.WithCaller) lives in the request's context and never reaches the wire.
// The client marks a copy of the HTTP client WithHTTPClient gives, never that client itself.
func WithUserAgent(agent string) Option {
	return func(c *Client) { c.userAgent = agent }
}

// Client reads GitHub as an App or with externally issued repository installation tokens.
// A nil client answers ErrNoAppKey.
//
// RateLimitClock, clock.Real() from New, is the clock the client reads a rate-limited answer's wait
// against (rateLimitAt): the moment GitHub names, a Retry-After date or x-ratelimit-reset, less the
// clock's reading. The write of that limit to the shared ledger is bounded on it too
// (limitRecordContext).
//
// RequestDeadline, when set, ends each API call the client sends, in place of the client's own bound
// after the call began, and each cached lookup's shared fetch, which holds those calls, in place of
// that fetch's own bound (sharedFetchContext). The zero value keeps both bounds.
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
	conditional      *ConditionalReads
	RateLimitClock   clock.Clock
	appScope         string
	requestTimeout   time.Duration
	RequestDeadline  clock.Deadline
	userAgent        string

	mu                sync.Mutex
	tokens            map[int64]cachedToken
	tokenMints        singleflight.Group
	installationOf    map[string]mintedToken
	holds             map[holdView]*rememberedHold
	repositories      *ttlCache[string, int64]
	installations     *ttlCache[string, []Installation]
	grants            *ttlCache[int64, map[string]string]
	installationRepos *ttlCache[int64, []string]
}

func (c *Client) callTimeout() time.Duration {
	if c.requestTimeout > 0 {
		return c.requestTimeout
	}
	return RequestTimeout
}

//carry:part installations.go

func (c *Client) sharedFetchTimeout(calls int) time.Duration {
	return time.Duration(calls)*(LimitRecordTimeout+c.callTimeout()) + LimitRecordTimeout
}

func (c *Client) sharedFetchContext(ctx context.Context, calls int) (context.Context, context.CancelFunc) {
	return c.RequestDeadline.WithTimeout(clock.Real(), ctx, c.sharedFetchTimeout(calls))
}

//carry:part installations.go

// New builds a client from the loaded App credentials. It returns (nil, nil)
// when app is nil or carries no private key — the caller keeps the nil client
// and methods answer ErrNoAppKey — and an error only for a malformed key or an
// API origin the REST client cannot be built on (buildREST), so a misconfigured
// deployment fails at boot. base overrides the GitHub API origin
// (DISPATCH_GITHUB_API_BASE); empty means api.github.com.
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
		RateLimitClock: clock.Real(),
		appScope:       AppScope,
		tokens:         map[int64]cachedToken{},
		installationOf: map[string]mintedToken{},
		holds:          map[holdView]*rememberedHold{},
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

// RepositoryTokenSource supplies a live installation token for the named repository and
// its rate-limit scope. The source decides which repositories it can serve.
type RepositoryTokenSource func(ctx context.Context, owner, repo string) (token string, installationID int64, expiresAt time.Time, err error)

// NewRepositoryReader builds a client that has no App key and cannot mint or list installations.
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
		RateLimitClock:   clock.Real(),
		appScope:         AppScope,
		installationOf:   map[string]mintedToken{},
		holds:            map[holdView]*rememberedHold{},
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
	if c.conditional == nil {
		c.conditional = NewConditionalReads()
	}
	if c.http == nil {
		c.http = &http.Client{Transport: ownTransport()}
	}
	if c.userAgent != "" {
		marked := *c.http
		marked.Transport = userAgentTransport{agent: c.userAgent, base: marked.Transport}
		c.http = &marked
	}
	if err := c.buildREST(); err != nil {
		return fmt.Errorf("configure GitHub REST client: %w", err)
	}
	return nil
}

// NewCancelClient builds the merge-group cancel's client for app with New's base and options, which
// in a deployment are the limits every process shares and the process's rate counter. It needs
// the App's client ID, which names the App in its JWT, its private key, and its numeric ID, which
// names the scope its JWT calls are held and recorded under (AppIDScope); an App without any of
// them is an error, as is a key New cannot parse.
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

type userAgentTransport struct {
	agent string
	base  http.RoundTripper
}

func (t userAgentTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	marked := req.Clone(req.Context())
	marked.Header.Set("User-Agent", t.agent)
	base := t.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(marked)
}

//carry:part installations.go

//carry:part installation_tokens.go

//carry:part installations.go

// Read performs GET path (an API path with its query, under the API origin) with an
// installation token, returning GitHub's complete answer when it fits within the response limit.
func (c *Client) Read(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	return c.ReadWithin(ctx, token, path, responseLimit)
}

// ReadWithin is Read with the caller's own body limit, for a caller that keeps only part of a
// large answer; a body past limit is a *ResponseTooLargeError.
func (c *Client) ReadWithin(ctx context.Context, token, path string, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{scope: c.TokenScope(token), limit: limit, raw: true})
}

// ReadConditionalWithin is ReadWithin with the ETag a caller remembered from this URL's last
// answer: it sends If-None-Match, so GitHub answers 304 Not Modified when nothing changed, which
// costs none of the rate limit. A 304 is a status the caller reads, with an empty body, never an
// error. An empty etag sends no If-None-Match header, which is an unconditional read.
func (c *Client) ReadConditionalWithin(ctx context.Context, token, path, etag string, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(Unconditional(ctx), http.MethodGet, c.base+path, token, restOptions{scope: c.TokenScope(token), etag: etag, limit: limit, raw: true})
}

//carry:part graphql.go

//carry:part call_limits.go

//carry:part installation_tokens.go

//carry:part call_limits.go

// ReadPastHold is Read for the rate reading (githubrate): GET path with an installation token,
// sent past a REST call's primary limit the shared ledger holds the token's installation to. The
// reading reads an installation's counter, and GitHub names the counter in its answers,
// a refusal at the limit among them, so that hold would keep the reading from the hour it is most
// needed for: one in which the installation spent its budget, whose reading before the reset would
// otherwise be an error with no count. GitHub asks that a client send nothing while limited, and
// this read does send past a primary limit: one core request of a held installation a pass (two at
// its first pass and after a 404, when its repository is listed again), and a pass every ten
// minutes and before each counter reset of every installation, so about 6 + 2N core requests of a
// held installation an hour from each process reading, N being the App's installations. The part
// of a hold that holds every transport (Limits.SharedWait), a secondary limit or one whose kind no
// reader can tell, holds it as it holds Read, since GitHub may ban an integration that goes on
// through a secondary limit. The REST transport still records and notes any limit GitHub answers,
// and the body, status and headers are returned as data, as in Read.
func (c *Client) ReadPastHold(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{
		scope: c.TokenScope(token), limit: responseLimit, pastHold: true, raw: true,
	})
}

func (c *Client) send(ctx context.Context, scope string, graphQLScopes []string, target, token string, body []byte, limit int64, times *GraphQLTimes) ([]byte, int, http.Header, error) {
	if held, _ := c.heldLimit(ctx, scope, true); held != nil {
		noteFailure(ctx, held)
		c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
		return nil, 0, nil, held
	}
	held := func() error {
		if held := c.heldGraphQL(ctx, graphQLScopes); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, held.Scope, "Bearer "+token, githubrate.GraphQL)
			return held
		}
		if held, _ := c.heldLimit(ctx, scope, true); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
			return held
		}
		return nil
	}
	const method = http.MethodPost
	var admitted atomic.Bool
	sendCtx := context.WithValue(context.WithValue(ctx, admittedKey{}, &admitted), graphQLHeldKey{}, held)
	bounded, cancel := c.RequestDeadline.WithTimeout(clock.Real(), sendCtx, c.callTimeout())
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
	began := c.RateLimitClock.Now()
	response, err := c.http.Do(request)
	times.Sent = admitted.Load()
	if err != nil {
		times.GitHub = c.RateLimitClock.Now().Sub(began)
		err = fmt.Errorf("%s %s: %w", method, ShownBody(target), ShownErr(err))
		if times.Sent {
			noteFailure(ctx, githubreads.OfKind(githubreads.NoAnswer, err))
		}
		return nil, 0, nil, err
	}
	defer response.Body.Close()
	responseBody, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	times.GitHub = c.RateLimitClock.Now().Sub(began)
	if err != nil {
		err = fmt.Errorf("read %s %s response: %w", method, ShownBody(target), ShownErr(err))
		noteFailure(ctx, githubreads.OfKind(githubreads.NoAnswer, err))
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

func (f *failedAnswer[Detail]) FailureKind() githubreads.Kind {
	if f.limit != nil {
		return githubreads.RateLimited
	}
	return kindOfStatus(f.status)
}

func kindOfStatus(status int) githubreads.Kind {
	switch {
	case status == http.StatusNotFound || status == http.StatusGone:
		return githubreads.NotFound
	case status == http.StatusTooManyRequests:
		return githubreads.RateLimited
	case httpoutage.Is(status):
		return githubreads.NoAnswer
	case status/100 == 4:
		return githubreads.Refused
	}
	return ""
}

func limitNoted(method, target string, limited *RateLimitError) *failedAnswer[string] {
	return &failedAnswer[string]{method: method, target: target, limit: limited}
}

//carry:part repository_tree.go
