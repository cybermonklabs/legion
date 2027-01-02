package githubapp

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
)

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

func limitCause(secondary bool) githubrate.Cause {
	if secondary {
		return githubrate.CauseSecondaryLimit
	}
	return githubrate.CausePrimaryLimit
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
