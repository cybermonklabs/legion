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

// Typed access-check failures. Handlers surface these verbatim to the human
// configuring a source; anything else is a genuine upstream failure.
var (
	// ErrNoAppKey is the "no app credentials yet" boot state: the server has no
	// GitHub App private key, so no installation call can be signed.
	ErrNoAppKey = errors.New("the app has no private key configured")
	// ErrNoInstallation is GitHub's 404 for a repository's App installation.
	ErrNoInstallation = errors.New("the GitHub App is not installed")
	// ErrInstallationSuspended means GitHub lists the App but will not mint a token for it.
	ErrInstallationSuspended = errors.New("the GitHub App installation is suspended")
	// ErrInstallationListingTooLarge is a listing past the installation or repository entry cap.
	ErrInstallationListingTooLarge = errors.New("GitHub App installation listing is too large")
	// ErrNoContentsRead is an installation whose Contents permission is missing
	// or "none". Read and write both satisfy read.
	ErrNoContentsRead = errors.New("the installation lacks Contents: read")
	// ErrNoActionsRead is an installation whose Actions permission is missing or
	// "none" (LEGION-567's reconcile needs it to list workflow runs and jobs).
	ErrNoActionsRead = errors.New("the installation lacks Actions: read")
	// ErrNoPullRequestsRead is an installation whose Pull requests permission is
	// missing or "none" (LEGION-567's reconcile needs it to read merged PRs).
	ErrNoPullRequestsRead = errors.New("the installation lacks Pull requests: read")
	// ErrNoBranch is GitHub's 422 for a configured branch that does not exist,
	// or its 404 for a repository it cannot find or the installation cannot see;
	// Branch also answers it for a name that is not exactly a branch's (see Branch).
	ErrNoBranch = errors.New("the branch does not exist")
	// ErrTreeTruncated is GitHub's truncated=true on a tree read: the
	// directory exceeds the tree API caps (100k entries / 7 MB), so the
	// listing is not trustworthy and the sync must fail whole.
	ErrTreeTruncated = errors.New("the directory tree is too large for the GitHub tree API")
	// ErrRepositoryUnreadable is GitHub's 403 or 404 on a repository read the installation may
	// not make, or on a repository or commit it cannot see: the answer the results read takes
	// as unknown rather than as a commit it placed elsewhere (CheckRepositoryResponse, which
	// CommitOnBranch, Repository and delivery's own pull-request reads all classify their
	// answers by).
	ErrRepositoryUnreadable = errors.New("the GitHub App cannot read the repository")
)

// responseLimit is the bound a GitHub API response body is read within when its call names no
// other. A blob response is read within blobResponseLimit, since base64 with GitHub's line
// wrapping inflates notes.MaxFileSize bytes past responseLimit; a token mint's answer within
// mintResponseLimit, and a polled CI read or commit page within PollResponseLimit, both 16 MiB.
const (
	responseLimit     = 1 << 20
	blobResponseLimit = 2 << 20
)

// The media types request GitHub's JSON or, for Ref, the commit SHA alone.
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

// limitRecordContext is the context a limit GitHub answered is written to the shared ledger
// under: the caller's values without its deadline or its cancel, bounded by LimitRecordTimeout on
// the client's limitClock, the real clock in a deployment.
// GitHub's answer is a fact about the App's budget whatever time its caller has left. A caller
// out of time -- a CI reconcile pass at its own bound -- would otherwise cut the write off, and
// every process would go on asking GitHub inside the limit GitHub had just named.
//
// It keeps the caller's values, so a keyed request's commit step (store.WithBeforeCommit, which
// api's request keys install) still runs in the ledger write: while the request's attempt holds
// its key, the write marks that key committed, as ratelimit's Record says. An attempt that has
// lost its key, past contracts.IdempotencyRunLimit, has the mark refused, and the write of the limit
// with it.
func (c *Client) limitRecordContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return c.limitClock.WithTimeout(context.WithoutCancel(ctx), LimitRecordTimeout)
}

// limitWait reads the limit in force on scope from the shared ledger with read (Limits.Wait, or
// Limits.SharedWait for a GraphQL query on its token's own scope, which a REST call's primary limit
// does not hold), bounded by LimitRecordTimeout. On a database connection that stopped answering
// only its context ends the read, and the caller's context can carry no
// deadline: a browser request's does not, and neither does a cached lookup's shared fetch, short
// of its own outer bound (ttlCache.get). A read past the bound fails, and the caller sends its
// call, as it does on any failed read. Unlike the write, the read keeps the caller's cancel: a
// read for a caller that has gone serves nobody. It is armed on the real clock, not on
// limitClock, so a test's fake limit clock, which moves only where the test moves it, never cuts
// a live read short.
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
	return fmt.Sprintf("GitHub response body exceeds the %d-byte limit", err.Limit)
}

const defaultBase = "https://api.github.com"

// tokenExpirySlack retires a cached installation token this long before
// GitHub's expiry so a token handed to a caller never dies mid-request.
const tokenExpirySlack = 5 * time.Minute

// readPermissions bounds the ordinary installation token to the reads Dispatch uses. A mint asks
// for only those reads the installation grants at read or write. Closing stale pull requests
// uses a separate scoped write token. The merge window mints its repository-scoped check and
// worker tokens separately. Token mints and webhook redelivery use the App JWT.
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
	token   string
	expires time.Time
	// permissions is what GitHub's access_tokens answer said this token holds, checked against
	// that mint's narrowed request before the token is cached or registered with the rate counter.
	permissions auth.AppPerms
}

// mintedToken is what the client remembers of a token it minted: the installation that scopes
// the token's calls, until GitHub's expiry for it.
type mintedToken struct {
	installation int64
	expires      time.Time
}

// ttlCache is a small time-bounded cache keyed by K, shared by ListInstallations (one fixed key),
// ListInstallationRepositoriesByID and installationGrant (one key per installation id) and
// RepositoryToken (one key per "owner/repo"). A singleflight.Group collapses concurrent cold-cache
// fetches for the same key into one network call: two goroutines racing a cold cache for the same
// installation (plausible under the cross-installation errgroup's own concurrency, or two browser
// reads of one repository through the GitHub proxy) share one fetch's answer instead of each
// making its own.
type ttlCache[K comparable, V any] struct {
	ttl time.Duration
	now func() time.Time
	// bound puts one shared fetch's context, for a fetch that sends at most calls API calls, under
	// that fetch's own deadline (get): the client's sharedFetchContext.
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

// fresh returns key's cached value when younger than ttl.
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

// remember keeps a lookup's answer for the same TTL as a value fetched through get.
func (c *ttlCache[K, V]) remember(key K, value V) {
	c.mu.Lock()
	c.items[key] = ttlCacheEntry[V]{value: value, at: c.now()}
	c.mu.Unlock()
}

// get shares a cold fetch with callers under the same admission policy. An exhausted
// catch-up allowance may refuse a fetch that an ordinary caller is still allowed to make.
// calls is the most API calls fetch sends one after another, which sizes its deadline.
//
// The one fetch serves every waiting caller, so it runs on ctx without its cancellation or
// deadline: whichever caller started it may go away (a closed browser tab, an ended sync) while
// others still wait on the same answer, and one caller's cancellation must not fail them. It runs
// under a deadline of its own instead (bound), the outer bound on the whole fetch. Each step has a
// bound of its own too (the rate-limit read's limitWait, the request's callTimeout), so the outer
// one is met only by a step that outlives its own: without it, such a step would hold the key for
// every later caller until the process restarted. At that deadline, or within LimitRecordTimeout
// of it where a write of a limit GitHub answered is under way, the fetch ends and fails the
// callers still waiting, with an error that says so, and the next caller of the key starts a fresh
// fetch. Each caller stops waiting when its own ctx ends, with ctx's error.
func (c *ttlCache[K, V]) get(ctx context.Context, key K, calls int, fetch func(context.Context) (V, error)) (V, error) {
	var zero V
	if value, ok := c.fresh(key); ok {
		return value, nil
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	results := c.group.DoChan(fmt.Sprintf("%t:%v", restRequestPermit(ctx) != nil, key), func() (any, error) {
		// Re-check: a sibling caller may have already refreshed this key while this one waited
		// to acquire the singleflight call.
		if value, ok := c.fresh(key); ok {
			return value, nil
		}
		// Armed in the one call that runs, so a caller that joins a running fetch arms nothing.
		shared, cancel := c.bound(context.WithoutCancel(ctx), calls)
		defer cancel()
		fetched, err := fetch(shared)
		if err != nil {
			// Only its deadline ends shared before cancel runs. Say so: the error of the step it
			// cut short names only that step.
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

// forget drops key's cached value, so the next get fetches it again.
func (c *ttlCache[K, V]) forget(key K) {
	c.mu.Lock()
	delete(c.items, key)
	c.mu.Unlock()
}

// Limits is the GitHub rate limits every process obeys together (ratelimit.Store, over
// github_rate_limits): GitHub budgets the App, each installation and each user, not a process, so
// a limit one process meets must stop the others from asking too. Scopes are AppScope (or a
// cancel client's AppIDScope), InstallationScope's, GraphQLScope, GraphQLInstallationScope's,
// UserScope's and GraphQLUserScope's.
type Limits interface {
	// Wait is how long the limit in force on scope has left, zero when none is, and when that limit
	// was last recorded: the same for one limit however much of it has passed, changed by every
	// recording that makes a new limit or extends one.
	Wait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	// SharedWait is Wait for a GraphQL query on scope: it leaves out what RecordRESTPrimary added to
	// the hold, since GitHub counts REST calls and GraphQL points apart.
	SharedWait(ctx context.Context, scope string) (wait time.Duration, recorded time.Time, err error)
	// Record records that GitHub asked for wait before the next request under scope, for cause:
	// GitHub's primary limit or its secondary one (limitCause), and answers the row it wrote.
	Record(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
	// RecordRESTPrimary is Record for the primary limit a REST call met, which holds the scope's
	// REST calls and not its GraphQL queries, and answers the row it wrote.
	RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
	// Strike records a secondary limit under scope, whose wait doubles with each one met before
	// an hour of quiet (ratelimit.StrikeReset), as GitHub asks of a client that keeps meeting
	// one, and answers the row it wrote with the end that holds every transport. A primary limit is
	// Record's or RecordRESTPrimary's: GitHub's own reset ends it whatever met it, and nothing is
	// gained by holding the scope longer.
	Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error)
}

// reportHold hands the hold limit's row holds, which this client just wrote under one of its
// scopes, to the process's github_rate messages: the Counter's Accumulator (WithRateCounter), in
// the message of the scope heldScope names, built by ratelimit.HoldOf with struck, the run of
// strikes the write left (zero for a Record). Only a write calls it, so a client that only reads a
// row reports nothing. A client with no Counter, or whose Counter takes no Accumulator, reports
// nothing.
func (c *Client) reportHold(limit ratelimit.Limit, struck int) {
	held, ok := c.heldScope(limit.Scope)
	if !ok {
		return
	}
	c.addHold(limit, held, struck)
}

// ReportCallerHold is a report of a hold on the calls of one caller kind of this client's App,
// carried in the App's message and stopping caller alone (githubrate.StopsCaller): the webhook
// redelivery sweep's own backoff and its floor under the App's budget, which the sweep writes
// under a scope of its own and reports through it (redeliver.Sweeper.ReportHold).
func (c *Client) ReportCallerHold(caller string) func(limit ratelimit.Limit, struck int) {
	return func(limit ratelimit.Limit, struck int) {
		held, _ := c.heldScope(c.appScope)
		held.Stops, held.StopsName = githubrate.StopsCaller, caller
		c.addHold(limit, held, struck)
	}
}

// addHold adds limit's hold, as held names its scope, to the Counter's Accumulator.
func (c *Client) addHold(limit ratelimit.Limit, held ratelimit.Held, struck int) {
	if c == nil || c.rate == nil {
		return
	}
	if holds := c.rate.Accumulator(); holds != nil {
		holds.AddHold(held.Key, ratelimit.HoldOf(limit, held, struck))
	}
}

// heldScope names scope, one this client records limits under, for the github_rate message that
// carries a hold on it (ratelimit.Held): the message's scope, the hold's own and what it stops.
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

// The prefixes of the scopes InstallationScope, UserScope and the GraphQL scopes of either
// (graphQLScope) name, which heldScope reads back.
const (
	installationScopePrefix = "installation:"
	userScopePrefix         = "user:"
	graphQLScopePrefix      = "graphql:"
)

// graphQLSlots serializes reads across processes in each lane of an installation.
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
// minted is held for that installation: a primary limit under GraphQLInstallationScope and a
// secondary limit under InstallationScope. After a secondary refusal Dispatch also pauses the
// App's installation queries under this scope for GitHub's indicated wait. This is a precaution,
// not an assumption that GitHub counts all installations together. User tokens do not read or
// record this scope.
const GraphQLScope = "graphql"

// GraphQLInstallationScope is the scope of the GraphQL queries made with installation id's
// token, which GitHub budgets as that installation's points (recordGraphQLLimit names the
// sources). A limit on it holds that installation's queries alone, and leaves its REST calls and
// every other installation's queries going.
func GraphQLInstallationScope(id int64) string { return graphQLScope(InstallationScope(id)) }

// UserScope is the scope of every call made with a user access token of the GitHub user whose
// numeric id is id (UserCredential): `user:<id>`. GitHub budgets such a token's REST calls as that
// user's, apart from the App and from every installation, so a limit one user meets holds that
// user's calls alone, and never the App's or another user's. It names the numeric user and never a
// token, so a successor token after a refresh or a relink is held by the limits its predecessor
// met: the user's rate history survives the rotation.
func UserScope(id int64) string { return userScopePrefix + strconv.FormatInt(id, 10) }

// GraphQLUserScope is the scope of the GraphQL queries made with a user access token of the GitHub
// user whose numeric id is id: `graphql:user:<id>`, which holds that user's queries alone.
func GraphQLUserScope(id int64) string { return graphQLScope(UserScope(id)) }

// Credential is the token a repository read is made with, and so the scope GitHub budgets it
// under: an installation token this client minted (InstallationCredential), held and recorded
// under its installation's scopes as every installation call is, or a person's user access token
// (UserCredential), held and recorded under its numeric user's scopes alone (UserScope,
// GraphQLUserScope). The zero value names no token.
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

// scopeOf is the shared rate-limit scope of a call made with as: its user's (UserScope) for a user
// access token, else its installation's (TokenScope), empty for a token this client did not mint.
func (c *Client) scopeOf(as Credential) string {
	if as.user != 0 {
		return UserScope(as.user)
	}
	return c.TokenScope(as.token)
}

// bearer is the token a call made with as sends. A user access token is registered with the rate
// counter first, so the call's native receipt names a person's token and not an installation token
// the counter does not know.
func (c *Client) bearer(as Credential) string {
	if as.user != 0 {
		c.rate.RegisterUser(as.token)
	}
	return as.token
}

// graphQLScope is the GraphQL scope of the queries made with a token whose installation scope is
// installation (TokenScope): GraphQLScope for "", a token that names no installation, else
// "graphql:" and installation.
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

// WithRateLimitClock sets the clock the client reads a rate-limited answer's wait against
// (rateLimitAt): the moment GitHub names, a Retry-After date or x-ratelimit-reset, less the
// clock's reading. The write of that limit to the shared ledger is bounded on it too
// (limitRecordContext). Without it the client reads clock.Real(), which is what a deployment
// does; a test passes a clock whose moment is the one its stand-in for GitHub stamps those
// moments from, so the wait is exact, and on which the write's bound falls only where the test
// moves it.
func WithRateLimitClock(c clock.Clock) Option {
	return func(client *Client) { client.limitClock = c }
}

// WithRequestTimeout bounds each API call in the REST transport (buildREST) and
// in send (GraphQL). A timeout that is not positive keeps the default. Without it
// the client reads RequestTimeout at each call. A test whose stand-in holds a
// call while the test stages its next step sets a longer timeout. Only the
// test's release or the caller's context then ends that call.
func WithRequestTimeout(timeout time.Duration) Option {
	return func(c *Client) { c.requestTimeout = timeout }
}

// WithRequestDeadline ends each API call the client sends at deadline, a test's give-up or no end
// (clock.Deadline), in place of the client's own bound after the call began. Each cached lookup's
// shared fetch, which holds those calls, ends at the same deadline in place of its own
// (sharedFetchContext). The zero value keeps both bounds, which is what a deployment runs. It is
// for a test whose stand-in for GitHub holds a call for as long as the test's own waits last.
func WithRequestDeadline(deadline clock.Deadline) Option {
	return func(c *Client) { c.requestDeadline = deadline }
}

// Client reads GitHub as an App or with externally issued repository installation tokens.
// A nil client answers ErrNoAppKey.
type Client struct {
	app              auth.AppConfig
	key              *rsa.PrivateKey
	base             string
	http             *http.Client
	now              func() time.Time
	apiOrigin        *url.URL
	rest             *github.Client
	repositoryTokens RepositoryTokenSource
	// limits is the shared rate-limit ledger; nil is no shared limit.
	limits Limits
	// rate counts this client's calls to GitHub for the rate reading (WithRateCounter); nil
	// counts none.
	rate *githubrate.Counter
	// rateApp is the id the REST transport marks each call the client's App JWT signs with for the
	// counter (githubrate.WithApp): the numeric id where the configuration names one, else the
	// client ID, the one id the JWT itself names (an end-to-end App has no numeric id).
	rateApp string
	// conditional keeps the answers GitHub gave this client's GETs, so each repeated GET is
	// conditional on the ETag of its last answer (ConditionalReads, conditionalRoundTrip): the
	// process's one store where WithConditionalReads gave one, and one of the client's own
	// otherwise.
	conditional *ConditionalReads
	// limitClock measures GraphQL request and slot wait time (graphQLAs), measures a
	// rate-limited answer's wait (limitNow), and bounds the write of a limit to the shared ledger
	// (limitRecordContext). It is clock.Real() unless WithRateLimitClock replaces it. It is apart
	// from now, which signs the App's JWT (appJWT) and ages the token and installation caches
	// (token, ttlCache). The token cache compares now with the expiry GitHub answered, which
	// cireconcile's stand-in for GitHub stamps on the
	// wall clock and not on its fake, and an installation cache entry lapses installationsCacheTTL
	// after its fetch, a span cireconcile's recheck row moves its fake past when it moves it by
	// AbsentAppRecheck.
	limitClock clock.Clock
	// appScope is the scope every call this client signs with its App's JWT is held and recorded
	// under: AppScope, but for a cancel client's AppIDScope (NewCancelClient).
	appScope string
	// requestTimeout bounds each API call (callTimeout). Zero uses RequestTimeout
	// at each call unless WithRequestTimeout sets a different bound.
	requestTimeout time.Duration
	// requestDeadline is the end a test gave each call (WithRequestDeadline) in place of the
	// client's own bounds (callTimeout, sharedFetchTimeout); its zero value, production's, keeps
	// them.
	requestDeadline clock.Deadline

	mu sync.Mutex
	// tokens holds each installation's token in this process alone. GitHub budgets an
	// installation, not a token, so a token per process costs no more of the installation's limit
	// than one shared token would (the limit itself is shared, through limits), and every process's
	// token is valid at once; storing tokens in the database would put live credentials in Postgres
	// and its backups.
	tokens map[int64]cachedToken
	// installationOf maps each token this client minted to its installation and expiry, so a call
	// made with a token is made under that installation's scope (TokenScope). A token keeps its
	// entry until it expires, not only while it is the cached one: a caller that took it before
	// the next mint replaced it in tokens (a long sync, or a concurrent first mint) still holds a
	// token GitHub budgets under that installation. Each mint removes the expired entries, so the
	// map holds no more than the tokens still valid.
	installationOf map[string]mintedToken
	// repositories caches the installation that covers each "owner/repo", for RepositoryToken, for
	// installationsCacheTTL: an App moved to another installation is found within that, whatever
	// the old installation still answers. A token that cannot be minted drops the entry at once.
	repositories *ttlCache[string, int64]
	// installations caches ListInstallations' own answer under one fixed key
	// (installationsCacheKey): the installation list changes only when a human
	// installs/uninstalls the App, far slower than every reconcile pass needs to re-fetch it.
	installations *ttlCache[string, []Installation]
	// grants remembers each installation's complete grant for installationsCacheTTL, populated by
	// repository and list lookups too. A mint needs a separate lookup by ID only on a cold cache.
	grants *ttlCache[int64, map[string]string]
	// installationRepos caches ListInstallationRepositoriesByID's own answer per installation id,
	// for the same reason.
	installationRepos *ttlCache[int64, []string]
}

// RequestDeadline is the end a test gave each API call the client sends (WithRequestDeadline): the
// zero value where none was given, and for a nil *Client, the valid "no app credentials yet"
// state main keeps where no App key is configured. Nothing in this package reads it; its reader,
// cmd/dispatch's settings tests, which read it off each client main builds, comes with #4445's
// cmd/dispatch piece.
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

// These are the call budgets for cached lookups' shared fetch deadlines (sharedFetchTimeout).
// A listing's deadline covers listingDeadlinePages pages, each at the full bound of one call: the
// deadline a listing had when it stopped at 2,000 entries, 20 pages of 100 and the page past them
// that found the list too long. A listing that takes longer ends at that deadline. A faster
// listing goes on up to maxInstallationEntries entries, which bounds memory, not the wait.
const (
	// A repository's installation (installation) and an installation's grant (installationGrant).
	installationLookupCalls = 1
	listingDeadlinePages    = 21
	// Every page of the App's installations that the deadline covers (listInstallations).
	installationListCalls = listingDeadlinePages
	// The installation's grant and its token's mint (token), then every page of its repositories
	// that the deadline covers (listInstallationRepositories).
	installationRepositoriesCalls = installationLookupCalls + 1 + listingDeadlinePages
)

// sharedFetchTimeout is the deadline of one cached lookup's shared fetch (ttlCache.get) that
// sends at most calls API calls one after another: the most such a fetch takes while each of its
// steps ends within its own bound. Before each REST call, the transport (buildREST)
// reads the shared rate limit (heldLimit) within LimitRecordTimeout. The call itself
// is bounded by callTimeout. A limit GitHub answers is written once, within
// LimitRecordTimeout, and ends the fetch. So only a step that outlives its own bound
// meets this deadline. One call is 30 seconds at the default
// RequestTimeout; the App's installations, 530; an installation's repositories, 580.
func (c *Client) sharedFetchTimeout(calls int) time.Duration {
	return time.Duration(calls)*(LimitRecordTimeout+c.callTimeout()) + LimitRecordTimeout
}

// sharedFetchContext is ctx under the deadline of a cached lookup's shared fetch that sends at
// most calls API calls (ttlCache.get): sharedFetchTimeout on the real clock, read as the fetch
// starts, as buildREST and send read callTimeout, or the end a test gave each call (WithRequestDeadline).
func (c *Client) sharedFetchContext(ctx context.Context, calls int) (context.Context, context.CancelFunc) {
	return c.requestDeadline.WithTimeout(clock.Real(), ctx, c.sharedFetchTimeout(calls))
}

// installationsCacheKey is the one key installations (a single answer, not per-installation)
// caches under.
const installationsCacheKey = "installations"

// installationsCacheTTL bounds how long ListInstallations, ListInstallationRepositoriesByID and
// RepositoryToken trust their own cached answers before asking GitHub again.
const installationsCacheTTL = 10 * time.Minute

// New builds a client from the loaded App credentials. It returns (nil, nil)
// when app is nil or carries no private key — the caller keeps the nil client
// and methods answer ErrNoAppKey — and an error only for a malformed key or an
// API origin the REST client cannot be built on (buildREST), so a misconfigured
// deployment fails at boot. base overrides the GitHub API origin
// (DISPATCH_GITHUB_API_BASE); empty means api.github.com. Every client makes
// each repeated GET conditional on the ETag of its last answer
// (ConditionalReads), keeping the answers in the store WithConditionalReads
// gives it, which a process shares between its clients, or else in one of its
// own (NewConditionalReads).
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
	if c.conditional == nil {
		c.conditional = NewConditionalReads()
	}
	if c.http == nil {
		// No Timeout here: the REST transport and send apply callTimeout to the
		// call's context. A caller can set a shorter bound on the context it passes.
		c.http = &http.Client{Transport: ownTransport()}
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

// ownTransport is the transport of the HTTP client New builds where no WithHTTPClient gives one: a
// clone of Go's default, whose idle connections nothing else in the process closes.
// httptest.Server.Close closes those of http.DefaultTransport, and an answer with no body, such as
// GitHub's redirect of an artifact download, puts its connection back among the idle ones before
// the request returns, so a close in that gap breaks a request whose answer had come
// (docs/testing/a-request-on-httpdefaulttransport-beside-other-tests-servers.md). A default that is
// no *http.Transport, as testtransport.Install leaves it, no server's Close reaches, and the client
// sends on it as it is.
func ownTransport() http.RoundTripper {
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		return base.Clone()
	}
	return http.DefaultTransport
}

// appJWT signs the App-authentication JWT. GitHub accepts the App's client ID
// as iss (it is the one identifier LoadAppFromEnv requires; the numeric App ID
// is optional and zero in e2e).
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

// installationID is the ID of the installation covering owner/repo, from the repository cache
// (repositories) or, past it, an installation lookup.
func (c *Client) installationID(ctx context.Context, owner, repo string) (int64, error) {
	if c == nil || c.key == nil {
		return 0, ErrNoAppKey
	}
	return readInstallation(ctx, c.repositories, owner+"/"+repo, func(ctx context.Context) (int64, error) {
		installation, err := c.installation(ctx, owner, repo)
		return installation.ID, err
	})
}

// installationPayload is GitHub's one object shape for an installation, shared by
// GET /repos/{owner}/{repo}/installation (installation()) and GET /app/installations
// (ListInstallations): identical except that only the list form's answer needs Account, since a
// repo-scoped lookup already knows the account from its own owner/repo argument.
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

// installationPermissions is an installation's permissions object as GitHub answers it, decoded
// once into the part Dispatch reads (auth.AppPerms) and once whole, every permission whose access
// is a string with its access.
type installationPermissions struct {
	read  auth.AppPerms
	named map[string]string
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

// granted is every permission GitHub named, an empty map where it named none.
func (p installationPermissions) granted() map[string]string {
	if p.named == nil {
		return map[string]string{}
	}
	return p.named
}

// maxInstallationEntries bounds memory for either installation listing, not its deadline.
const maxInstallationEntries = 100_000

// installationListingPages bounds the pages of either installation listing: full pages pass
// maxInstallationEntries at the last of them, so short pages that each name a next page end there
// too, and not after maxInstallationEntries requests.
const installationListingPages = maxInstallationEntries/installationsPerPage + 1

var (
	errInstallationPages           = fmt.Errorf("%w: the App's installations did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
	errInstallationRepositoryPages = fmt.Errorf("%w: the installation's repositories did not end within %d pages", ErrInstallationListingTooLarge, installationListingPages)
)

// installationsPerPage is the page size listInstallations asks GET /app/installations for.
const installationsPerPage = 100

// ListInstallations lists every installation of this App (GET /app/installations,
// JWT-authenticated, paginated): LEGION-567's merged-PR search must cover every installation the
// App has, not only the one covering the configured deploy repository, since the population rule
// (an author allowlist) names no installation or org boundary. Cached for installationsCacheTTL,
// as RepositoryToken's owner/repo cache is: the install list changes only when a human
// installs/uninstalls the App, far slower than any reconcile pass needs a fresh answer. Unlike
// this cache's own pre-ttlCache form, a zero-installations answer is now cached too
// (ttlCache.fresh tests presence, not a non-nil slice): an App installed nowhere re-fetches at
// most once per TTL instead of on every call.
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

// listInstallations reads every page of GET /app/installations under the App's JWT.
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
// The token's own permissions decide whether CI reconcile reads commit statuses. A grant taken
// away while a token lives can still cause a refused status read, costing the head its statuses
// alone.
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

// installationRepositoriesPerPage is GitHub's own page size for GET /installation/repositories.
const installationRepositoriesPerPage = 100

// ListInstallationRepositoriesByID lists every repository ("owner/name") installation installs
// -- GET /installation/repositories (an installation-token endpoint, paginated), under a token
// minted directly by id (ListInstallations already resolved the id; there is no representative
// owner/repo to mint one through RepositoryToken's own owner/repo-keyed cache). LEGION-567's
// merged-PR search needs this to scope its query to exactly each installation's own repositories:
// an unqualified GitHub search query is NOT scoped by the authenticating token for
// public-repository content -- it searches all of public GitHub (confirmed live against a real
// installation token) -- so the caller must supply an explicit repo: qualifier per repository
// instead of relying on the token alone. Cached for installationsCacheTTL per installation id,
// for the same reason ListInstallations caches its own answer: round 4's reconcile pass refetched
// every installation's full repository list on every pass, multiplying the across-installation
// search's own cost by the installation count for data that changes on human timescales, not
// every five minutes.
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
// The read is conditional on the ETag of the last answer the client kept for path
// (ConditionalReads): GitHub's 304 comes back as that answer, status 200 and all, so the caller
// never sees a 304. A 304 carries no Link, so the answer comes back with the kept answer's Link,
// which can be out of date: a caller that pages by GitHub's Link header takes it as a hint, as
// this package's own Link-paged readers do (ConditionalReads), or keeps validators of its own and
// reads with ReadConditionalWithin, which is never conditional on a kept answer.
func (c *Client) Read(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	return c.ReadWithin(ctx, token, path, responseLimit)
}

// ReadWithin is Read with the caller's own body limit, for a caller that keeps only part of a
// large answer; a body past limit is a *ResponseTooLargeError. It is conditional as Read is.
func (c *Client) ReadWithin(ctx context.Context, token, path string, limit int64) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{scope: c.TokenScope(token), limit: limit, raw: true})
}

// ReadConditionalWithin is the GET ReadWithin makes, for a caller that keeps its own validators
// and reads GitHub's Link header. A non-empty etag, the ETag the caller remembered from this
// URL's last answer, is sent as If-None-Match, so GitHub answers 304 Not Modified when nothing
// changed, which costs none of the rate limit; a 304 is a status the caller reads, with an empty
// body, never an error. An empty etag sends none, and the read is unconditional. The client's
// conditional reads leave its requests alone whatever etag it passes (Unconditional): they add no
// ETag of an answer they kept and keep none of its answers, since a 304 carries no Link, and a
// kept answer's Link can be out of date for a page whose body has not changed (ConditionalReads).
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
// Some GitHub Apps' installation tokens can read a repository's REST endpoints but are refused by
// the REST `/search/issues` endpoint for a private repository ("cannot be searched... do not have
// permission") -- GraphQL's `search` connection does not share that restriction, which is why
// delivery/github_prs.go's merged-PR search uses this instead of REST search.
//
// It is held by three of the shared rate limits. The token's own installation scope holds it with
// every limit recorded there but a REST call's primary limit, which GitHub counts apart from
// GraphQL points (Limits.SharedWait); the installation's GraphQL scope (GraphQLInstallationScope)
// holds it as that installation's GraphQL budget, and GraphQLScope as the App's, which holds a
// limit no installation names and a secondary limit any installation's query met, for GitHub's own
// wait: a query sent while any of them is in force is not sent at all and answers a held
// *RateLimitError, and an answer GraphQLRateLimit reads as a GraphQL limit -- which the REST
// classifier cannot see, since GitHub answers one with HTTP 200 as readily as with 403 -- is
// recorded and returned as that error rather than as an answer. The caller therefore never has to
// tell a rate-limited 200 from a good one.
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
// a quota refusal. The data can be a private repository's, and GET /healthz serves
// the cause to whoever reaches it, with no credential, so neither the note nor the error the
// caller is given carries it, however a loop wraps and notes that error. The caller is given the
// answer's body as the first result beside the error, and reads the data there if at all.
// Without Limits, the client still notes REST-shaped rate limits and records confirmed quota
// refusals if quota observation is enabled, without recording a shared hold.
func (c *Client) GraphQL(ctx context.Context, token string, query string, variables map[string]any) ([]byte, int, http.Header, error) {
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
	// Sent reports whether the request reached the HTTP client, even if the transport failed.
	Sent bool
}

// GraphQLTimed sends a query in lane and reports the request and slot times, including on errors.
func (c *Client) GraphQLTimed(ctx context.Context, token, query string, variables map[string]any, lane GraphQLLane) ([]byte, int, http.Header, GraphQLTimes, error) {
	return c.graphQLAs(ctx, InstallationCredential(token), query, variables, responseLimit, lane)
}

// graphQLAs is GraphQL made with as and reading GitHub's answer within limit bytes, for a query
// that bounds its own answer: FileAtRefs, whose answer holds files' text (fileAtRefsResponseLimit),
// and RepositoryAuthority. A query made with a user access token is held by its user's two scopes
// alone (UserScope, GraphQLUserScope), never by the App's GraphQLScope, and a limit it meets is
// recorded under them: one user's spent budget holds neither the App nor another user.
//
// With shared slots enabled, queries whose installation the client knows hold its lane's slot
// until the response has been read and any cooldown recorded. Other credentials have no slot.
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
		// The previous holder may have recorded a cooldown while this query waited.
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
	// Noted once recorded, so the cause carries the wait every process now holds, which a strike
	// can make longer than GitHub's own.
	noteFailure(ctx, limitNoted(http.MethodPost, target, limited))
	return body, status, header, times, limited
}

// heldGraphQL is the limit in force on the first of scopes that holds one (limitWait), as the
// held *RateLimitError a query sent under it answers, or nil where none does or the client keeps
// no shared limits. A scope whose limit cannot be read holds nothing: the query is sent.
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

// recordGraphQLLimit records the limit a query met under the scope GitHub budgets it against,
// and names that scope on the error the caller is given: installation is the scope of the query's
// credential (scopeOf): InstallationScope's, UserScope's for a user access token, or "" for a token
// this client did not mint, which names no installation (TokenScope), and graphQLScope maps it to
// the query's GraphQL scope. A user's limit, primary or secondary, holds that user's calls alone.
//
// A primary limit is the installation's GraphQL points spent, which GitHub budgets apart from
// the REST calls made with the same token and apart from every other installation of the App: it
// goes under the token's GraphQL scope, where it stops every process's queries with that
// installation's tokens and leaves its REST reads and every other installation's queries going.
// GitHub documents the GraphQL API's primary limit per installation, "5,000 points per hour per
// installation" and up to 12,500, or 10,000 on a GitHub Enterprise Cloud organization
// (https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#primary-rate-limit),
// as it documents the REST API's primary limit of an installation token per installation
// (https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#primary-rate-limit-for-github-app-installations).
// Dispatch's own rate reading agrees (its github_rate_reading lines): three installations of one
// App answered GraphQL limits of 10,000, 11,850 and 12,500 in one pass, each with a reset of its
// own. A limit met with a token that names no installation holds the App's scope, GraphQLScope:
// all this client knows to hold.
//
// A secondary limit -- too many points a minute, too many requests at once -- is shared between
// REST and GraphQL for the installation whose token met it, so it goes under that installation's
// scope, where it holds that installation's REST reads too; the pass's own queries are held by
// it as well, since every query reads the token's scope before it is sent. It is recorded with
// Strike rather than Record because GitHub asks a client that keeps meeting one to back off
// further each time. After an installation token meets one, Dispatch also pauses the App's
// GraphQL queries for GitHub's indicated wait, under GraphQLScope, as a precaution. A user
// access token's limit holds its user alone. A token whose installation is unknown uses
// GraphQLScope alone because the client cannot name its installation.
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
		// The caller waits out the limit every process now reads, which the strike's own
		// doubling can make longer than the wait GitHub asked for.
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

// limitCause is the cause a limit GitHub answered is recorded with: its secondary limit where
// secondary (githubrate.ClassifyLimit's kind for a REST read, graphQLRateLimitAt's for a query),
// else its primary one.
func limitCause(secondary bool) ratelimit.Cause {
	if secondary {
		return githubrate.CauseSecondaryLimit
	}
	return githubrate.CausePrimaryLimit
}

// installationGrant reuses a grant read less than installationsCacheTTL ago by a repository,
// list or ID lookup. Only a cold cache asks GitHub for the installation's grant by ID. The mint
// supplies its JWT so a cold lookup and the mint share one signature.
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

// token is Token with the permissions GitHub's access_tokens answer named for the token, which
// are kept in the one cache entry beside the token they came with.
// It requests only readPermissions that the installation grants and refuses a wider answer
// before handing out, caching or registering the token. Without a body, or with no permission in
// it, GitHub grants the whole installation permission set, so a grant that leaves none of
// readPermissions mints nothing. A mint GitHub refuses forgets the installation's grant, as
// RepositoryToken forgets the repository's installation, so the next mint reads it again.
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

// rememberTokenLocked registers a token before its first use so observers and the rate
// counter can attribute that call. The caller holds c.mu.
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

// githubPermissionName bounds the permission names that can appear in a refusal.
var githubPermissionName = regexp.MustCompile(`^[a-z_]{1,64}$`)

// pastReads names the alphabetically first permission beyond this mint's request. An access of
// none holds nothing. Only permission-shaped names and GitHub access words enter the error: a
// bad answer could otherwise put a credential into a refusal served by the health endpoint.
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
		return Source{}, fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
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
// and the body, status and headers are returned as data, as in Read. It is conditional on the
// answer the client kept for path, as Read is: a 304 carries GitHub's own X-RateLimit-* fields,
// which the kept answer comes back with (ConditionalReads), so a counter read off the headers is
// GitHub's of that moment. A caller that reads its answer's body as GitHub's of that moment reads
// under Unconditional.
func (c *Client) ReadPastHold(ctx context.Context, token, path string) ([]byte, int, http.Header, error) {
	if c == nil {
		return nil, 0, nil, ErrNoAppKey
	}
	// Capture the scope before a concurrent mint can prune this token from installationOf.
	return c.readREST(ctx, http.MethodGet, c.base+path, token, restOptions{
		scope: c.TokenScope(token), limit: responseLimit, pastHold: true, raw: true,
	})
}

// send sends the GraphQL query with token, reads its answer within limit, and applies the shared
// limit on scope (Limits.SharedWait) before starting the per-call timeout. It returns the bytes it
// received beside a read error or a body past the bound, so GraphQL can retain the price they carry
// before it returns the error. GraphQL reads and records limits in the answer separately.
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
	// An outage status (httpoutage.Is: a 408 or a 5xx) and a 401 say GitHub could not answer
	// or did not take the App's credentials; its 429 is a limit, noted as one. Every other status, a
	// limit aside, is left to the caller, because the same answer is data at one point and a failure
	// at another (a 404 is a deleted repository to one caller and a wrong workflow path to the
	// next), and only the caller can tell the two apart.
	if status := response.StatusCode; status != http.StatusTooManyRequests && httpoutage.Is(status) || status == http.StatusUnauthorized {
		noteFailure(ctx, &failedAnswer[[]byte]{method: method, target: target, status: status, detail: responseBody})
	}
	return responseBody, response.StatusCode, response.Header, nil
}

// noteFailure notes err on the attempt ctx carries (githubreads) while the
// caller's context is live. A caller's deadline or cancellation is not a GitHub
// failure. A timeout applied by the REST transport (buildREST) or send (GraphQL)
// is the client's own bound, so a request it ends is noted.
func noteFailure(ctx context.Context, err error) {
	if ctx.Err() == nil {
		githubreads.NoteFailure(ctx, err)
	}
}

// failedAnswer records an answered failure in the same words as the client's errors:
// "<METHOD> <target>: status <n>: <body>" (StatusText) for a 408, a 5xx or a 401,
// and "<METHOD> <target>: rate-limited by GitHub (status <n>), next request in <wait>: <body>" for
// a limit GitHub answered (limitNoted, RateLimitError). The REST transport (buildREST)
// and send (GraphQL) show the target as ShownBody does. The note ends at its head
// where there is no body (withBody). Its text is made
// only where the note can still become a cause (githubreads.NoteFailure), so a request outside the
// leased passes formats nothing. The target carries no token: every token travels in the
// Authorization header.
//
// Its text carries a body only as StatusText and RateLimitError word one, never at a 2xx status:
// for a 408, a 5xx or a 401 detail, the bytes the REST transport or send read, and for a limit
// its Body, or at a 2xx GitHub's limit wording or headers, never Body. So no
// failedAnswer has a text that carries a 2xx answer's data.
//
// It is not the only note of a limit. A limit github_rate_limits already holds is noted as its own
// held *RateLimitError (heldLimit in the REST transport and send, or GraphQL for each of its two
// GraphQL scopes). A loop that a limit stops notes words of its own: the CI reconcile's
// stop.ended, and the redelivery sweep's "a GitHub rate limit stopped the webhook redelivery
// sweep" (Sweeper.sweepAndReport).
type failedAnswer[Detail string | []byte] struct {
	method, target string
	status         int
	detail         Detail
	// limit is the limit GitHub answered, nil for a 5xx or a 401, and never a held one, which is
	// noted as it is.
	limit *RateLimitError
}

func (f *failedAnswer[Detail]) Error() string {
	if f.limit != nil {
		return f.method + " " + ShownBody(f.target) + ": " + f.limit.Error()
	}
	return f.method + " " + ShownBody(f.target) + ": " + StatusText(f.status, f.detail)
}

// limitNoted is the client's note of limited, a limit GitHub answered method's request to target
// with, worded by limited's own text: GitHub's refusal, or at a 2xx GitHub's
// wording of the limit and nothing of the answer's data (RateLimitError). It notes no held limit,
// which is noted as its own error (send, GraphQL), and none of the limits a loop words itself
// (failedAnswer).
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
		return "", fmt.Errorf("GET %s: %s", ShownBody(target), StatusText(status, body))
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

// Dir is one directory listing at a commit: the directory's own tree object
// id (identical files give an identical SHA, whatever else the commit
// changed) and the files its keep rule accepts.
type Dir struct {
	// SHA is the subtree object id; empty when the directory does not exist
	// at the commit.
	SHA   string
	Files []DirFile
}

// DirFile is one file directly inside the directory that the listing's keep
// rule accepts.
type DirFile struct {
	Name string // file name inside the directory
	Path string // repo-relative path, for error messages
	SHA  string // blob id
	Size int64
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

// CommitTree reads the root tree of a commit.
func (c *Client) CommitTree(ctx context.Context, token, owner, repo, sha string) (string, error) {
	commit, err := c.GitCommit(ctx, token, owner, repo, sha)
	return commit.Tree, err
}

// GitCommit is a commit's root tree, its parents and its committer date, as GitHub's git data
// names them; CommittedAt is zero where GitHub answered no date, or one that is no RFC 3339 time.
type GitCommit struct {
	Tree        string
	Parents     []string
	CommittedAt time.Time
}

// GitCommit reads the root tree, the parents and the committer date of a commit (`GET /repos/{owner}/{repo}/git/commits/{sha}`).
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
	// A date that is no RFC 3339 time parses as the zero time, so the commit then has no date.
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
		// Every file of a listing is directly in its directory, so the first one's names it.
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

// blob reads the blob sha, the file at path, under token. sha and path come from GitHub's tree
// answer (Dir), so every error blob answers shows sha, path and the target that holds sha as
// ShownBody shows GitHub's text: blob's own errors, send's (which shows its target so), and
// notes.CheckSize's, which blob gives the path as ShownBody shows it.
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

// decodeContent is the bytes of a file GitHub answers as content in encoding, the one form a blob
// read (blob) and a contents read (File) both answer a file in: base64, wrapped at 60 characters.
// what names the answer in an error, written by the caller with GitHub's text as ShownBody shows
// it, and path names the file in notes.CheckSize's, which this shows so. An encoding other than
// base64, content that is not base64, and content that decodes past notes.MaxFileSize are errors.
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
