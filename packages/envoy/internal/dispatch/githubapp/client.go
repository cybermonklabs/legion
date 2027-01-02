// Package githubapp mints GitHub App installation tokens and proves the App
// can read a repository before Dispatch stores it as an architecture source.
//
// The RS256 App JWT is signed by internal/githubappjwt, which the secrets
// broker's github-app minter shares.
package githubapp

import (
	"context"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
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

// AppHolds holds a call for an App limit that another process met and has not yet recorded in the
// client's shared limits. The listener's webhook redelivery sweep keeps such a limit in its bucket
// until Dispatch acknowledges it; main's Dispatch, which ran the sweep, wrote the limit to the
// shared limits before the sweep's refusal returned, so each of its other App calls held at once.
// AppHolds answers from what its process keeps of such limits, with no read on the call path; a
// carry commits a limit to the shared limits before it clears it where it waited, so a limit
// another process carries after this read is in the shared limits the client reads next.
//
// It answers the call's admission (AppAdmission). Where what the process keeps is not current,
// AppHolds takes the process's one slot, and waits until the App call ahead of it releases it
// before it answers, so that a limit GitHub answers that call with holds the next one. The wait
// lasts as long as ctx allows, with no deadline of its own, and a wait that ctx ends answers an
// error that wraps ErrAppCallNotAdmitted. An error that wraps a *RateLimitError that is Held holds
// the call as a limit in the shared limits does. Any other error is logged, and the call goes out
// as the shared limits allow. The client frees a slot as GitHub answers the call's last trip,
// before it records a limit, and by the call's own deadline even while the call hangs (appSlot).
// Immediately before each trip goes out, after its read of the shared limits and its permit, the
// client asks the admission again (AppAdmission.Confirm), so a limit the process learned, or a view
// that stopped being current, while the call waited there holds the trip or makes it take the slot.
//
// The limit this leaves (A1): while Dispatch's view of the bucket is not current (no watch, no
// connection, a carry that could not read, a beat that found a revision not yet carried, or no
// beat confirmation within 5 s), its App-JWT calls go one at a time per process; a call waits at
// most until the call ahead of it is answered, and a caller whose remaining deadline is shorter
// than that wait plus GitHub's answer time can fail where main's would succeed. While it is not
// current, a refusal holds the process from GitHub's answer, on its monotonic clock, for GitHub's
// stated end less its Date, plus 1 s: at most 1 refused App-JWT request per process per
// GitHub-stated wait. With no Date, it holds for the wait read on the process's clock, as main's
// did, and a clock ahead of GitHub's by d adds at most d divided by GitHub's answer time, plus 1,
// refused App-JWT requests per process for each such refusal. A cached lookup's shared fetch
// spends none of its own budget on the wait (fetchBudget), so its network time is main's.
type AppHolds func(ctx context.Context) (AppAdmission, error)

// AppAdmission is how AppHolds admitted one App call. Release frees the slot the call took; nil
// where it took none. The client calls it once GitHub has answered every trip of the call
// (redirects included) and Refused has taken any limit GitHub gave, before the client records it
// in the shared limits, or once the call was refused before it went out, or once the call's bound
// has passed (appSlot). It may be called more than once, and frees only the slot its own call
// took, never one a later call has taken since. Refused takes a refusal GitHub answered the call
// with, as the answer comes and before the client records it in the shared limits, which may be
// slow or fail, so that every other App call of the process holds at once; nil takes none.
//
// Confirm checks the admission again immediately before each trip of the call goes out, after the
// client's read of the shared limits and its permit, from what the process keeps, with no read of
// NATS; nil checks nothing. A nil admission and a nil error let the trip go as admitted. A non-nil
// admission is a new one, with the slot taken: the client holds that slot as Release frees it, and
// takes its Refused and its Confirm for the call from then on. An error that wraps a
// *RateLimitError that is Held refuses the call as a limit in the shared limits does; any other
// error, such as one that wraps ErrAppCallNotAdmitted, ends the call unsent. On either error the
// client frees the slot the call holds.
type AppAdmission struct {
	Release func()
	Refused func(limited *RateLimitError)
	Confirm func(ctx context.Context) (*AppAdmission, error)
}

// AppHoldsTimeout bounds one read of NATS that an AppHolds makes off the call path (the listener's
// App holds' beat); the wait for another call's slot lasts as long as the context the client gives
// allows (readAppHolds).
const AppHoldsTimeout = 2 * time.Second

// ErrAppCallNotAdmitted is the error of an App call whose caller ended while it waited for the slot
// of the App call ahead of it (AppHolds): the call is not sent, spends no budget, and answers the
// error, as main's call ended with its caller.
var ErrAppCallNotAdmitted = errors.New("the App call's caller ended while it waited for the slot of the App call in flight")

// WithAppHolds makes the client read holds before each call its App's JWT signs under AppScope,
// and the shared limits (WithLimits) after them: one read of each for each such call, so the call
// is held as under a limit recorded there, also one another process carried between the two reads.
// When the read of holds fails, the call goes out as the shared limits allow, as after a failed
// read of those limits, one App call of the process at a time where the holds say so; a call whose
// caller ends its wait for the slot sends nothing (ErrAppCallNotAdmitted). A nil holds changes
// nothing.
func WithAppHolds(holds AppHolds) Option {
	return func(c *Client) {
		if holds != nil {
			c.appHolds = holds
		}
	}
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
	appHolds         AppHolds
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

// sharedFetchContext bounds a cached lookup's shared fetch (ttlCache.get): by RequestDeadline where
// it is set, else by sharedFetchTimeout for the fetch's calls, not counting the time an App call of
// the fetch waits at the App holds (fetchBudget).
func (c *Client) sharedFetchContext(ctx context.Context, calls int) (context.Context, context.CancelFunc) {
	if c.RequestDeadline.IsZero() {
		return newFetchBudget(ctx, c.sharedFetchTimeout(calls))
	}
	return c.RequestDeadline.WithTimeout(clock.Real(), ctx, c.sharedFetchTimeout(calls))
}

type fetchBudgetKey struct{}

// fetchBudget is the context of a cached lookup's shared fetch with no RequestDeadline. It ends
// with context.DeadlineExceeded once the fetch has run for its budget, or as its parent ends, but
// the time an App call of the fetch waits at the App holds (AppHolds; pause, resume) does not
// count. Main had no such wait and gave the fetch's calls the whole budget; here a read of the
// listener's bucket, or a wait for the slot of the App call ahead, spends none of it, so the
// fetch's network time is main's, and a wait cannot end a lookup that main's would have finished
// and make a later caller send it again. Deadline is the parent's, as the end moves with each wait.
type fetchBudget struct {
	parent context.Context
	done   chan struct{}
	stop   func() bool

	mu     sync.Mutex
	err    error
	left   time.Duration
	since  time.Time
	paused int
	timer  *time.Timer
}

func newFetchBudget(parent context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	b := &fetchBudget{parent: parent, done: make(chan struct{}), left: budget, since: time.Now()}
	b.mu.Lock()
	b.timer = time.AfterFunc(budget, b.expire)
	b.mu.Unlock()
	b.stop = context.AfterFunc(parent, func() { b.end(parent.Err()) })
	return b, func() {
		b.stop()
		b.end(context.Canceled)
	}
}

func (b *fetchBudget) Deadline() (time.Time, bool) { return b.parent.Deadline() }

func (b *fetchBudget) Done() <-chan struct{} { return b.done }

func (b *fetchBudget) Err() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.err
}

func (b *fetchBudget) Value(key any) any {
	if key == (fetchBudgetKey{}) {
		return b
	}
	return b.parent.Value(key)
}

// expire ends the fetch once its budget has run out with no wait at the App holds under way; a
// timer that fires after a pause or a resume moved the end does nothing.
func (b *fetchBudget) expire() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.paused == 0 && time.Since(b.since) >= b.left {
		b.endLocked(context.DeadlineExceeded)
	}
}

func (b *fetchBudget) end(err error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.endLocked(err)
}

func (b *fetchBudget) endLocked(err error) {
	if b.err != nil || err == nil {
		return
	}
	b.err = err
	b.timer.Stop()
	close(b.done)
}

// pause stops the fetch's budget while an App call of it waits at the App holds, and resume runs it
// again. Waits may overlap, so the budget runs again once the last of them has ended.
func (b *fetchBudget) pause() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paused++
	if b.paused == 1 && b.err == nil {
		b.left -= time.Since(b.since)
		b.timer.Stop()
	}
}

func (b *fetchBudget) resume() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.paused--
	if b.paused > 0 || b.err != nil {
		return
	}
	b.since = time.Now()
	if b.left <= 0 {
		b.endLocked(context.DeadlineExceeded)
		return
	}
	b.timer.Reset(b.left)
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

//carry:part installations.go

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

//carry:part graphql.go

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
