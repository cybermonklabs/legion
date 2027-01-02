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
	"encoding/base64"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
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
	"sync/atomic"
	"time"

	"github.com/google/go-github/v93/github"
	"golang.org/x/sync/singleflight"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"
	"github.com/sjawhar/envoy/internal/dispatch/architecture/notes"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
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

// LimitRecordTimeout bounds one write of a limit GitHub answered to the shared ledger, and one read
// of the limit in force before a call (limitWait). Each is one statement, which a healthy database
// answers in milliseconds, as the outbox's own records are bounded (outbox's recordTimeout).
const LimitRecordTimeout = 5 * time.Second

func (c *Client) limitRecordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.RateLimitClock.WithTimeout(context.WithoutCancel(ctx), LimitRecordTimeout)
}

func (c *Client) limitWait(ctx context.Context, scope string, read limitRead) (time.Duration, time.Time, error) {
	bounded, cancel := clock.Real().WithTimeout(ctx, LimitRecordTimeout)
	defer cancel()
	return read(c.limits, bounded, scope)
}

type limitRead func(Limits, context.Context, string) (time.Duration, time.Time, error)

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

type mintRefusedError struct {
	status int
	text   string
}

func (err *mintRefusedError) Error() string {
	return err.text
}

func (err *mintRefusedError) FailureKind() githubreads.Kind { return kindOfStatus(err.status) }

// RefusalLogFields is the status GitHub answered the token mint with, and never GitHub's body.
func (err *mintRefusedError) RefusalLogFields() []any {
	return []any{"upstream_status", err.status}
}

const defaultBase = "https://api.github.com"

const tokenExpirySlack = 5 * time.Minute

var readPermissions = map[string]string{
	"actions": "read", "checks": "read", "contents": "read", "issues": "read",
	"metadata": "read", "pull_requests": "read", "statuses": "read",
}

// Installation is the slice of GitHub's repository-installation response
// dispatch inspects. AccountLogin (the installation's own account -- a user or an org) is set
// only by ListInstallations (GET /app/installations), which is account-less in its own answer
// shape; RepositoryToken's own installation()/DeliveryPermissions() lookups never set it, since
// they already know the account from the owner/repo they resolved. AppID is the App's numeric id
// as the installation object names it, 0 where it names none. Permissions is the part of the
// installation's permissions Dispatch reads; Granted is every permission GitHub named for it, with
// its access, as GitHub named it (the rate reading logs them), and is empty, never nil, where
// GitHub named none.
type Installation struct {
	ID           int64
	AppID        int64
	AppSlug      string
	Permissions  auth.AppPerms
	Granted      map[string]string
	AccountLogin string
	SuspendedAt  time.Time
}

// Live reports whether GitHub has not suspended the installation.
func (i Installation) Live() bool { return i.SuspendedAt.IsZero() }

// Source is a successful access check: the installation that covers the
// repository and the slug of the App it belongs to.
type Source struct {
	InstallationID int64
	AppSlug        string
}

type cachedToken struct {
	token       string
	expires     time.Time
	permissions auth.AppPerms
	granted     TokenGrants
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
	for {
		if value, ok := c.fresh(key); ok {
			return value, nil
		}
		if err := ctx.Err(); err != nil {
			return zero, err
		}
		led := false
		source := githubrate.WithCallerSource(ctx)
		results := c.group.DoChan(fmt.Sprintf("%t:%v", restRequestPermit(ctx) != nil, key), func() (any, error) {
			led = true
			if value, ok := c.fresh(key); ok {
				return value, nil
			}
			shared, cancel := c.bound(context.WithoutCancel(source), calls)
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
			var refused *restPermitRefusal
			if !led && errors.As(result.Err, &refused) {
				continue
			}
			if result.Err != nil {
				return zero, result.Err
			}
			return result.Val.(V), nil
		}
	}
}

func (c *ttlCache[K, V]) forget(key K) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

// Limits is the GitHub rate limits every process obeys together (ratelimit.Store, over
// github_rate_limits): GitHub budgets the App, each installation and each user, not a process, so
// a limit one process meets must stop the others from asking too. Scopes are AppScope (or a
// cancel client's AppIDScope), InstallationScope's, UserScope's, GraphQLScope, and the GraphQL scope
// of an installation and of a user (`graphql:installation:<id>`, `graphql:user:<id>`).
type Limits interface {
	Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	Record(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error)
	RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error)
	Strike(ctx context.Context, scope string, wait time.Duration, cause githubrate.Cause) (limitstate.Limit, error)
}

func (c *Client) reportHold(limit limitstate.Limit, struck int) {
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

// ReportCallerHold is a report of a hold on the calls of one caller kind of this client's App,
// carried in the App's message and stopping caller alone (githubrate.StopsCaller): the webhook
// redelivery sweep's own backoff and its floor under the App's budget, which the sweep writes
// under a scope of its own and reports through it (redeliver.Sweeper.ReportHold).
func (c *Client) ReportCallerHold(caller string) func(limit limitstate.Limit, struck int) {
	return func(limit limitstate.Limit, struck int) {
		held, _ := c.heldScope(c.appScope)
		held.Stops, held.StopsName = githubrate.StopsCaller, caller
		c.addHold(limit, held, struck)
	}
}

// AppLimitReport is a report, on counter, of a limit recorded under AppScope for app's calls, as the
// App client that records a limited answer reports it (recordRESTLimit, reportHold): a hold on the
// App in the App's github_rate message. Dispatch reports so the App limits the listener's webhook
// redelivery sweep forwards to it, which main's Dispatch reported from the sweep's own client while
// it ran the sweep. Nil where app or counter is nil.
func AppLimitReport(app *auth.AppConfig, counter *githubrate.Counter) func(limit limitstate.Limit) {
	if app == nil || counter == nil {
		return nil
	}
	c := &Client{rate: counter, rateApp: app.ClientID, appScope: AppScope}
	if app.ID > 0 {
		c.rateApp = strconv.FormatInt(app.ID, 10)
	}
	return func(limit limitstate.Limit) { c.reportHold(limit, 0) }
}

func (c *Client) addHold(limit limitstate.Limit, held limitstate.Held, struck int) {
	if c == nil || c.rate == nil {
		return
	}
	if holds := c.rate.Accumulator(); holds != nil {
		holds.AddHold(held.Key, limitstate.HoldOf(limit, held, struck))
	}
}

func (c *Client) heldScope(scope string) (limitstate.Held, bool) {
	if scope == c.appScope || (scope == GraphQLScope && c.appScope == AppScope) {
		held := limitstate.Held{Key: githubrate.AppKey(c.rateApp), Kind: githubrate.ScopeApp, ID: c.rateApp, Stops: githubrate.StopsAll}
		if scope == GraphQLScope {
			held.Stops, held.StopsName = githubrate.StopsResource, githubrate.GraphQL
		}
		return held, true
	}
	rest, graphQL := strings.CutPrefix(scope, graphQLScopePrefix)
	var held limitstate.Held
	if id, ok := strings.CutPrefix(rest, installationScopePrefix); ok {
		held = limitstate.Held{Key: id, Kind: githubrate.ScopeInstallation, ID: id, Stops: githubrate.StopsAll}
	} else if id, ok := strings.CutPrefix(rest, userScopePrefix); ok {
		held = limitstate.Held{Key: githubrate.None, Kind: githubrate.ScopeUser, ID: id, Stops: githubrate.StopsAll}
	} else {
		return limitstate.Held{}, false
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

// AppScope is the scope of every call the primary App's JWT signs: installation lookups, token
// mints and the App webhook's delivery endpoints, which GitHub budgets as the App's. A client
// NewCancelClient builds signs as another App, whose calls GitHub budgets apart, and records them
// under AppIDScope instead.
const AppScope = "app"

// AppIDScope is the scope of every call the JWT of the App whose numeric ID is id signs, for a
// client of an App other than the primary one (NewCancelClient): `app:<id>`, so a limit either App
// meets holds that App's calls alone.
func AppIDScope(id int64) string { return "app:" + strconv.FormatInt(id, 10) }

// InstallationScope is the scope of every call made with installation id's token, which GitHub
// budgets as that installation's. It is exported so a caller outside this package -- a poller
// that budgets its own passes against an installation's limit -- can name the scope its
// requests are counted under.
func InstallationScope(id int64) string { return installationScopePrefix + strconv.FormatInt(id, 10) }

// GraphQLScope is the App's GraphQL scope, which every query reads before it is sent. A query is
// charged in points against a budget apart from the REST calls made with the same token, and
// GitHub answers a query past it with HTTP 200 and an `errors` entry of type RATE_LIMITED rather
// than with the 403 or 429 a REST call over its budget gets (GraphQLRateLimit).
//
// It holds a limit met with a token this client did not mint and that names no GitHub user, which
// names no installation (TokenScope): that limit holds every installation's queries, more than
// GitHub asks for, and it is all this client knows to hold. A limit met with a token this client
// minted is held for that installation: a primary limit under the installation's own GraphQL scope,
// `graphql:installation:<id>`, which holds that installation's queries alone and leaves its REST
// calls and every other installation's queries going, and a secondary limit under
// InstallationScope. After a secondary refusal Dispatch also pauses the App's installation queries
// under this scope for GitHub's indicated wait. This is a precaution, not an assumption that GitHub
// counts all installations together. User tokens do not read or record this scope.
const GraphQLScope = "graphql"

// UserScope is the scope of every call made with a user access token of the GitHub user whose
// numeric id is id (UserCredential): `user:<id>`. GitHub budgets such a token's REST calls as that
// user's, apart from the App and from every installation, so a limit one user meets holds that
// user's calls alone, and never the App's or another user's. It names the numeric user and never a
// token, so a successor token after a refresh or a relink is held by the limits its predecessor
// met: the user's rate history survives the rotation.
func UserScope(id int64) string { return userScopePrefix + strconv.FormatInt(id, 10) }

// Credential is the token a repository read is made with, and so the scope GitHub budgets it
// under: an installation token this client minted (InstallationCredential), held and recorded
// under its installation's scopes as every installation call is, or a person's user access token
// (UserCredential), held and recorded under its numeric user's scopes alone: UserScope, and
// `graphql:user:<id>` for its queries. The zero value names no token.
type Credential struct {
	token string
	user  int64
}

// InstallationCredential is token, an installation token, as a Credential.
func InstallationCredential(token string) Credential { return Credential{token: token} }

// UserCredential is token, a user access token of the GitHub user whose numeric id is
// githubUserID, as a Credential.
func UserCredential(token string, githubUserID int64) Credential {
	return Credential{token: token, user: githubUserID}
}

// GitHubUserID is the numeric GitHub user whose user access token as is, and 0 for an
// installation token.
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

// AppHolds carries into the client's shared limits an App limit that another process met and has
// not yet recorded there. The listener's webhook redelivery sweep keeps such a limit in its bucket
// until Dispatch acknowledges it; main's Dispatch, which ran the sweep, wrote the limit to the
// shared limits before the sweep's refusal returned, so each of its other App calls held at once.
// A carry commits a limit to the shared limits before it clears it where it waited, so a limit
// another process carries after this read is in the shared limits the client reads next.
//
// It answers the call's admission (AppAdmission). Where the holds cannot be read, AppHolds takes
// the process's one slot, and waits until the App call ahead of it releases it before it answers,
// so that a limit GitHub answers that call with holds the next one. The wait lasts as long as ctx
// allows, with no deadline of its own, and a wait that ctx ends answers an error that wraps
// ErrAppCallNotAdmitted. An error that wraps a *RateLimitError that is Held holds the call as a
// limit in the shared limits does. Any other error is logged, and the call goes out as the shared
// limits allow. It bounds its own reads by AppHoldsTimeout. The client frees a slot by the call's
// own deadline and the record's, even while the call hangs (appSlot).
//
// The limit this leaves (A1): while Dispatch cannot read the bucket, its App-JWT calls go one at a
// time per process; a call waits at most until the call ahead of it is answered, and a caller whose
// remaining deadline is shorter than that wait plus GitHub's answer time can fail where main's
// would succeed; at most 1 refused App-JWT request per process per GitHub-stated wait. A cached
// lookup's shared fetch spends none of its own budget on the wait (fetchBudget), so its network
// time is main's.
type AppHolds func(ctx context.Context) (AppAdmission, error)

// AppAdmission is how AppHolds admitted one App call. Release frees the slot the call took; nil
// where it took none. The client calls it once every trip of the call (redirects included) has
// ended and any limit GitHub gave is recorded in the shared limits, or once the call was refused
// before it went out, or once the call's bound has passed (appSlot). It may be called more than
// once, and frees only the slot its own call took, never one a later call has taken since. Refused
// takes the wait of a refusal GitHub answered the call with, as the answer comes and before the
// client records it in the shared limits, which may be slow or fail, so that every other App call
// of the process holds at once; nil takes none.
type AppAdmission struct {
	Release func()
	Refused func(wait time.Duration)
}

// AppHoldsTimeout bounds one read of the holds AppHolds carries; the wait for another call's
// slot lasts as long as the context the client gives allows (readAppHolds).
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

const (
	installationLookupCalls       = 1
	listingDeadlinePages          = 21
	installationListCalls         = listingDeadlinePages
	installationRepositoriesCalls = installationLookupCalls + 1 + listingDeadlinePages
)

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

const installationsCacheKey = "installations"

const installationsCacheTTL = 10 * time.Minute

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

// Installation resolves the App installation covering owner/repo and checks
// its Contents permission. A GitHub 404 is ErrNoInstallation; a suspended installation is
// ErrInstallationSuspended; a missing or "none" Contents permission is ErrNoContentsRead. Does not
// consult RepositoryToken's installationID cache (c.repositories): that cache exists
// so RepositoryToken can skip resolving owner/repo again before minting a
// token by ID, but GitHub's installation-lookup endpoint already takes
// owner/repo directly in one GET -- there is no separate "resolve the ID"
// round trip here to skip, and a permissions check must read GitHub's
// current answer every call regardless (that is this function's whole job;
// a cached ID doesn't carry cached permissions with it, and an org admin can
// revoke a permission between calls).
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

// DeliveryPermissions resolves the App installation covering owner/repo and checks its Actions
// and Pull-requests permissions (LEGION-567's delivery timeline: the reconcile lists workflow
// runs/jobs and merged pull requests, never Contents). A GitHub 404 is ErrNoInstallation; a
// missing or "none" Actions permission is ErrNoActionsRead; a missing or "none" Pull-requests
// permission is ErrNoPullRequestsRead -- checked in that order, so a caller showing one error at
// a time names Actions first.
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

// Installed says whether the App is installed on owner/repo, from the same installation lookup
// Installation and DeliveryPermissions make, with no permission check: GitHub's 404 is false. A
// nil client is ErrNoAppKey; any other failure of the lookup is returned as it is.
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

type installationPermissionAccess struct {
	value string
	text  bool
}

func (a *installationPermissionAccess) UnmarshalJSONFrom(dec *jsontext.Decoder) error {
	var access any
	err := jsonv2.UnmarshalDecode(dec, &access)
	a.value, a.text = access.(string)
	return err
}

// UnmarshalJSON decodes GitHub's permissions object into both its forms. The whole form is read
// as values of any kind and keeps the strings: GitHub documents a string for every permission
// today, and a value of another kind, a permission GitHub adds later, must fail no decode of an
// installation, which every path that resolves one shares (RepositoryToken, DeliveryPermissions,
// CheckSource, Installed).
func (p *installationPermissions) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &p.read); err != nil {
		return err
	}
	var named map[string]installationPermissionAccess
	if err := json.Unmarshal(data, &named); err != nil {
		return err
	}
	p.named = make(map[string]string, len(named))
	for permission, access := range named {
		if access.text {
			p.named[permission] = access.value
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

// ListInstallations lists every installation of this App (GET /app/installations,
// JWT-authenticated, paginated). It caches the answer, including an empty list, for
// installationsCacheTTL: installation membership changes on human timescales.
func (c *Client) ListInstallations(ctx context.Context) ([]Installation, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installations.get(ctx, installationsCacheKey, installationListCalls, c.listInstallations)
}

// ReadInstallations is ListInstallations as GitHub answers it now, read past the list cache and
// leaving that cache as it was. Like every installation lookup, it refreshes the grants a token
// mint can reuse. The rate reading lists the App's installations at every pass: the list cache's
// ten minutes are the reading's whole interval, so through it a pass could miss a change for up
// to a pass and name a count GitHub no longer answers.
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
	var items int
	walk := pageWalk{perPage: installationsPerPage, maxPages: installationListingPages, capped: errInstallationPages, items: &items}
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
		items = len(payload)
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

// AppIdentity is the App's numeric id and its slug as GitHub's GET /app answers them to the App's
// JWT. The configuration's own id and slug can be absent (the JWT names the App by its client ID
// alone, and an end-to-end App has neither), and GitHub's answer is the one each of them is a
// copy of.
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

// RepositoryToken returns a live installation token for owner/repo. With an App key, it
// caches the repository's installation and forgets it if the mint fails. A repository reader
// obtains its token from the configured source instead.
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

// RepositoryTokenWithStatuses returns the token the App key minted and whether GitHub
// granted Commit statuses read on that token. A repository-only reader cannot call it.
//
// The installation's permissions are remembered separately and can change while a token lives.
// The token's own permissions decide whether its caller reads commit statuses. A grant taken
// away while a token lives can still cause a refused status read, costing the head its statuses
// alone.
func (c *Client) RepositoryTokenWithStatuses(ctx context.Context, owner, repo string) (string, bool, error) {
	if c == nil {
		return "", false, ErrNoAppKey
	}
	token, minted, err := c.repositoryTokenGrants(ctx, owner, repo)
	return token, minted.permissions.Statuses == "read", err
}

// TokenGrants is the permissions GitHub granted an installation token, by GitHub's name of each
// (pull_requests, checks, actions, ...), as the mint answered them. It is shared: no caller
// changes it.
type TokenGrants map[string]string

// Reads reports whether the token may read what permission guards.
func (g TokenGrants) Reads(permission string) bool {
	access := g[permission]
	return access == "read" || access == "write"
}

// RepositoryTokenGrants is RepositoryToken with the permissions GitHub granted that token, for a
// caller that answers a read from what Dispatch stores and must hold the grant GitHub's read would
// need. A repository reader's token, whose grants this client never sees, holds none.
func (c *Client) RepositoryTokenGrants(ctx context.Context, owner, repo string) (string, TokenGrants, error) {
	if c != nil && c.repositoryTokens != nil {
		token, err := c.RepositoryToken(ctx, owner, repo)
		return token, nil, err
	}
	if c == nil {
		return "", nil, ErrNoAppKey
	}
	token, minted, err := c.repositoryTokenGrants(ctx, owner, repo)
	return token, minted.granted, err
}

func (c *Client) repositoryTokenGrants(ctx context.Context, owner, repo string) (string, cachedToken, error) {
	name := owner + "/" + repo
	installationID, err := c.installationID(ctx, owner, repo)
	if err != nil {
		return "", cachedToken{}, err
	}
	minted, err := c.token(ctx, installationID)
	if err != nil {
		var refused *restPermitRefusal
		if !errors.As(err, &refused) {
			c.repositories.forget(name)
		}
		return "", cachedToken{}, err
	}
	return minted.token, minted, nil
}

const installationRepositoriesPerPage = 100

// ListInstallationRepositoriesByID lists the repositories of one installation. It uses the
// installation ID to mint a token without a repository name and caches the list per installation.
func (c *Client) ListInstallationRepositoriesByID(ctx context.Context, installationID int64) ([]string, error) {
	if c == nil || c.key == nil {
		return nil, ErrNoAppKey
	}
	return c.installationRepos.get(ctx, installationID, installationRepositoriesCalls, func(ctx context.Context) ([]string, error) {
		return c.ReadInstallationRepositoriesByID(ctx, installationID)
	})
}

// ReadInstallationRepositoriesByID is ListInstallationRepositoriesByID as GitHub answers it now,
// read past the repository cache and leaving that cache as it was. The merge-state reader resolves
// a topic's lossy repository spelling from this list once for each trigger it owes, so a cached
// list taken before a repository was installed or renamed would resolve that trigger without it.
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

// GraphQL posts query/variables to the API origin's /graphql endpoint with an installation token,
// returning GitHub's complete JSON response body (an `{data, errors}` envelope the caller
// decodes) when it fits within the response limit. If reading fails, it returns the received
// bytes, status and headers beside the error, so the native receipts keep any price GitHub sent
// without hiding the failed transfer.
//
// It is held by three of the shared rate limits. The token's own installation scope holds it with
// every limit recorded there but a REST call's primary limit, which GitHub counts apart from
// GraphQL points (Limits.SharedWait); the installation's GraphQL scope (`graphql:installation:<id>`)
// holds it as that installation's GraphQL budget, and GraphQLScope as the App's, which holds a
// limit no installation names and a secondary limit any installation's query met, for GitHub's own
// wait: a query sent while any of them is in force is not sent at all and answers a held
// *RateLimitError, and an answer GraphQLRateLimit reads as a GraphQL limit -- which the REST
// classifier cannot see, since GitHub answers one with HTTP 200 as readily as with 403 -- is
// recorded and returned as that error rather than as an answer. The caller therefore never has to
// tell a rate-limited 200 from a good one. A 403 or 429 whose status, headers or errors entries
// name a limit, and a 200 whose errors entries say the query was refused for a limit, are that
// limit, recorded under the same scope even when the body was cut off after what names it.
// A cut-off refusal returns the status and headers without the incomplete response bytes.
//
// Which scope that limit is recorded under is which of GitHub's two limits it is, and whose token
// met it (recordGraphQLLimit). The REST transport records a limit under the scope that sent the
// request; GraphQL decides which scope to hold after reading the answer.
//
// A held limit and a limit read in an answer are noted on the attempt ctx carries (githubreads),
// here and not by send, which notes no limit GitHub answers: GitHub answers a spent GraphQL
// budget with 200, which no reading of the status alone can see. The limit GraphQLRateLimit reads
// is noted once recordGraphQLLimit has recorded it, so the cause carries the wait every process
// now holds. At 200 the pacing error takes its wording from the provider's error entries or
// headers, never the query's data. A delivered answer can still ask Dispatch to wait, without being
// a quota refusal. The data can be a private repository's, and the server's log keeps
// the cause, so neither the note nor the error the
// caller is given carries it, however a loop wraps and notes that error. The caller is given the
// answer's body as the first result beside the error, and reads the data there if at all.
// Without Limits, the client still notes REST-shaped rate limits and records confirmed quota
// refusals if quota observation is enabled, without recording a shared hold.
func (c *Client) GraphQL(ctx context.Context, token string, query string, variables any) ([]byte, int, http.Header, error) {
	body, status, header, _, err := c.GraphQLTimed(ctx, token, query, variables, GraphQLTargeted)
	return body, status, header, err
}

// GraphQLLane selects a slot for an installation's read.
type GraphQLLane bool

const (
	// GraphQLTargeted is reserved for event repairs and other targeted reads.
	GraphQLTargeted GraphQLLane = false
	// GraphQLBulk is for census pages, searches and rollup batches.
	GraphQLBulk GraphQLLane = true
)

// GraphQLTimes separates time spent sending a request and reading its answer from slot acquisition.
type GraphQLTimes struct {
	GitHub time.Duration
	Wait   time.Duration
	Sent   bool
}

// GraphQLTimed sends a query in lane and reports the request and slot times, including on errors.
func (c *Client) GraphQLTimed(ctx context.Context, token, query string, variables any, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	return c.graphQLAs(ctx, InstallationCredential(token), query, variables, responseLimit, lane)
}

type graphQLRequest struct {
	Query     string `json:"query"`
	Variables any    `json:"variables"`
}

func (c *Client) graphQLAs(ctx context.Context, as Credential, query string, variables any, limit int64, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	var times GraphQLTimes
	if c == nil {
		return nil, 0, nil, times, ErrNoAppKey
	}
	payload, err := json.Marshal(graphQLRequest{Query: query, Variables: variables})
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
		waitCtx, cancel := c.RequestDeadline.WithTimeout(clock.Real(), ctx, c.callTimeout())
		began := c.RateLimitClock.Now()
		release, err := slots.TakeGraphQLSlot(waitCtx, installationID, bool(lane))
		times.Wait = c.RateLimitClock.Now().Sub(began)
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
	sending, notes := githubreads.Hold(ctx)
	body, status, header, err := c.send(sending, installation, scopes, target, c.bearer(as), payload, limit, &times)
	retainAnswer(body, err == nil)
	if err != nil {
		if limited, secondary := c.cutOffGraphQLLimit(status, header, body); limited != nil {
			notes.Drop()
			limited.Incomplete = true
			c.recordGraphQLLimit(ctx, installation, as.user != 0, limited, secondary)
			noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
			return nil, status, header, times, limited
		}
		notes.Keep()
		return body, status, header, times, err
	}
	notes.Keep()
	if c.limits == nil {
		if limited := rateLimitAt(status, header, body, c.limitNow()); limited != nil {
			noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
		}
		return body, status, header, times, nil
	}
	var limited *RateLimitError
	var secondary bool
	unfinished := bytes.HasPrefix(bytes.TrimSpace(body), []byte("{")) && !json.Valid(body)
	if unfinished {
		limited, secondary = c.cutOffGraphQLLimit(status, header, body)
	} else {
		limited, secondary = GraphQLRateLimit(status, header, body, c.limitNow())
	}
	if limited == nil {
		return body, status, header, times, nil
	}
	if unfinished {
		limited.Incomplete = true
		body = nil
	}
	c.recordGraphQLLimit(ctx, installation, as.user != 0, limited, secondary)
	noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
	return body, status, header, times, limited
}

func (c *Client) cutOffGraphQLLimit(status int, header http.Header, body []byte) (*RateLimitError, bool) {
	if c.limits == nil {
		return nil, false
	}
	evidence := readGraphQLLimitEvidence(status, body)
	refused := status == http.StatusForbidden || status == http.StatusTooManyRequests
	if !refused && evidence.kind == githubrate.NoLimit {
		return nil, false
	}
	return evidence.pacingLimit(status, header, body, c.limitNow())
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
		c.rememberHold(installation, c.holdFor(limited.Wait, false), false)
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
		c.rememberHold(installation, c.holdFor(limited.Wait, true), false)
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

func limitCause(secondary bool) githubrate.Cause {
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

// Token returns an installation access token, minting one only when the
// cached token is within tokenExpirySlack of GitHub's expiry.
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
		return cachedToken{}, fmt.Errorf("POST %s: %w", ShownBody(target), &mintRefusedError{status: status, text: StatusText(status, body)})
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
	fresh := cachedToken{token: payload.Token, expires: payload.ExpiresAt, permissions: permissions, granted: granted}
	c.mu.Lock()
	c.rememberTokenLocked(payload.Token, installationID, payload.ExpiresAt)
	c.tokens[installationID] = fresh
	c.mu.Unlock()
	return fresh, nil
}

func (c *Client) rememberTokenLocked(token string, installationID int64, expires time.Time) {
	if c.rate != nil {
		c.rate.RegisterInstallation(token, strconv.FormatInt(installationID, 10), c.rateApp)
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

// CheckSource proves end to end that the App can read owner/repo: the
// installation exists with Contents: read, a token mints, and the repository
// resolves under that token. Failures a human can fix are the typed errors
// above; anything else is an upstream failure.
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
		return Source{}, &failedAnswer[[]byte]{method: http.MethodGet, target: target, status: status, detail: body}
	}
	return Source{InstallationID: installation.ID, AppSlug: installation.AppSlug}, nil
}

// AppID is the numeric id of the App this client signs as, 0 where its configuration names none.
func (c *Client) AppID() int64 {
	if c == nil {
		return 0
	}
	return c.app.ID
}

// TokenScope is the shared rate-limit scope of a call made with token: its installation's when
// this client minted the token, until the next mint after its expiry forgets it, and empty
// otherwise, since nothing then says whose it is.
func (c *Client) TokenScope(token string) string {
	if minted, ok := c.mintedToken(token); ok {
		return InstallationScope(minted.installation)
	}
	return ""
}

// RegisterInstallationToken makes token, a token of installation that this client did not mint,
// such as a placeholder a credential broker released for that installation's token, scope its
// calls as installation's (TokenScope) and count them under it, as a minted token's are, until
// expires.
func (c *Client) RegisterInstallationToken(token string, installation int64, expires time.Time) {
	if c == nil || token == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.rememberTokenLocked(token, installation, expires)
}

// SeeInstallation tells the client's counter (WithRateCounter) of app's installation on account,
// whose token the caller registers (RegisterInstallationToken) though no client of it minted it,
// such as a placeholder a credential broker released: an installation no list of the process
// names is in its github_rate set from then (githubrate.Counter.SeeInstallation).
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

// RateBucket validates a reading against this process's established counter window.
// A client without a Counter returns the reading unchanged.
func (c *Client) RateBucket(installationID int64, resource string, bucket githubrate.Bucket) (githubrate.Bucket, error) {
	if c == nil || c.rate == nil {
		return bucket, nil
	}
	return c.rate.Observe(strconv.FormatInt(installationID, 10), resource, bucket)
}

// OwnCalls is installation id's own calls on each of its two counters, REST core and GraphQL, by
// caller kind, since each counter's last reset, and the GraphQL points those GraphQL calls measured
// and the bound of the points it could not measure, each by caller kind, all four read at once
// (githubrate.Counter.OwnWithPoints): the calls of every client that counts on this client's
// Counter, which in Dispatch is the whole process's. All four are empty, never nil, for a client
// built without one (WithRateCounter).
func (c *Client) OwnCalls(installationID int64) (core, graphql, points, bound map[string]int) {
	if c == nil || c.rate == nil {
		return map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	}
	return c.rate.OwnWithPoints(strconv.FormatInt(installationID, 10), true)
}

// RateReading gives a GET /rate_limit reading of installation id's counter of resource to the
// client's Counter (githubrate.Counter.ObserveReading), whose count enters the Counter's live
// observations even at 0 used. A client without a Counter keeps nothing.
func (c *Client) RateReading(installationID int64, resource string, bucket githubrate.Bucket) {
	if c == nil || c.rate == nil {
		return
	}
	c.rate.ObserveReading(strconv.FormatInt(installationID, 10), resource, bucket)
}

// RateAdmit admits one wire attempt of the CI repair against installation id's counter of
// resource on the client's Counter (githubrate.Counter.Admit): under the Counter's lock it compares
// the highest live count and the repair's charges with ceiling, and charges an admitted attempt to
// the Ticket it answers. A client without a Counter admits nothing and answers NeedProbe.
func (c *Client) RateAdmit(installationID int64, resource string, ceiling func(githubrate.Window) int, freshFor time.Duration,
	probed bool) (*githubrate.Ticket, githubrate.AdmitResult) {
	if c == nil || c.rate == nil {
		return nil, githubrate.AdmitResult{Verdict: githubrate.NeedProbe}
	}
	return c.rate.Admit(strconv.FormatInt(installationID, 10), resource, ceiling, freshFor, probed)
}

// RateRepairCount answers installation id's highest live count of resource and the CI repair's
// open and pending charges of that counter, the sum RateAdmit compares, without charging anything
// (githubrate.Counter.RepairCount). ok is false where no count is live or the client has no Counter.
func (c *Client) RateRepairCount(installationID int64, resource string) (w githubrate.Window, charges int64, ok bool) {
	if c == nil || c.rate == nil {
		return githubrate.Window{}, 0, false
	}
	return c.rate.RepairCount(strconv.FormatInt(installationID, 10), resource)
}

// ReadRateLimit asks GitHub for installation id's REST core and GraphQL counters with the
// installation's own token (GET /rate_limit, which GitHub charges to neither), gives both to the
// client's Counter (RateReading), and returns them as GitHub named them, each with GitHub's reset.
// A reading whose reset conflicts with the window the Counter holds leaves that window as it was
// and still enters the Counter's live observations, which RateAdmit compares.
func (c *Client) ReadRateLimit(ctx context.Context, installationID int64) (core, graphql githubrate.Bucket, err error) {
	if c == nil {
		return core, graphql, ErrNoAppKey
	}
	token, err := c.Token(ctx, installationID)
	if err != nil {
		return core, graphql, fmt.Errorf("mint a token of installation %d: %w", installationID, err)
	}
	body, status, header, err := c.Read(ctx, token, "/rate_limit")
	if err == nil {
		err = CheckResponse(status, header, body)
	}
	if err != nil {
		return core, graphql, fmt.Errorf("GET /rate_limit of installation %d: %w", installationID, err)
	}
	if core, graphql, err = githubrate.RateLimitBuckets(body); err != nil {
		return core, graphql, err
	}
	c.RateReading(installationID, githubrate.Core, core)
	c.RateReading(installationID, githubrate.GraphQL, graphql)
	return core, graphql, nil
}

// AppJWTCalls is the answered calls the App's JWT signed since the client's Counter was made, by
// caller kind (githubrate.Counter.AppJWT): every client's that counts on it, which in Dispatch is
// the whole process's. It is empty, never nil, for a client built without a Counter.
func (c *Client) AppJWTCalls() map[string]int {
	if c == nil || c.rate == nil {
		return map[string]int{}
	}
	return c.rate.AppJWT()
}

// SecondaryUntil is the end of the latest secondary limit GitHub answered one of installation
// id's tokens with, as the client's Counter noted it from GitHub's answer
// (githubrate.Counter.SecondaryUntil), and the zero time when none was or the client has no
// Counter. The Counter is the process's, so the limits every client of the process that counts
// through it met are here, and another process's are not.
func (c *Client) SecondaryUntil(installationID int64) time.Time {
	if c == nil || c.rate == nil {
		return time.Time{}
	}
	return c.rate.SecondaryUntil(strconv.FormatInt(installationID, 10))
}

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
	limited, _, appAdmission, abort := c.heldLimit(ctx, scope, true)
	if appAdmission.Release != nil {
		defer appAdmission.Release()
	}
	if abort != nil {
		return nil, 0, nil, abort
	}
	if limited != nil {
		noteFailure(ctx, limited)
		c.countRefused(ctx, scope, "Bearer "+token, githubrate.GraphQL)
		return nil, 0, nil, limited
	}
	held := func() error {
		if held := c.heldGraphQL(ctx, graphQLScopes); held != nil {
			noteFailure(ctx, held)
			c.countRefused(ctx, held.Scope, "Bearer "+token, githubrate.GraphQL)
			return held
		}
		if held, _ := c.heldShared(ctx, scope, true); held != nil {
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

// Ref resolves branch to its commit SHA under an installation token
// (`GET /repos/{owner}/{repo}/commits/{branch}`). That read resolves any
// commit-ish, so a SHA, `main~1` or `refs/heads/main` resolves too: Ref answers
// a head, and it does not prove that branch names a branch. A source's save
// proves that with Branch. GitHub answers a value that resolves to nothing with
// 422 and a repository it cannot find or the installation cannot see with 404;
// both are ErrNoBranch. An empty repository answers 409 per GitHub's docs,
// which passes through as a read error.
// It asks for the SHA alone (`Accept: application/vnd.github.sha`), so the
// commit's file list, which GitHub's JSON answer carries, never counts
// against responseLimit. An answer that is not one whole commit id (commitid.Valid) is an error,
// never a SHA: a Dir read at it would answer an empty model.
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
		return "", &failedAnswer[[]byte]{method: http.MethodGet, target: target, status: status, detail: body}
	}
	sha := strings.TrimSpace(string(body))
	if !commitid.Valid(sha) {
		return "", fmt.Errorf("commit for %s/%s@%s: GitHub answered no commit SHA (%d bytes)", owner, repo, branch, len(body))
	}
	return sha, nil
}

// Branch proves branch is the name of a branch owner/repo has and answers its head commit SHA,
// with one exact read under an installation token (`GET /repos/{owner}/{repo}/git/ref/heads/{branch}`,
// the name path-escaped so a `/` in it travels as %2F). A source's save checks its branch with
// Branch rather than Ref: Ref's `commits/{ref}` resolves any commit-ish, so a SHA, `main~1`,
// `HEAD` or `refs/heads/main` would pass it and be stored as the branch, while the exact read
// answers 404 for every one of them and for a prefix of a branch's name. 404 (no such branch,
// or a repository GitHub cannot find or the installation cannot see), 409 (an empty repository)
// and 422 are ErrNoBranch. A 200 naming another ref, or carrying no whole commit id, is ErrNoBranch
// too: GitHub's exact read never answers one, but the check does not trust that it cannot.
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
	case http.StatusNotFound:
		return "", fmt.Errorf("%w: %w", noBranch, ErrBranchRefNotFound)
	case http.StatusConflict, http.StatusUnprocessableEntity:
		return "", noBranch
	default:
		return "", &failedAnswer[[]byte]{method: http.MethodGet, target: target, status: status, detail: body}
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

// Dir is one directory listing at a commit: the directory's own tree object
// id (identical files give an identical SHA, whatever else the commit
// changed) and the files its keep rule accepts.
type Dir struct {
	SHA   string
	Files []DirFile
}

// DirFile is one file directly inside the directory that the listing's keep
// rule accepts.
type DirFile struct {
	Name string
	Path string
	SHA  string
	Size int64
}

type gitTreeResponse struct {
	SHA  string `json:"sha"`
	Tree []struct {
		Path string `json:"path"`
		Mode string `json:"mode"`
		Type string `json:"type"`
		SHA  string `json:"sha"`
		Size int64  `json:"size"`
	} `json:"tree"`
}

// Dir lists the files directly inside dir at commit sha that keep accepts with
// one subtree read (`GET /repos/{owner}/{repo}/git/trees/{sha}:{dir}`): only
// the directory's own entries come back, so a large repository elsewhere
// cannot push the response past the read cap. GitHub's 404 for a commit
// without dir is an empty Dir (a valid, empty model). An entry counts when
// keep accepts its name and its kind, read with notes.GitKind from its type
// and mode, the rule notes.ReadSet takes for a directory on disk: notes.IsNote
// for the notes of .dispatch/architecture, which keeps the regular blobs (mode
// 100644 / 100755) named *.md, and specgraph.IsFile for the spec files of
// .dispatch/spec, which keeps those named *.yaml; each skips symlinks
// (120000), submodules, and nested directories. A listing GitHub answers
// truncated is ErrTreeTruncated — it cannot be trusted, so the sync fails
// whole. dir is a plain repo-relative path, no leading slash.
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
		return Dir{}, &failedAnswer[[]byte]{method: http.MethodGet, target: target, status: status, detail: body}
	}
	var tree struct {
		gitTreeResponse
		Truncated bool `json:"truncated"`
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

type gitTreeObject struct {
	sha  string
	mode string
}

func (entry gitTreeObject) subtree() string {
	if entry.mode == "040000" {
		return entry.sha
	}
	return ""
}

func (entry gitTreeObject) leaf() gitTreeObject {
	if entry.subtree() != "" {
		return gitTreeObject{}
	}
	return entry
}

func (c *Client) gitTree(ctx context.Context, token, owner, repo, sha string) (map[string]gitTreeObject, error) {
	repoFull := owner + "/" + repo
	body, _, err := c.readRepositoryJSON(ctx, token, RepoPath(owner, repo)+"/git/trees/"+url.PathEscape(sha), repoFull)
	if err != nil {
		return nil, err
	}
	var tree struct {
		gitTreeResponse
		Truncated *bool `json:"truncated"`
	}
	if err := json.Unmarshal(body, &tree); err != nil {
		return nil, fmt.Errorf("decode tree %s@%s: %w", repoFull, sha, ShownErr(err))
	}
	if tree.Truncated != nil && *tree.Truncated {
		return nil, fmt.Errorf("%w: %s@%s", ErrTreeTruncated, repoFull, sha)
	}
	if tree.SHA != sha || tree.Truncated == nil || tree.Tree == nil {
		return nil, fmt.Errorf("GitHub did not return the complete tree %s@%s", repoFull, sha)
	}
	entries := make(map[string]gitTreeObject, len(tree.Tree))
	for _, entry := range tree.Tree {
		var kind string
		switch entry.Mode {
		case "040000":
			kind = "tree"
		case "100644", "100755", "120000":
			kind = "blob"
		case "160000":
			kind = "commit"
		}
		if kind == "" || entry.Type != kind || !commitid.Valid(entry.SHA) || commitid.Zero(entry.SHA) ||
			entry.Path == "" || entry.Path == "." || entry.Path == ".." || strings.ContainsAny(entry.Path, "/\x00") {
			return nil, fmt.Errorf("tree %s@%s has an invalid entry at %q", repoFull, sha, entry.Path)
		}
		if _, exists := entries[entry.Path]; exists {
			return nil, fmt.Errorf("tree %s@%s has duplicate entries at %q", repoFull, sha, entry.Path)
		}
		entries[entry.Path] = gitTreeObject{sha: entry.SHA, mode: entry.Mode}
	}
	return entries, nil
}

// CommitTree reads the root tree of a commit.
func (c *Client) CommitTree(ctx context.Context, token, owner, repo, sha string) (string, error) {
	commit, err := c.GitCommit(ctx, token, owner, repo, sha)
	return commit.Tree, err
}

// GitCommit is a commit's root tree, its parents, its committer date and its message, as GitHub's
// git data names them; CommittedAt is zero where GitHub answered no date, or one that is no RFC 3339
// time.
type GitCommit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
	Message     string
}

// GitCommit reads the root tree, the parents, the committer date and the message of a commit (`GET /repos/{owner}/{repo}/git/commits/{sha}`).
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
		Message string `json:"message"`
	}
	if err := json.Unmarshal(body, &commit); err != nil {
		return GitCommit{}, fmt.Errorf("decode commit tree: %w", err)
	}
	if commit.SHA != sha || !commitid.Valid(commit.Tree.SHA) {
		return GitCommit{}, fmt.Errorf("commit %s: GitHub answered another commit or no whole root tree", sha)
	}
	committed, _ := time.Parse(time.RFC3339, commit.Committer.Date)
	answer := GitCommit{Tree: commit.Tree.SHA, Parents: make([]string, len(commit.Parents)), CommittedAt: committed.UTC(), Message: commit.Message}
	for i, p := range commit.Parents {
		if !commitid.Valid(p.SHA) {
			return GitCommit{}, fmt.Errorf("commit %s: GitHub answered a parent that is no whole commit", sha)
		}
		answer.Parents[i] = p.SHA
	}
	return answer, nil
}

// DirFiles reads every file of a Dir listing (one blob read each, base64),
// keyed by file name. The bounds are the notes package's: a listing over
// notes.MaxFiles files or notes.MaxSetSize bytes in sum is
// notes.ErrSetTooLarge (notes.CheckSet), and a file whose listed size exceeds
// notes.MaxFileSize is notes.ErrFileTooLarge (notes.CheckSize), each before
// any blob is fetched, and so is a decoded blob over MaxFileSize; a blob that
// vanished between the listing and the read fails the whole set. A path is
// GitHub's text (Dir), so the errors of notes.CheckSet and notes.CheckSize
// name it as ShownBody shows it.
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
			return nil, &FileError{path: file.Path, err: err}
		}
		files[file.Name] = content
	}
	return files, nil
}

// FileError is why DirFiles could not read one file. Its text can name the file.
type FileError struct {
	path string
	err  error
}

func (e *FileError) Error() string { return e.err.Error() }

func (e *FileError) Unwrap() error { return e.err }

// Unnamed is e with a text that does not name its file, for a line of the log. The refusal of a file
// past the size limit still names it, so a caller logs that one by its class.
func (e *FileError) Unnamed() error { return &unnamedFileError{e} }

type unnamedFileError struct{ *FileError }

func (e *unnamedFileError) Error() string {
	return strings.ReplaceAll(e.err.Error(), inBrackets(e.path), "")
}

func inBrackets(path string) string { return " (" + ShownBody(path) + ")" }

func (c *Client) blob(ctx context.Context, token, repoBase, path, sha string) ([]byte, error) {
	target := repoBase + "/git/blobs/" + url.PathEscape(sha)
	body, status, _, err := c.readREST(ctx, http.MethodGet, target, token, restOptions{scope: c.TokenScope(token), limit: blobResponseLimit})
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, githubreads.OfKind(kindOfStatus(status), fmt.Errorf("GET %s%s: %s", ShownBody(target), inBrackets(path), StatusText(status, body)))
	}
	var payload struct {
		Content  string `json:"content"`
		Encoding string `json:"encoding"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("decode blob %s%s: %w", ShownBody(sha), inBrackets(path), ShownErr(err))
	}
	return decodeContent("blob "+ShownBody(sha)+inBrackets(path), path, payload.Encoding, payload.Content)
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
