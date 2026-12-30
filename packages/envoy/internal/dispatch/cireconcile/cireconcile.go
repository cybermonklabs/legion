// Package cireconcile fills Envoy's CI records in from GitHub's own answers, for the heads an event
// or the listener says may be behind GitHub and the current heads whose record the CI bucket
// expired, and for no other.
//
// The listener records a check run and a check suite from the webhook GitHub sends it, and the
// Legion daemon reads the settlement those records produce. A webhook that reaches no record
// leaves that head's record behind GitHub: a run whose end it missed holds the head for ever, and a
// run it missed whole is absent, so the head settles while GitHub still runs it. Most of that the
// redelivery sweep repairs, sending again each delivery the listener failed, for the 72 hours
// GitHub keeps one (redeliver). Past that, this package reads one head at a time, where an event or
// the listener says that head may be behind:
//
//   - A head an event left unread (Pass): every open pull request's head Dispatch stores
//     (delivery's pull_request_heads, which each `pull_request` event writes) whose CI no pass has
//     looked at since that event moved the head. Once the head's webhooks have had a grace to
//     arrive (UnreadGrace), a pass asks the CI bucket whether the head's record carries it on by
//     itself, which is no GitHub call: where it does, the pass stamps the head read; where it does
//     not, the pass reads the head from GitHub whole and records what it read. Beside a listener
//     that marks records, a read whose answer shows that later CI reaches the head without a read
//     stamps it too, though no webhook marked its record (takeUpHead): the record, read from the
//     bucket's leader after the writes, waits on no end and holds no verify stop, the read was
//     whole and holds no pending status, and every check run and suite GitHub answered names the
//     head's pull request of the repository read in the listener's order (a suite lists it, or
//     lists no pull request and is on refs/pull/<number>/head; a run lists it, or lists no pull
//     request and is in such a suite), so the listener's webhooks of that repository bring the
//     head's later check runs, or GitHub answered nothing at all. Its deadline is the record's
//     expiry, or, where the bucket holds no record, the database's now() plus the bucket's MaxAge,
//     seven days where the bucket keeps records for ever (stampAnswered), when the pass reads it
//     again. Any other head whose record no webhook has marked (cistore's State.Webhook) -- a
//     fork's head whose answer holds CI that names no pull request, a head whose CI lists only
//     other pull requests, a head named only by another repository's pull request, a head whose
//     CI still runs, a head whose answer holds a pending status or whose CI posts commit statuses
//     alone where the token holds Commit statuses, a head whose status listing failed, and a head
//     whose record a listener that does not mark records wrote last, until a webhook of the head
//     marks it -- is read again while its pull request is open at that commit (waits.go), on a
//     schedule set by the listener the pass runs beside, which it tells by the newest webhook mark
//     the CI bucket's
//     records hold, with no setting (besideMarks). Beside a listener that marks records, which
//     marks every record it writes and asks for reads of the heads it holds (below), such a head is
//     read on the pass's own doubling wait. Beside a
//     listener that writes no mark and asks for no read, the pass reads every open head again at
//     each pass in turn, where the process knows which listener ran in the last hour, as the pass
//     that listed every open pull request did, those stamped beside a listener that marks records
//     included (openHeadsQuery): a held head whose end webhook was lost reaches its record within
//     a round, which each pass's bound and RequestPace hold to about what the listing pass spent.
//     A process that does not know reads the unread heads alone (knowsTheLastHour). No pass clears
//     the stamps of other heads. A head whose record the CI bucket expired while its pull request
//     stays open at that commit is read again once its row's deadline passes
//     (ci_record_expires_at, checkExpired), and a head whose read brings no record marks the issues
//     that hold its pull request (markHead), so the check states settler withdraws a state it
//     computed from the record that is gone. No pass reads a former head of a pull request.
//     The pass runs beside the older listener once no listener's webhook has written a mark the
//     bucket holds in the last hour (MarkWindow), and so an hour after a rollback of the marking
//     listener, whatever marks that listener left in the bucket and however often Dispatch
//     writes them.
//   - A head the listener holds on a run whose end may be lost (Verify, read requests): the
//     listener's summary loop asks for a read of a record a webhook marked that waits on a check
//     run or a suite that has not finished, once it has had no event for ten minutes and again on a
//     doubling wait while it stays so (cistore's read requests), and the verify loop reads such a
//     head whole. It asks as well, and at once, where a re-run ended with fewer runs known than
//     GitHub counts, as one that keeps jobs of the attempt before does.
//   - A head whose settlement the listener holds until a GitHub read (Verify, verify requests,
//     ENVOY_CI_VERIFY on): the verify loop reads it whole and stamps the record's VerifiedRev.
//
// No pass lists a repository's open pull requests: the open heads are Dispatch's own rows, kept
// by the `pull_request` events, and a head is read only for one of the three reasons above. So two
// losses past the redelivery window are not repaired. A run GitHub never delivered whole, on a head
// other webhooks recorded, is absent from the record, and the head settles without it; with
// ENVOY_CI_VERIFY on, the verify read before the settlement brings it only where GitHub created it
// before that read. And a pull request whose `opened`, `synchronize` or `reopened` delivery was
// lost, or one opened before the App was installed, has no row or no head move, so no pass takes
// that head up until the pull request's next event.
//
// A check run or check suite read from GitHub maps through githubCheckRunObservation or
// githubCheckSuiteObservation (heads.go) into contracts.NormalizeCIObservation, the normalization
// the webhook's own mapping, contracts.GithubCIObservation, ends in. Both mappings take each field
// they read of a check from the same field, and the typed ones write an id in decimal
// (restGitHubID) and a time in RFC 3339 (restGitHubTime), which for GitHub's ids and its
// whole-second UTC times is the text the webhook's mapping writes. Reads write with a cistore
// writer, which binds the listener's bucket and creates none (cistore.OpenWriter), so one record
// per head is shared by both processes.
//
// Where the token a read holds for a repository holds Commit statuses, it reads the commit
// statuses of the head as well. Each status in success, failure or error is mapped through
// githubRepoStatusObservation into contracts.NormalizeStatusObservation and recorded, and a
// pending one is not. GitHub refusing a head's statuses costs that head its statuses alone.
//
// GitHub budgets the App, not a process, so a pass reads as GitHub asks a poller to: serially, one
// request after another, with RequestPace between two of them; and the shared rate limits every
// Dispatch process obeys (githubapp/ratelimit) are read before the pass starts and before each
// head it reads, with a limit in force ending the pass where it stands and leaving the heads it did
// not reach for the pass after it. A process's first pass also asks GitHub's GraphQL API for the
// CI rollups of the heads it takes up, in one query for each 100 heads, or fewer, of each
// installation, at the same pace and under the same limits, each query after the first preceded by
// a wait that holds those queries to RollupGraphQLTimePerMinute of GitHub's GraphQL time a minute
// on average, within a share of the pass of its own (RollupShare states that share and when the
// read ends). No later pass sends a GraphQL query. Once an hour a pass also compares the
// repositories projects default to with the App's installations, and names at WARN each one the
// App is missing from (checkApp).
//
// A process's first pass reads the records of the heads it takes up from the CI bucket alone
// before it takes up any, logs what the bucket holds of them, asks GitHub for the heads' CI
// rollups and logs what they say, and takes up first the heads whose CI concluded, the heads with
// no record at all first among them, and last the heads with no CI at all (readStart, startOrder);
// every pass logs each head whose read repaired its record (noteRepair). So the log shows what a
// new process started with and what its passes mended, which the pass line's counts do not.
//
// A deployment bounds one pass at its loop's interval (Reconciler.PassTimeout).
// A test process can end it at its own give-up instead (Reconciler.PassDeadline).
// The pass reads Postgres, the CI bucket and GitHub, and writes the CI bucket and head stamps.
// It holds no lease of its own. Lease names the one a caller's loop runs it under, so one
// process's pass is what the App's budget pays for in a period however many processes run, and
// the pass's give-ups and the ends of its whole-read requests commit only while that lease's
// generation stands.
//
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
package cireconcile

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Interval is how often the running pass takes up heads (Pass).
	Interval = 5 * time.Minute

	// Lease names the lease one pass runs under. Two processes passing at once would each spend the
	// GitHub budget on the heads whose record carries nothing. Most of a pass's writes are safe to
	// make twice: each is a compare-and-swap that applies an observation GitHub already holds, and a
	// head two passes stamp is stamped with the one commit. A give-up and the end of a whole-read
	// request are not, since a later holder's pass can have read the head since: they need the
	// generation of this lease (duty.RunLeasedFenced), and a loop without it lets them land late.
	Lease = "ci-reconcile"

	// UnreadGrace is how long after the event that moved a head a pass waits before it takes the
	// head up (unreadHeads): the head's check runs are created by the push the event reports, and
	// their webhooks reach the listener within seconds, so a head taken up sooner would be read
	// from GitHub for a record the webhooks were about to make. Ten minutes is the listener's own
	// wait before it names a held head (cistore's heldAfter).
	UnreadGrace = 10 * time.Minute

	// UnreadPerPass is the most heads one pass takes up (unreadHeads, which leaves out the heads
	// waits.go holds back), and the most heads whose CI record is due to expire it checks
	// (checkExpired) or, when it cannot bind the CI record writer, marks (markDueWithoutBucket). A
	// head it takes up whose records carry it on by themselves (carriesHead) costs one read of the
	// CI bucket and no GitHub call, unless the process's first pass marked it to be read whole
	// (readCarried). A head it reads from GitHub costs at least two requests, RequestPace apart
	// (readWhole, and a stopped head's named-pull read), so a pass that reads ends on its
	// five-minute bound, at some 200 such heads, before it reaches 500, and leaves the heads it did
	// not reach for the passes after it; 500 bounds the rows each of those statements reads.
	UnreadPerPass = 500
)

// Reconciler reads GitHub for the CI observations the listener's records lack and writes them.
// Its collaborators are fields its caller sets, as redeliver.Sweeper's are, so a test passes its
// own. One Reconciler runs one pass and one verify pass at a time.
type Reconciler struct {
	unreadPerPass int

	Pool         *store.Pool
	GitHub       *githubapp.Client
	Limits       *ratelimit.Store
	Open         func() (Writer, error)
	VerdictAppID string
	Logger       *slog.Logger
	Pace         time.Duration
	VerifyPace   time.Duration
	PassTimeout  time.Duration
	PassDeadline clock.Deadline
	Instance     func() string
	GitHubReads  githubreads.Recorder
	VerifyLeases duty.Leases
	VerifyEvery  time.Duration
	// now is the Reconciler's clock (clock), and time.Now when it is nil, which is every Reconciler
	// but a test's. Every wait, retry, interval and window the Reconciler keeps reads it, the end
	// of a rate-limit stop (stopAt) included. A pass's deadline and pacing gaps are passClock's, and
	// a pass's duration (Pass) and Verify's next answer read time.Now.
	now func() time.Time
	// passClock owns pass deadlines and pacing gaps. Nil uses clock.Real.
	passClock       clock.Clock
	verifyPaceMu    sync.Mutex
	verifySlotAt    time.Time
	verifyStartedAt time.Time
	// hooks are a test's pauses inside a pass and a verify read (passHooks), nil in every
	// Reconciler but a test's.
	hooks *passHooks
	// headWriteLimit replaces headWriteTimeout in a test's Reconciler. Zero keeps headWriteTimeout.
	headWriteLimit time.Duration
	// recordAge is the bucket's MaxAge as the running pass read it (recordAge). Only Pass touches
	// it, and each pass starts it afresh.
	recordAge recordAge

	verifyMu          sync.Mutex
	verifyFailed      map[string]verifyFailure
	readFailed        map[readFailureKey]verifyFailure
	verifyCurrentness map[verifyCurrentnessKey]verifyCurrentness
	// headWaits is the heads the pass left to read again on purpose: a head whose read failed,
	// one whose records do not carry it after its read (CarriesHead's effective answer), and,
	// beside the older listener, one it stamped, which its round reads again in turn (waits.go).
	// markedAt is the newest time a
	// listener's webhook wrote the mark of a record the bucket holds (cistore's State.WebhookAt),
	// as this process's reads of the bucket's marks found it (readMarks), which keeps the pass
	// beside a listener that marks records for MarkWindow (besideMarks); markCursor is the last
	// record that one of those reads read, past which the next one goes on, and marksUnreadAt is when
	// one of them last left out a record that the stream's leader could not read; servedAt is when
	// this process last began a pass, and servingSince when it began to serve each period with no
	// gap (serve), which with those two says whether it knows which listener ran in the last
	// MarkWindow (knowsTheLastHour). They decide only which heads a pass reads: no pass clears the
	// stamps of the open heads, which are in the database every process shares. Only Pass touches
	// them.
	headWaits     map[headKey]headWait
	markedAt      time.Time
	markCursor    cistore.MarksCursor
	marksUnreadAt time.Time
	servedAt      time.Time
	servingSince  time.Time
	// githubNames is the name GitHub gives each row's repository, as a head's read answered it
	// (learnGitHubName), keyed by the row's name. appCheckedAt is when a pass last compared the
	// repositories projects default to with the App's installations (checkApp). startRead says
	// this process's start read has run (readStart), at its first pass that read the heads it
	// takes up. Only Pass touches them.
	githubNames     map[string]string
	appCheckedAt    time.Time
	startRead       bool
	carriedRepairs  map[headKey]time.Time
	deferredRollups map[headKey]time.Time
	held            heldHeads

	readRequestsRead atomic.Int64
	readRequestCalls atomic.Int64
}

type stop struct {
	scope string
	until time.Time
}

func (s *stop) ended(where string) error {
	return s.endedThe("CI reconcile pass " + where)
}

func (s *stop) endedThe(what string) error {
	return fmt.Errorf("a GitHub rate limit on %s in force until %s ended the %s",
		s.scope, s.until.UTC().Format(time.RFC3339), what)
}

func (r *Reconciler) limited(ctx context.Context, under ...string) *stop {
	return r.limitedBy(ctx, (*ratelimit.Store).InForce, under)
}

func (r *Reconciler) queryLimited(ctx context.Context, under ...string) *stop {
	return r.limitedBy(ctx, (*ratelimit.Store).SharedInForce, under)
}

func (r *Reconciler) limitedBy(ctx context.Context, read func(*ratelimit.Store, context.Context, ...string) (limitstate.Limit, bool, error), under []string) *stop {
	if r.Limits == nil {
		return nil
	}
	if hooks := r.hooks; hooks != nil && hooks.ledgerRead != nil {
		hooks.ledgerRead(under)
	}
	limit, found, err := read(r.Limits, ctx, under...)
	if err != nil {
		r.Logger.Warn("ci reconcile did not read the shared GitHub rate limits", "scopes", under, "error", err)
		return nil
	}
	if !found {
		return nil
	}
	return &stop{scope: limit.Scope, until: r.clock().Add(limit.Wait)}
}

func (r *Reconciler) stopAt(err error, scope string) *stop {
	limited, ok := githubapp.AsRateLimit(err)
	if !ok {
		return nil
	}
	at := &stop{scope: limited.Scope, until: limited.RetryAt(r.clock())}
	if at.scope == "" {
		at.scope = scope
	}
	return at
}

func scopes(tokenScope string) []string {
	if tokenScope == "" {
		return []string{githubapp.AppScope}
	}
	return []string{githubapp.AppScope, tokenScope}
}

func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Reconciler) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}

func (r *Reconciler) perPass() int {
	if r.unreadPerPass > 0 {
		return r.unreadPerPass
	}
	return UnreadPerPass
}

func (r *Reconciler) period() time.Duration {
	if r.PassTimeout > 0 {
		return r.PassTimeout
	}
	return Interval
}
