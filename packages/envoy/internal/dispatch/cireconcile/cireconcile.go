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
//     head whole.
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
// After the heads, a pass reads each CI-results run an event missed (readCIResultsRuns): for each
// repository a project defaults to, it lists the runs of the two CI-results workflows
// (contracts.CIResultsPath, contracts.CIResultsPushPath) created since the listing's watermark,
// which a process's first pass sets at the 7 days their reports are kept (CIResultsRetention) and
// each listing moves on past the runs it finished, or once a day from the 72 days a run can hold a
// fresh report (CIResultsSweepReach, CIResultsSweepInterval): the 30 days GitHub lets a run be
// re-run, the 35 a re-run can then last and the 7 its report is kept. A later pass goes on with a
// sweep from where it stopped. A run GitHub has held queued for more than a day with no job
// (CIResultsQueueLimit, abandonedRun) counts as finished, so it holds neither the watermark nor a
// sweep. The pass reads each completed run whose latest attempt no read is recorded of with the
// reader of CI-results runs (delivery.CIResults), at most CIResultsReadsPerPass of them, under the
// same bound, pace and limits. Ahead of any sweep, a process's first listing of each workflow lists
// the runs of its recent window (Reconciler.recentSince and recentUntil, readRecentRuns), and moves
// neither a watermark nor a sweep's position. The heads leave the runs a fifth of the pass's bound
// (CIResultsShare), and the heads they left are taken up in what the runs leave of it, so heads
// that outlast a bound never keep the runs from being read.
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
// process's pass is what the App's budget pays for in a period however many processes run.
package cireconcile

import (
	"context"
	"fmt"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/limitstate"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/specresults"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	// Interval is how often the running pass takes up heads (Pass).
	Interval = 5 * time.Minute

	// Lease names the lease one pass runs under. It is not what makes the pass safe to run twice
	// -- every write it makes is a compare-and-swap that applies an observation GitHub already
	// holds, and a head two passes stamp is stamped with the one commit -- it is the GitHub
	// budget: two processes passing at once would each read the heads whose record carries nothing.
	Lease = "ci-reconcile"

	// UnreadGrace is how long after the event that moved a head a pass waits before it takes the
	// head up (unreadHeads): the head's check runs are created by the push the event reports, and
	// their webhooks reach the listener within seconds, so a head taken up sooner would be read
	// from GitHub for a record the webhooks were about to make. Ten minutes is the listener's own
	// wait before it names a held head (cistore's heldAfter).
	UnreadGrace = 10 * time.Minute

	// UnreadPerPass is the most heads one pass takes up. A head whose record a webhook marked
	// costs one read of the CI bucket and no GitHub call. Every other head costs a read of two or
	// three requests, RequestPace apart: some 200 such heads fill a pass's five minutes, and a pass
	// with more ends on its bound and leaves the heads it did not reach for the passes after it.
	// So the first passes of this release, which take up every open head once (migration
	// 20261130021129) while no record written before this release carries the mark, end on their
	// bound; and so does every pass beside a listener that writes no mark, where each pass reads
	// the open heads in turn (every one, stamped or not, where the process knows which listener
	// ran in the last hour), the heads it has not read first, the newest event first, then those
	// read longest ago (waits.go): some 2,700 open heads take about 70 minutes, what the listing
	// pass spent reading every open head.
	UnreadPerPass = 500
)

// Reconciler reads GitHub for the CI observations the listener's records lack and writes them.
// Its collaborators are fields its caller sets, as redeliver.Sweeper's are, so a test passes its
// own. One Reconciler runs one pass and one verify pass at a time.
type Reconciler struct {
	// Pool reads the open pull request heads a pass takes up, stamps them and clears the stamp of
	// one whose read leaves a record that carries nothing (unreadHeads, stampRead, leaveUnread),
	// keeps when each head's record expires (ci_record_expires_at, checkExpired), reads the head a
	// read or verify request names (headStanding), takes the lock of a pull request's head across
	// the final check and the write of a read (delivery.LockPullRequestHead), marks the issues
	// that hold a pull request whose state a read cannot bring (markHead), and reads whether a
	// requested pull request has a row at all (hasPullRow), which proves no currentness.
	Pool *store.Pool
	// GitHub reads each head's check objects and its own pull request, as the App the listener's
	// webhook is of (R5: no credential of its own).
	GitHub *githubapp.Client
	// Limits is the GitHub rate limits every Dispatch process shares (github_rate_limits). Nil
	// shares none: the pass then stops only at GitHub's own answers, which is what a test that is
	// not about limits wants.
	Limits *ratelimit.Store
	// Open binds the CI record writer (cistore.OpenWriter), as redeliver.Sweeper.Open binds its
	// bucket. Every pass calls it and writes through the writer it answers with, binding afresh
	// rather than keeping one. It fails while NATS is not connected, and while the listener has
	// not made the bucket; a pass it fails for reads GitHub nothing and leaves the binding to a
	// later one. Every writer it binds lists the verify requests from one watch of them that its
	// caller keeps for the process's life (cistore.VerifyWatch), so a verify pass makes no watch
	// of its own.
	Open func() (Writer, error)
	// VerdictAppID comes from DISPATCH_VERDICT_APP_ID or its former name.
	// It selects the only App whose tester and architect runs count and whose
	// suites are excluded. When empty, no such runs count and no suite is
	// excluded by this field. A legion-verdict run never counts. Set or empty,
	// a read records only completed suites whose App can hold a head
	// (contracts.GithubSuiteCanHold).
	VerdictAppID string
	// Logger takes the one INFO line each pass writes and the WARN lines of what it skipped. It is
	// required.
	Logger *slog.Logger
	// Pace is the pause a pass leaves between two requests to GitHub (RequestPace). Zero waits for
	// nothing.
	Pace time.Duration
	// PassTimeout is how long one pass may run, which its caller sets to the interval its loop
	// runs the pass on, and that loop's period (serve). A pass that has not taken up every head it
	// set out to take up by then ends where it stands, logs its one line and leaves the rest for the
	// next pass. Zero is unbounded. A rate limit GitHub answers as the bound falls is still written
	// to the shared ledger after it, for up to githubapp's LimitRecordTimeout (5 s), so a pass's last
	// write can end that much past PassTimeout.
	PassTimeout time.Duration
	// PassDeadline replaces PassTimeout as the pass's bound in a test process.
	// A test supplies its give-up moment, or no end under -timeout 0, so a slow pass can finish
	// despite a short loop interval. PassTimeout stays the loop's period.
	// The zero value keeps the production bound at PassTimeout.
	PassDeadline clock.Deadline
	// Instance answers this process's row in the registry of live server processes, the id
	// processes.Register gave it, and "" while the process holds none yet. It is what each pass
	// records its row under (beginPass), and the registry row it names is what says later
	// whether a pass with no end time is still running (RecentPasses).
	//
	// It is a function rather than the id itself because cmd/dispatch starts the loops before it
	// registers the process: registration waits out a live peer whose signing keys do not match
	// this one's, and a loop must not wait on that. A nil Instance, and one that answers "", is
	// a pass that records no row at all.
	Instance func() string
	// GitHubReads records each pass as the newest attempt of githubreads.CIReconcile, which
	// GET /healthz answers: whether a GitHub read of the pass failed, and the first failure. It is
	// a record apart from ci_reconcile_passes, which says how the pass ended: a pass can complete
	// there and still have failed here, on a head it could not read. Nil records nothing.
	GitHubReads githubreads.Recorder
	// VerifyLeases is the lease-pool reservation the verify loop answers its requests under
	// (Verify, VerifyLease): one of its own, apart from the one the reconcile pass holds its lease
	// on, since both can be inside a lease at once. Nil answers with no lease, which is a test's
	// Reconciler.
	VerifyLeases duty.Leases
	// CIResults is the reader of CI-results runs a pass reads each run an event missed with
	// (readCIResultsRuns), on GitHub, this Reconciler's own client. The pass lists the runs of each
	// project's default repository, and asks which projects default to it. Nil reads no run, which
	// is a test's Reconciler that is not about those runs.
	CIResults *delivery.CIResults
	// now is the Reconciler's clock (clock), and time.Now when it is nil, which is every Reconciler
	// but a test's. Every wait, retry, interval and window the Reconciler keeps reads it, the end
	// of a rate-limit stop (stopAt) included. A pass's deadline and pacing gaps are passClock's, and
	// a pass's duration (Pass) and Verify's next answer read time.Now.
	now func() time.Time
	// passClock owns pass deadlines and pacing gaps. Nil uses clock.Real.
	passClock clock.Clock
	// hooks are a test's pauses inside a pass and a verify read (passHooks), nil in every
	// Reconciler but a test's.
	hooks *passHooks
	// recordAge is the bucket's MaxAge as the running pass read it (recordAge). Only Pass touches
	// it, and each pass starts it afresh.
	recordAge recordAge

	// verifyFailed is the heads the verify loop could not answer a verify request of, by head
	// (pullHead.key), each with the episode and revision it failed at, how often in a row that
	// episode failed, when the loop reads the head again and whether it gave the episode up
	// (Verify, verifyRetryAfter, permanentVerifyFailure), and the run ids of each GitHub Actions
	// suite that had not completed at the head's last whole read, which the next read compares
	// its own with and which outlive the episode (judgeSuites); readFailed is the same of the read
	// requests, whose episode is always zero and which keep no run ids. Only Verify touches them,
	// never a pass, and a head is forgotten verifyForget after its last failure.
	verifyFailed map[string]verifyFailure
	readFailed   map[string]verifyFailure
	// verifyCurrentness remembers the last named-pull read of an exact verify request, and whether
	// its episode was retired, so a failed delete can be retried without another read or stop.
	// Only Verify touches it. Each listing drops entries whose requests it no longer holds.
	verifyCurrentness map[verifyCurrentnessKey]verifyCurrentness
	// headWaits is the heads the pass left to read again on purpose: a head whose read failed,
	// one whose read a rate limit on its installation or one of its windows stopped (headHeld),
	// one whose records do not carry it after its read (CarriesHead's effective answer), and,
	// beside the older listener, one it stamped, which its round reads again in turn (waits.go).
	// markedAt is the newest time a
	// listener's webhook wrote the mark of a record the bucket holds (cistore's State.WebhookAt),
	// as this process's reads of the bucket's marks found it (readMarks), which keeps the pass
	// beside a listener that marks records for MarkWindow (besideMarks); markCursor is where the
	// last of those reads that succeeded ended, past which the next one goes on; servedAt is when
	// this process last began a pass, and servingSince when it began to serve each period with no
	// gap (serve), which with markCursor says whether it knows which listener ran in the last
	// MarkWindow (knowsTheLastHour). They decide only which heads a pass reads: no pass clears the
	// stamps of the open heads, which are in the database every process shares. Only Pass touches
	// them.
	headWaits    map[headKey]headWait
	markedAt     time.Time
	markCursor   cistore.MarksCursor
	servedAt     time.Time
	servingSince time.Time
	// givenUp is the heads a pass gave up for good (giveUp) whose stamp and mark did not commit,
	// each with when: the next pass that takes such a head up gives it up again with no read of
	// GitHub, whose refusal no read mends. A head is forgotten once its give-up commits, and
	// verifyForget after that time where no pass has taken it up since (forgetGivenUp). It is in
	// memory alone, and only Pass touches it.
	givenUp map[headKey]time.Time
	// githubNames is the name GitHub gives each row's repository, as a head's read answered it
	// (learnGitHubName), keyed by the row's name. appCheckedAt is when a pass last compared the
	// repositories projects default to with the App's installations (checkApp). startRead says
	// this process's start read has run (readStart), at its first pass that read the heads it
	// takes up. carriedRepairs is the heads a start read found carried whose record waits on an
	// end GitHub's rollup says has come (unreadHead.readCarried), each with when a read of the
	// heads last listed it, which every pass reads whole until one wrote what it read
	// (takeUpHead), whichever pass takes them up, and forgets once no read of the heads has listed
	// it for heldForget and the pass waits on it no more (forgetRepairs). deferredRollups is
	// the heads whose rollup a rate limit kept the start read from asking, each with the limit's
	// end, which a later pass's start read asks at or after it (dueRollups). Only Pass touches
	// them.
	githubNames     map[string]string
	appCheckedAt    time.Time
	startRead       bool
	carriedRepairs  map[headKey]time.Time
	deferredRollups map[headKey]time.Time
	// held is the rate limits that stopped a read of a head, which the pass and the verify loop
	// both wait out (heldHeads). It keeps its own lock.
	held heldHeads
	// ciRuns is the state of each listing of a CI-results workflow's runs of a repository: its
	// watermark, the creation time a pass lists that workflow's runs from (readRunsOf), never before
	// CIResultsRetention ago, an unfinished sweep's resume position, when a listing last finished a
	// sweep of CIResultsSweepReach, and whether the process's listing of the runs created in its
	// recent window (recentSince, recentUntil) has finished (readRecentRuns). It is in memory
	// alone, so a process's first pass sweeps once. Only Pass touches it.
	ciRuns map[ciRunsKey]ciRunsListing
	// queuedJobs is what each listing of the jobs of an attempt GitHub held queued past
	// CIResultsQueueLimit answered (abandonedRun): a job, no job, or 404. It holds only such
	// attempts, a handful, in memory alone, so a process lists each one's jobs once and names each
	// abandoned one once. Only Pass touches it.
	queuedJobs map[specresults.RunKey]jobsAnswer
	// recentSince and recentUntil are the window of creation times this process's recent listings
	// list (readRecentRuns), every one of them, a retry in a later pass included.
	//
	// recentSince is CIResultsRecentReach and one loop period (period) before the process's first
	// leased pass began, the first pass its loop runs (duty.Exclusive), set as that pass begins
	// (Pass). The loop's first tick comes one period after the loop starts
	// (cmd/dispatch/startup_github_loops.go, duty.TickAfterInterval), so the window opens about an
	// hour before the loop started; a loop that ticks at start lists a few minutes more, which
	// costs a page or so. recentUntil is where the first pass that reaches the recent listings
	// begins its CI-results runs, once its heads end, set then (readRecentRuns): four fifths into
	// that pass behind a backlog of heads (CIResultsShare), or in a later pass where the first one
	// returns early. With both ends fixed, a listing that keeps failing costs a page a pass and
	// its window never grows.
	//
	// The first pass that reaches the recent listings lists the window ahead of the sweep, oldest
	// first, as far as the runs' share of its bound and CIResultsReadsPerPass allow, and leaves the
	// rest of it to later passes. A run created before the window opens is the sweep's to list,
	// and so is one created after it closes that this process did not hear of by its event while
	// it ran and the listing from the watermark does not list. A run before the window can be a
	// later attempt of an older run, which keeps that run's creation time, or a scheduled run that
	// lasted longer than the hour; one created less than an hour before the process itself
	// started but more than an hour before its loop started, the boot coming between the two;
	// and, where the lease came to this process after others served its first periods, whose
	// ticks duty.Exclusive skipped, so that its first pass came many periods after the start, any
	// run of the hour before it started. Only Pass touches them.
	recentSince, recentUntil time.Time
	// readsListedAt is when the verify loop last listed the read requests (ReadRequestInterval).
	// Only Verify touches it.
	readsListedAt time.Time

	// readRequestsRead counts the read requests this process's verify loop answered with a whole
	// read since the last pass line, and readRequestCalls the GitHub requests every read of a read
	// request sent meanwhile, answered or not. The pass line reports both and starts them again
	// (report). A process that answers read requests and runs no pass never writes a pass line, so
	// each answer's requests are also on the verify loop's own line for it ("ci verify read a held
	// head from GitHub"). They are atomic: the verify loop and the pass run apart.
	readRequestsRead atomic.Int64
	readRequestCalls atomic.Int64
}

// stop is the rate limit that ended a pass, or a process's first read of the CI rollups
// (readRollups): the scope it was found or answered under, and when GitHub will take a request
// under it again.
type stop struct {
	scope string
	until time.Time
}

// ended is the failure a pass notes on its attempt (githubreads) when this limit ended it: the
// limit's scope and end, and where, which says how far the pass had read.
func (s *stop) ended(where string) error {
	return s.endedThe("CI reconcile pass " + where)
}

// endedThe is the failure of what this limit ended: the limit's scope and end, and what.
func (s *stop) endedThe(what string) error {
	return fmt.Errorf("a GitHub rate limit on %s in force until %s ended the %s",
		s.scope, s.until.UTC().Format(time.RFC3339), what)
}

// limited reads the shared GitHub rate limits and reports the limit in force on the scopes it is
// given, nil when none is. A read that fails leaves the pass to GitHub's own answers, as
// githubapp.Client's own read before every request does: the limits are the database's, and
// GitHub still answers each process's requests with the limit. The stop ends the row's wait left
// (the database's own reckoning) after the Reconciler's clock (clock), as
// every stop does (stopAt), so a head the row holds is read again on the clock every wait of the
// Reconciler keeps, a test's included.
func (r *Reconciler) limited(ctx context.Context, under ...string) *stop {
	return r.limitedBy(ctx, (*ratelimit.Store).InForce, under)
}

// queryLimited is limited before a GraphQL query: a limit made of REST primary limits alone, which
// GitHub counts apart from GraphQL points, holds none (ratelimit.Store.SharedInForce), as it holds
// none of githubapp.Client's own queries.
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

// stopAt is the stop a GitHub error ends the pass at, and nil for every other error.
// githubapp.Client.recordRESTLimit records GitHub's own limit in the shared ledger, so the pass
// records nothing here. The stop's scope is the one the error carries, the window's where GitHub's
// primary refusal named its window (githubapp.WindowScope); scope, what the request was budgeted
// under, stands for an error that carries none. The stop ends the error's wait after the
// Reconciler's clock (clock), the clock a test sets, so the end the pass line names is a moment of
// the test's own. That wait is the ledger row's (githubapp.RateLimitError.Wait): the row a hold
// matched, or the row GitHub's answer was written to, whose end another process's longer wait for
// the same limit may have moved past GitHub's own wait. It is read at the client's call, so the
// stop can end a moment after the row, never before it.
func (r *Reconciler) stopAt(err error, scope string) *stop {
	limited, ok := githubapp.AsRateLimit(err)
	if !ok {
		return nil
	}
	at := &stop{scope: limited.Scope, until: r.clock().Add(limited.Wait)}
	if at.scope == "" {
		at.scope = scope
	}
	return at
}

// scopes is the shared limits a read with an installation token is held by: the App's, and the
// installation's when this process minted the token (githubapp.Client.TokenScope answers nothing
// for a token it did not mint).
func scopes(tokenScope string) []string {
	if tokenScope == "" {
		return []string{githubapp.AppScope}
	}
	return []string{githubapp.AppScope, tokenScope}
}

// remember writes one entry of a map the Reconciler keeps between passes, making the map on the
// first entry there is.
func remember[K comparable, V any](held *map[K]V, key K, value V) {
	if *held == nil {
		*held = make(map[K]V, 1)
	}
	(*held)[key] = value
}

// clock is the Reconciler's clock (Reconciler.now).
func (r *Reconciler) clock() time.Time {
	if r.now != nil {
		return r.now()
	}
	return time.Now()
}

// deadlineClock supplies pass deadlines and pacing gaps. A test can set passClock to advance
// them together; nil preserves the real clock and its timer semantics.
func (r *Reconciler) deadlineClock() clock.Clock {
	if r.passClock != nil {
		return r.passClock
	}
	return clock.Real()
}

// period is the period of the loop the pass runs in, the interval it runs the pass on:
// PassTimeout, which its caller sets to that interval (cmd/dispatch), else Interval.
func (r *Reconciler) period() time.Duration {
	if r.PassTimeout > 0 {
		return r.PassTimeout
	}
	return Interval
}
