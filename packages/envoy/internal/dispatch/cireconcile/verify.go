package cireconcile

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const (
	// VerifyInterval is how often the verify loop lists the CI store's verify requests: a head a
	// listener holds with ENVOY_CI_VERIFY on waits about this long, and the head's GitHub read,
	// before its settlement is published.
	VerifyInterval = 5 * time.Second

	// ReadRequestInterval is how often at most the verify loop lists the listener's read requests
	// (cistore.Writer.ReadRequests). A listing makes a watch of the read keys of its own, and the
	// server serves a new watch by walking the CI stream from its oldest read message, which an
	// answered request leaves as a delete marker for the bucket's seven days; the verify requests
	// are listed from one watch kept for the process's life (cistore.VerifyWatch) for that reason.
	// A read request is written only after ten minutes with no event and holds no settlement, so a
	// listing a minute costs one walk a minute in each process, and a head waits at most a minute
	// more for its read.
	ReadRequestInterval = time.Minute

	// VerifyLease names the lease a verify pass answers its requests under, apart from Lease, so a
	// reconcile pass that takes minutes never holds a verify back. Two processes answering one
	// request would both be safe -- every write is a compare-and-swap of what GitHub holds, and an
	// answer only raises VerifiedRev -- but each would read the head from GitHub. A pass that lists
	// no request takes no lease at all (Verify).
	VerifyLease = "ci-verify"

	// verifyRetry is how long the verify loop leaves a head after the first failed answer of an
	// episode before it reads the head again: a repository whose token or read fails fails again
	// at once, and every five seconds would spend the App's budget on it. A minute rides out a
	// GitHub error or a NATS reconnect at the cost of one more read.
	verifyRetry = time.Minute

	// verifyRetryMax is the longest the verify loop leaves a head it fails to read: the wait after
	// each failed answer of one episode doubles from verifyRetry up to it (verifyBackoff), and a
	// request of the episode written again does not cut it short, so a GitHub or NATS outage costs
	// a waiting head reads at 1, 3, 7 and 15 minutes after the first and every 8 minutes from then,
	// and the head is read at most 8 minutes after the outage ends, or at once in the listener's
	// next episode. The loop never gives an episode up for such a failure: the listener holds its
	// claim and its one request until an answer, a change of the head's record, or the head's last
	// observation turning the bucket's TTL old ends the episode.
	verifyRetryMax = 8 * time.Minute

	// verifyCurrentnessInterval bounds this process's named-pull reads of one request's own pull
	// request while a suite holds its answer (judgeSuites). A replacement can read once at its first
	// pass. Whole verify reads keep the suite hold's own retry (judgeSuites' readAgain).
	verifyCurrentnessInterval = 30 * time.Minute

	// verifyForget is how long the verify loop remembers a head it failed on after its last
	// failure: an hour, past the ten minutes a listener of an earlier release asked for one
	// episode, writing its request again every two minutes, so a request of an episode the loop
	// gave up (permanentVerifyFailure) that such a listener writes again is deleted unread rather
	// than read anew. A listener of this release writes no request again, and gives the episode up
	// once the request is gone.
	verifyForget = time.Hour

	// verifyCaller is the caller kind of every call to GitHub the verify loop makes to answer its
	// requests (githubrate.WithCaller), the verify requests', the read requests' and the contract's
	// read requests' alike, which answer tags: the rate reading and the GitHub series on /metrics
	// count them apart from the reconcile pass's own (githubreads.CIReconcile).
	verifyCaller = "ci_verify"
	// actionsSuiteQuiet is how long the verify loop still holds its answer after the newest change
	// of a GitHub Actions check suite that has not completed and whose runs on the head all have
	// (judgeSuites). It covers the moment between one job's end and GitHub's creation of the jobs
	// that depend on it: such creations were measured at most 11 seconds after the latest earlier
	// job's end, and 2 minutes is more than ten times that. GitHub can leave such a suite
	// in_progress after its last run completed, so a suite whose runs stay quiet this long is
	// answered past.
	actionsSuiteQuiet = 2 * time.Minute

	// githubActionsSlug is the GitHub Actions App's slug, as a check suite's app names it.
	githubActionsSlug = "github-actions"
)

// verifyBackoff is the schedule of the verify loop's reads again of a head it fails to read, read
// by the failed answers in a row of one episode (Ceiling): verifyRetry doubling up to
// verifyRetryMax.
var verifyBackoff = retry.Backoff{Base: verifyRetry, Cap: verifyRetryMax}

// verifyFailure is what the verify loop remembers of a head it could not answer: the settlement
// episode and the request revision it failed at, how many answers of that episode failed in a row,
// when it reads the head again, whether it gave the episode up, whether the mark of the issues
// that hold the head's pull request, which a give-up makes before the request is deleted, is still
// to make (unmarked), and when it last failed. A read request has no episode, and is remembered as
// episode zero in a map of its own (readFailed).
//
// suiteRuns is the run ids of each GitHub Actions check suite that had not completed at the last
// whole read of the head, by suite id (suiteJudgement.runs), which the next read compares its own
// with (judgeSuites): a run that read finds and suiteRuns lacks holds the answer. It outlives the
// episode (verify), and a read request keeps none.
type verifyFailure struct {
	episode   uint64
	revision  uint64
	failures  int
	retryAt   time.Time
	gaveUp    bool
	unmarked  bool
	at        time.Time
	suiteRuns map[string][]string
}

// verifyCurrentnessKey binds a currentness decision to one request, never just its SHA or episode.
// A bucket created again may repeat its revisions, so its stream is part of the key.
type verifyCurrentnessKey struct {
	head     contracts.CIHead
	revision uint64
	episode  uint64
	stream   int64
}

type verifyCurrentness struct {
	readAt  time.Time
	retired bool
}

func currentnessKey(request contracts.CIVerifyRequest) verifyCurrentnessKey {
	return verifyCurrentnessKey{head: request.Head, revision: request.Revision, episode: request.Episode, stream: request.Stream}
}

// errWriteNotLanded is the failure of a verify read whose write of what GitHub answered did not
// land: record logs the write's own error.
var errWriteNotLanded = errors.New("the CI store did not take a write of what GitHub answered")

// Verify is one pass of the verify loop (duty.WokenLoop.Pass), and answers when the next is due.
// It lists the verify requests the CI store holds, each at the revision it holds it (V0), and the
// read requests, with no lease: a pass that lists none takes no lease connection, logs nothing and
// is done, which is what nearly every pass is. A pass that lists some answers them under
// VerifyLease (VerifyLeases; a Reconciler with none, a test's, answers them with no lease), the
// verify requests first, since a listener holds a settlement on each.
//
// The verify requests are answered in two groups, each oldest first (answerVerify): first every
// request of a head that is the current head of an open pull request by Dispatch's own row of it,
// then every request of a head that row says merged, closed or moved on to another head commit
// (closedHeads). A listener that restarts asks about every head of every record it holds.
// Answering current open heads first keeps those settlements ahead of heads no one waits on.
// A head Dispatch holds no row of, or whose row it cannot read, counts as open.
// Every request of either group is still answered with a whole GitHub read, as below:
// a listener holds a settlement on each. A request written while the pass answers the second
// group is listed before the next read of that group, and answered first where its head is open.
//
// A verify request: the answer reads the head from GitHub whole -- every page of its check runs
// and its check suites, of its statuses list where the token holds Commit statuses, and of its
// workflow runs where the token holds Actions, unconditionally (readWhole) -- writes it as the head's
// read answer of the contract at the evidence sequence read before the read (answerWhole), then
// what it read by the record's own rules (record), and then writes V0 as the record's VerifiedRev
// (cistore.Writer.MarkVerified), and deletes the contract's read requests the answer covers
// (dischargeWhole). V0 is read before the GitHub read and is never read again after it, whatever
// the request's key holds by then, so an answer reaches only requests written before the read
// began. A read that fails, a listing that does not end within maxPages, and a write that does not
// land leave VerifiedRev as it was: only a complete answer counts, an empty one included. A status
// listing GitHub refuses costs the answer the head's statuses alone, and a token without Actions,
// or a workflow-run listing that fails, its runs' events alone. A head with another App's check
// suite that has not completed and has runs in it is written but not answered; a GitHub Actions
// suite that has not completed holds the answer only while one of its runs on the head has not,
// for actionsSuiteQuiet after its newest change (the latest of its updated_at and its runs'
// completed_at) or while one of those times does not parse, and while a read finds a run in it
// that the read before did not (judgeSuites). Only where a suite holds the answer, a fresh read of
// its own pull request may prove the episode obsolete and stop it without answering
// (retireObsolete). An answered request, or one whose retirement stopped or found the episode
// ended, is deleted only where the key still holds it at V0 (cistore.Writer.DoneVerifying), so a
// newer request written meanwhile stays for the next pass. A successful answer marks no issue: the
// listener's settlement of the head does.
//
// A read request (cistore's read requests): the listener holds the head on a run or a suite that
// has not finished, quiet long enough that the webhook of its end may be lost. Where Dispatch's own
// row of the pull request says it closed, merged or moved on to another head commit, nothing waits
// on the head, and the request is deleted with no GitHub read (openHead). Otherwise the answer
// reads the head whole and writes what it read, as a verify answer does, read answer first, and
// deletes the request where the key still holds it at the revision listed
// (cistore.Writer.DoneReading). A run GitHub
// has finished then reaches the record and the head settles; one GitHub still runs leaves the
// record as it was, and the listener asks again later.
//
// Neither request of a former head of an open pull request, a head a `synchronize` push replaced
// (pull_request_former_heads), is read from GitHub: a read request is deleted unread, and a verify
// request's episode is ended with no answer, and the issues that hold the pull request are marked
// once, so the check states settler publishes what the record holds at that head (verifyFormer).
// The episode ends as the listener's protocol has Dispatch end one it will not answer: a guarded
// stop on the record (cistore.Writer.RetireVerify), and the request is deleted only once that stop
// commits or the episode is found ended, so the waiting listener drops its claim with no give-up
// ERROR. Every other verify request is read and answered, a head whose row says its pull request
// closed, merged or moved on included: the row can lag GitHub, the listener holds the head's claim
// until Dispatch answers, and only a fresh read of the request's own pull request may stop such an
// episode (retireObsolete). Dispatch's rows are read under every case spelling of the request's
// repository, and the row that wins across them decides (authoritativeHead).
//
// The rows decide only whether what GitHub answered, and the answer, are written. Both writes are
// made under the lock of the pull request's head (writeUnderHeadLock), and only where the head's
// classification by the rows read again under that lock is the one read before the GitHub read.
// The classification is headStanding's two booleans, current and former, not the row, so a close
// and a reopen at the same head between the two reads change nothing. A head that became a former
// head meanwhile is handled as one; any other change writes nothing and leaves the request for the
// next pass. Where the rows were read before the GitHub read, a read under the lock that fails
// writes nothing, and the request is read again after the failure's backoff, as the pass's own
// check fails closed (stillCurrent). Where they could not be read before it, the writes are refused
// only where the rows under the lock call the head former, and made under the lock where those
// cannot be read either, as a process with no rows makes them.
//
// The GitHub calls of a read request count under the verify loop's caller kind, ci_verify, as its
// answers to verify requests do, apart from the pass's own ci_reconcile, in the rate reading
// (githubrate) and the GitHub series on /metrics. Each answer logs them on its own INFO line, with
// requests: "ci verify read a held head from GitHub", or, where the pull request moved on while
// GitHub answered, "ci verify wrote nothing of a held head it read".
//
// A read request of the contract (cievidence.ReadRequest at cievidence.AskKey, listed with the read
// requests): a head of any age, open, closed or merged, or one GitHub alone knows, whose evidence
// record the fold or another reader wants made whole. Nothing Dispatch's rows say gates it; the
// answer reads the head whole and its state, and writes them as one read answer (ask).
//
// A limit in force on the App's budget ends the pass with the requests it has not reached left in
// place; a limit on one installation's budget costs that installation's heads alone. A head the
// loop cannot answer is read again after verifyRetryAfter, a wait that doubles at each failed
// answer up to verifyRetryMax; a new settlement episode of the head is read at once. The loop gives
// a request up only for a failure no later read mends (permanentVerifyFailure), at once: it logs one
// ERROR naming the head and why, deletes the request at the revision it read, and deletes every
// later request of that episode, or every later read request of the head within verifyForget, unread.
// A read request of the contract is answered for such a failure instead, not complete (ask).
// A verify request given up first marks the issues that hold the head's pull request where it is
// still its open pull request's head, so the settler publishes the state the record holds rather
// than one the listener has not settled; a mark that fails leaves the request for the next pass.
//
// Verify touches nothing a reconcile pass takes up: it reads GitHub with the Reconciler's
// collaborators alone, so it runs beside a pass. Only its records of failed requests and
// currentness reads are kept between its passes, and one Verify runs at a time.
func (r *Reconciler) Verify(ctx context.Context) time.Time {
	next := time.Now().Add(VerifyInterval)
	writer, err := r.Open()
	if err != nil {
		// NATS is not connected, or the listener has not made the bucket: no request can be
		// read, and the next pass binds the writer again.
		return next
	}
	requests, err := writer.VerifyRequests(ctx)
	if err != nil {
		r.Logger.Warn("ci verify did not list the verify requests", "error", err)
		return next
	}
	// The read requests and the contract's, at most once each ReadRequestInterval (readsListedAt).
	var reads []contracts.CIReadRequest
	var asks []askedRead
	if now := r.clock(); r.readsListedAt.IsZero() || now.Sub(r.readsListedAt) >= ReadRequestInterval {
		r.readsListedAt = now
		reads, err = writer.ReadRequests(ctx)
		if err != nil {
			// The verify requests are answered all the same: a listener holds a settlement on each.
			r.Logger.Warn("ci verify did not list the read requests", "error", err)
			reads = nil
		}
		r.answered.reset()
		asks, err = writer.Asks(ctx)
		if err != nil {
			r.Logger.Warn("ci verify did not list the read requests of the contract", "error", err)
			asks = nil
		}
	}
	r.forgetVerifyFailures()
	r.forgetVerifyCurrentness(requests)
	if len(requests) == 0 && len(reads) == 0 && len(asks) == 0 {
		return next
	}
	answer := func(ctx context.Context) { r.answer(ctx, writer, requests, reads, asks) }
	if r.VerifyLeases == nil {
		answer(ctx)
		return next
	}
	duty.Exclusive(ctx, nil, r.VerifyLeases, VerifyLease, time.Time{}, 0, answer)
	return next
}

// forgetVerifyFailures drops every failed head whose last failure is verifyForget old.
func (r *Reconciler) forgetVerifyFailures() {
	cutoff := r.clock().Add(-verifyForget)
	for _, failures := range []map[string]verifyFailure{r.verifyFailed, r.readFailed, r.askFailed} {
		for key, failed := range failures {
			if failed.at.Before(cutoff) {
				delete(failures, key)
			}
		}
	}
}

// forgetVerifyCurrentness bounds the remembered decisions by the requests the watch still holds.
// A successor's revision, episode or stream gets its own read, even at the same head.
func (r *Reconciler) forgetVerifyCurrentness(requests []contracts.CIVerifyRequest) {
	if len(r.verifyCurrentness) == 0 {
		return
	}
	held := make(map[verifyCurrentnessKey]struct{}, len(requests))
	for _, request := range requests {
		held[currentnessKey(request)] = struct{}{}
	}
	for key := range r.verifyCurrentness {
		if _, ok := held[key]; !ok {
			delete(r.verifyCurrentness, key)
		}
	}
}

// answer answers the verify requests (answerVerify), then the read requests (read) and then the
// contract's read requests (ask) in turn, until the pass's end or a limit on the App's budget.
func (r *Reconciler) answer(ctx context.Context, writer Writer, requests []contracts.CIVerifyRequest, reads []contracts.CIReadRequest, asks []askedRead) {
	ctx = githubrate.WithCaller(ctx, verifyCaller)
	goOn := func() bool {
		return ctx.Err() == nil && r.limited(ctx, githubapp.AppScope) == nil
	}
	if !r.answerVerify(ctx, writer, requests, goOn) {
		return
	}
	for _, request := range reads {
		if !goOn() || !r.read(ctx, writer, request) {
			return
		}
	}
	for _, asked := range asks {
		if !goOn() || !r.ask(ctx, writer, asked) {
			return
		}
	}
}

// verifyTaken is a verify request as a pass remembers it took it up: its head and the revision it
// was listed at.
type verifyTaken struct {
	head     contracts.CIHead
	revision uint64
}

// answerVerify answers requests, the verify requests the pass listed, oldest first, and reports
// whether the pass goes on to the read requests: false when a limit on the App's budget stopped
// it, or the pass ended (verify).
//
// It reads once which heads count as open (verifyGroups) and answers the requests of open heads
// first, then the rest, each group oldest first. A pass with a backlog of the rest can run for
// many minutes, so before each request of the rest, where the pass has read GitHub since it last
// listed, it lists the requests again, an in-memory read of the process's watch of them, and
// answers first the requests of open heads it has not taken up (openWritten): a head asked for
// during the pass waits for the read under way, not for the backlog. Listing only after a GitHub
// read keeps the listings to one for each request read, and none for a run of requests that wait
// out their backoff. taken holds every request the pass has taken up, those it skipped for their
// backoff among them, so no listing hands one of them back; a request of a head that is not open
// written during the pass is left for the next pass. A listing that fails ends the listings of
// the pass, which answers the rest of what it holds, so a watch that is down costs the pass one
// listing's wait and no more.
func (r *Reconciler) answerVerify(ctx context.Context, writer Writer, requests []contracts.CIVerifyRequest, goOn func() bool) bool {
	taken := make(map[verifyTaken]struct{}, len(requests))
	for _, request := range requests {
		taken[verifyTaken{head: request.Head, revision: request.Revision}] = struct{}{}
	}
	open, rest := r.verifyGroups(ctx, requests)
	listAgain, readSinceListed := true, false
	for len(open) > 0 || len(rest) > 0 {
		var request contracts.CIVerifyRequest
		if len(open) > 0 {
			request, open = open[0], open[1:]
		} else {
			if listAgain && readSinceListed {
				readSinceListed = false
				written, err := r.openWritten(ctx, writer, taken)
				if err != nil {
					listAgain = false
					r.Logger.Warn("ci verify did not list the verify requests again; it answers the rest of those it holds with no new listing", "error", err)
				}
				if len(written) > 0 {
					open = written
					continue
				}
			}
			request, rest = rest[0], rest[1:]
		}
		if !goOn() {
			return false
		}
		goesOn, read := r.verify(ctx, writer, request)
		if !goesOn {
			return false
		}
		readSinceListed = readSinceListed || read
	}
	return true
}

// openWritten lists the verify requests again and answers, oldest first, those of open heads
// (verifyGroups) among the requests the pass has not taken up, and adds every request it found to
// taken: an open one for the pass to answer now, and any other for the next pass.
func (r *Reconciler) openWritten(ctx context.Context, writer Writer, taken map[verifyTaken]struct{}) ([]contracts.CIVerifyRequest, error) {
	listed, err := writer.VerifyRequests(ctx)
	if err != nil {
		return nil, err
	}
	written := listed[:0]
	for _, request := range listed {
		key := verifyTaken{head: request.Head, revision: request.Revision}
		if _, ok := taken[key]; ok {
			continue
		}
		taken[key] = struct{}{}
		written = append(written, request)
	}
	if len(written) == 0 {
		return nil, nil
	}
	open, _ := r.verifyGroups(ctx, written)
	return open, nil
}

// verifyGroups splits requests into those of heads that count as open and the rest, each in the
// order requests holds them. A head counts as open unless Dispatch's own row of its pull request
// says the pull request merged or closed, or holds another head commit (closedHeads): a head
// Dispatch holds no row of counts as open, and so does every head where the rows cannot be read,
// which the WARN names.
func (r *Reconciler) verifyGroups(ctx context.Context, requests []contracts.CIVerifyRequest) (open, rest []contracts.CIVerifyRequest) {
	closed, err := r.closedHeads(ctx, requests)
	if err != nil {
		r.Logger.Warn("ci verify did not read which requested heads are still open; it answers these requests as of open heads",
			"requests", len(requests), "error", err)
		return requests, nil
	}
	if closed == nil {
		return requests, nil
	}
	for i, request := range requests {
		if closed[i] {
			rest = append(rest, request)
		} else {
			open = append(open, request)
		}
	}
	return open, rest
}

// closedHeads reads, in one query, which of requests name a head Dispatch's own row says is no
// longer the head of an open pull request: the row says the pull request merged or closed, or it
// holds another head commit, whenever it learned it. It answers true at the index of each such
// request, and nil where none can be. The row is taken as it stands, unlike a read request's
// (openHead), which counts a head the row learned it moved past only after the request as open:
// every verify request is answered with a whole read, so a row behind GitHub costs its head a
// later place in the pass, never its answer. A pull request Dispatch holds no row of, and a
// request whose number is no number, are not closed. The repository is compared without case, as
// every row is keyed, and a head with rows under two casings of its repository is closed only
// where every one of them says so. A Reconciler with no Pool, a test's, finds no head closed.
func (r *Reconciler) closedHeads(ctx context.Context, requests []contracts.CIVerifyRequest) ([]bool, error) {
	if r.Pool == nil {
		return nil, nil
	}
	// at is the index in requests of each head the query is asked about, in the query's order.
	at := make([]int, 0, len(requests))
	repos := make([]string, 0, len(requests))
	numbers := make([]int64, 0, len(requests))
	shas := make([]string, 0, len(requests))
	for i, request := range requests {
		head := request.Head
		number, err := strconv.ParseInt(head.Number, 10, 64)
		if err != nil {
			continue
		}
		at = append(at, i)
		repos = append(repos, head.Owner+"/"+head.Repo)
		numbers = append(numbers, number)
		shas = append(shas, head.SHA)
	}
	if len(at) == 0 {
		return nil, nil
	}
	rows, err := r.Pool.Query(ctx, `
		select asked.position from unnest($1::text[], $2::bigint[], $3::text[]) with ordinality as asked (repo, number, sha, position)
		join pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.number = asked.number
		group by asked.position
		having bool_and(h.state <> 'open' or h.head_sha <> asked.sha)
	`, repos, numbers, shas)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	closed := make([]bool, len(requests))
	for rows.Next() {
		var position int64
		if err := rows.Scan(&position); err != nil {
			return nil, err
		}
		closed[at[position-1]] = true
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return closed, nil
}

// verifyHeadKey is the key the loop remembers head's failures under (pullHead.key).
func verifyHeadKey(head contracts.CIHead) string {
	return pullHead{owner: head.Owner, repo: head.Repo, number: head.Number, sha: head.SHA}.key()
}

// requestedRead is what readRequested answers for the head a request names: what GitHub answered,
// or, for a read that did not complete, what failed and its error, for the caller to back off or
// give up on (verifyFailure). stopped says a rate limit or the pass's own end stopped the read,
// which is no failure of the head's, and goOn then whether the pass goes on to the next request: a
// limit on one installation's budget costs that installation's heads alone, and a limit on the
// App's ends the pass. changed says the gate refused the writes (Verify), and standing is what the
// rows said under the lock. pull is the head as a complete read reached it, with the token and
// scope of its installation, for a named-pull read of its pull request (retireObsolete).
type requestedRead struct {
	what     string
	err      error
	stopped  bool
	goOn     bool
	changed  bool
	standing headStanding
	pull     pullHead
}

// readRequested reads the head a request names from GitHub whole (readHeadWhole), writes the read
// as the head's read answer of the contract (answerWhole) and records what it read (record); then,
// for a verify request, answered writes the answer, the record and the answer behind the gate
// Verify describes, and the contract's read requests the read answer covers are deleted
// (dischargeWhole). before is the head's classification the caller read before the GitHub read,
// nil where that read failed. created is when the request was stored, zero for a verify request,
// which carries no time. A Reconciler with no Pool, a test's, writes with no lock.
func (r *Reconciler) readRequested(ctx context.Context, writer Writer, head contracts.CIHead, created time.Time, before *headStanding, c *counts, answered func(headAnswer)) requestedRead {
	point, err := r.readPoint(ctx, writer, head.Owner, head.Repo, head.SHA)
	if err != nil {
		return requestedRead{what: "the head's evidence record was not read", err: err}
	}
	pull, answer, what, err, stopped, goOn := r.readHeadWhole(ctx, head.Owner, head.Repo, head.Number, head.SHA, c)
	if stopped {
		return requestedRead{stopped: true, goOn: goOn}
	}
	if err != nil {
		return requestedRead{what: what, err: err}
	}
	// The answer of a verify request is these writes in this order, never one: the read answer,
	// what GitHub answered (record, the runs in one compare-and-swap), and then V0 as the record's
	// verified_rev (MarkVerified), written only once the first two landed whole. Ordered writes are
	// as safe as one: the listener judges readiness on the merged record, the observations of a
	// complete read are durable before the stamp, any write between or after only adds
	// observations (which re-arm the record and take the claim's snapshot away when they change
	// it), and a new settlement episode writes a new request, which V0 is below. One
	// compare-and-swap conditioned on the record's revision before the GitHub read would lose to
	// every write of a waiting head, its own claim's refresh included, and a busy head could wait
	// for ever. The read answer names no pull request, so the gate does not hold it back.
	answerSeq, err := r.answerWhole(ctx, writer, pull, answer, point)
	if err != nil {
		return requestedRead{what: "the read answer of what GitHub answered was not written", err: err}
	}
	landed := false
	write := func() {
		if _, landed = r.record(ctx, writer, pull, answer); landed && answered != nil {
			answered(answer)
		}
	}
	number, err := strconv.Atoi(head.Number)
	if r.Pool == nil || err != nil {
		write()
	} else {
		var standing headStanding
		wrote, err := r.writeUnderHeadLock(ctx, head.Owner+"/"+head.Repo, number, head.SHA, func(tx pgx.Tx) (bool, error) {
			read, err := r.openHead(ctx, tx, head, created)
			if err != nil {
				if before != nil || ctx.Err() != nil {
					return false, err
				}
				return true, nil
			}
			standing = read
			if before == nil {
				return !standing.former, nil
			}
			return standing == *before, nil
		}, write)
		if err != nil {
			if ctx.Err() != nil {
				return requestedRead{stopped: true}
			}
			return requestedRead{what: "the pull request's head was not read under its lock", err: err}
		}
		if !wrote {
			r.dischargeWhole(ctx, writer, pull, answerSeq, point.Boundary)
			return requestedRead{changed: true, standing: standing}
		}
	}
	if !landed {
		return requestedRead{what: "a write of what GitHub answered did not land", err: errWriteNotLanded}
	}
	r.dischargeWhole(ctx, writer, pull, answerSeq, point.Boundary)
	return requestedRead{pull: pull}
}

// readHeadWhole reads one head from GitHub whole (readWhole) with an installation token of its
// repository, and answers the head as it read it and what GitHub answered. A read that did not
// complete answers what failed and its error, or stopped where a rate limit or the pass's own end
// stopped it, with goOn, as readRequested answers them (stoppedBy).
func (r *Reconciler) readHeadWhole(ctx context.Context, owner, repo, number, sha string, c *counts) (pull pullHead, answer headAnswer, what string, err error, stopped, goOn bool) {
	token, reads, err := r.GitHub.RepositoryTokenWithReads(ctx, owner, repo)
	if at := r.stopAt(err, githubapp.AppScope); at != nil {
		return pullHead{}, headAnswer{}, "", nil, true, at.scope != githubapp.AppScope
	}
	if err != nil {
		return pullHead{}, headAnswer{}, "no token for the repository", err, false, true
	}
	scope := r.GitHub.TokenScope(token)
	if at := r.limited(ctx, scopes(scope)...); at != nil {
		return pullHead{}, headAnswer{}, "", nil, true, at.scope != githubapp.AppScope
	}
	pull = pullHead{token: token, scope: scope, owner: owner, repo: repo, number: number, sha: sha, reads: reads}
	// The count is the caller's own: the pass's pace and its line are no part of it, and an
	// unpaced count leaves no gap between requests (pace).
	answer, err = r.readWhole(ctx, pull, c)
	if err != nil {
		if stopped, goOn := r.stoppedBy(ctx, err, scope); stopped {
			return pullHead{}, headAnswer{}, "", nil, true, goOn
		}
		return pullHead{}, headAnswer{}, "GitHub's answer for the head was not read whole", err, false, true
	}
	return pull, answer, "", nil, false, true
}

// stoppedBy reports whether err, a GitHub read's under scope, is a rate limit or the end of ctx,
// which stops a read with no failure of the head's, and then whether the pass goes on to the next
// request: a limit on one installation's budget costs that installation's heads alone, and a limit
// on the App's, or the pass's own end, ends the pass.
func (r *Reconciler) stoppedBy(ctx context.Context, err error, scope string) (stopped, goOn bool) {
	if at := r.stopAt(err, scope); at != nil {
		return true, at.scope != githubapp.AppScope
	}
	if ctx.Err() != nil {
		return true, false
	}
	return false, true
}

// failure records one failed answer of a request at now in failures, keyed by key, and answers it
// with whether the request is given up (permanentVerifyFailure) and how long the next read waits.
func failure(failures *map[string]verifyFailure, key string, failed verifyFailure, episode, revision uint64, now time.Time, err error) (verifyFailure, time.Duration) {
	failed.episode, failed.revision, failed.at = episode, revision, now
	failed.failures++
	var retry time.Duration
	if permanentVerifyFailure(err) {
		failed.gaveUp = true
	} else {
		retry = verifyRetryAfter(failed.failures)
		failed.retryAt = now.Add(retry)
	}
	remember(failures, key, failed)
	return failed, retry
}

// verify answers one verify request (Verify), and reports whether the pass goes on to the next:
// false when a limit on the App's budget stopped it, or the pass ended; and whether it read the
// head from GitHub for it (readRequested), which a request of an episode given up, of a head that
// waits out its backoff, or of a former head of an open pull request (openHead), is answered
// without.
func (r *Reconciler) verify(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) (goOn, read bool) {
	if r.verifyCurrentness[currentnessKey(request)].retired {
		// The stop committed before an earlier delete failed. Re-check the stream and episode
		// guards through RetireVerify before deleting only this exact revision.
		r.finishRetirement(ctx, writer, request, retirementFields(request), nil)
		return true, false
	}
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.verifyFailed[key]
	if held && failed.episode != request.Episode {
		// A new settlement episode of the head is asked afresh, whatever the last one met. The run
		// ids of its suites the last read found stay (suiteRuns): they are a fact of the head, not
		// of the episode, and the read's own write of a run new to the record moves the listener
		// to a new episode, so forgetting them would lose the comparison just where GitHub is
		// adding runs.
		held, failed = false, verifyFailure{suiteRuns: failed.suiteRuns}
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	if held && failed.gaveUp {
		// An episode given up whose mark did not land is marked before its request goes.
		if failed.unmarked {
			if !r.markGivenUp(ctx, request, fields) {
				return true, false
			}
			failed.unmarked = false
			remember(&r.verifyFailed, key, failed)
		}
		r.doneVerifying(ctx, writer, request)
		return true, false
	}
	if held && now.Before(failed.retryAt) && (failed.failures > 0 || failed.revision == request.Revision) {
		// A failed head waits out its backoff, whichever request of the episode asks; a head whose
		// answer was held (judgeSuites) waits until its readAgain, and is read at once when its
		// request is written again.
		return true, false
	}
	// A former head's request that no retirement may end waits verifyCurrentnessInterval before its
	// next mark and attempt, as retireObsolete bounds its own reads.
	formerHead := func() {
		if !r.verifyFormer(ctx, writer, request, fields) {
			return
		}
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = now.Add(verifyCurrentnessInterval)
		remember(&r.verifyFailed, key, failed)
	}
	var standing *headStanding
	if read, err := r.openHead(ctx, r.Pool, head, time.Time{}); err == nil {
		if read.former {
			formerHead()
			return true, false
		}
		standing = &read
	} else {
		r.Logger.Warn("ci verify did not read what a held head stands at; it answers the request with no check of the rows before its read", append(fields, "error", err)...)
	}
	fail := func(what string, err error) {
		failed, retry := failure(&r.verifyFailed, key, failed, request.Episode, request.Revision, now, err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up an episode: no later read of the head mends its failure",
				append(fields, "reason", what, "failures", failed.failures, "error", err)...)
			if !r.markGivenUp(ctx, request, fields) {
				failed.unmarked = true
				remember(&r.verifyFailed, key, failed)
				return
			}
			r.doneVerifying(ctx, writer, request)
			return
		}
		r.Logger.Warn("ci verify did not answer a verify request: "+what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", err)...)
	}
	var c counts
	// The answer is written under the same lock as what GitHub answered (readRequested), once no
	// check suite of the head holds it (judgeSuites). now was read before the GitHub read, so a read
	// judged past a suite's quiet time began after it ended. The run ids are kept before the answer
	// is written, so a write that fails keeps them for the next read too.
	var judged suiteJudgement
	var unanswered error
	requested := r.readRequested(ctx, writer, head, time.Time{}, standing, &c, func(answer headAnswer) {
		judged = judgeSuites(answer.suites, answer.runs, failed.suiteRuns, now)
		failed.suiteRuns = judged.runs
		if judged.held != "" {
			return
		}
		_, unanswered = writer.MarkVerified(ctx, head, request.Revision, request.Stream)
	})
	if requested.stopped {
		return requested.goOn, true
	}
	if requested.err != nil {
		fail(requested.what, requested.err)
		return true, true
	}
	if requested.changed {
		if requested.standing.former {
			formerHead()
			return true, true
		}
		r.Logger.Info("ci verify wrote nothing of a head it read: its pull request moved on while GitHub answered", fields...)
		return true, true
	}
	if judged.held != "" {
		// GitHub may still be filling the head (judgeSuites). The runs read are written, and no
		// answer is, so the head is not announced on runs GitHub is about to add to. This is no
		// failure of the read; the head is read again at judged.readAgain, or at once when its
		// request is written again.
		failed.episode, failed.revision, failed.at = request.Episode, request.Revision, now
		failed.failures = 0
		failed.retryAt = judged.readAgain
		remember(&r.verifyFailed, key, failed)
		r.Logger.Info("ci verify held its answer: GitHub still runs a check suite of the head",
			append(fields, "suite", judged.held, "reason", judged.reason, "retry_in", judged.readAgain.Sub(now).String())...)
		retired, goesOn := r.retireObsolete(ctx, writer, request, requested.pull, &c)
		if retired {
			delete(r.verifyFailed, key)
		}
		return goesOn, true
	}
	if unanswered != nil {
		fail("the answer was not written", unanswered)
		return true, true
	}
	delete(r.verifyFailed, key)
	r.doneVerifying(ctx, writer, request)
	for _, suite := range judged.passed {
		r.Logger.Info("ci verify answered past an open GitHub Actions suite whose runs all completed",
			append(fields, "suite", suite.id, "newest_change", suite.newest.UTC().Format(time.RFC3339))...)
	}
	return true, true
}

// verifyFormer ends, with no answer, the episode of a verify request of a former head of an open
// pull request, which no read of GitHub reaches (R8). It stops the episode on the record
// (cistore.Writer.RetireVerify), as the listener's protocol has Dispatch end an episode it will not
// answer, and deletes the request once the stop commits or the episode is found ended. The issues
// that hold the pull request are marked once, so the check states settler publishes what the
// record holds at that head: for a stop it commits, by Dispatch's CI record watch, which marks a
// stopped episode's record as it marks the listener's own give-up (delivery's recordOwesMark); for
// every other outcome, here (markPullRequest). A retirement or a mark that fails is logged, and the
// request stays for the next pass. held is true for an episode no retirement may end -- a request
// that names no claim, or a record settled or answered already -- whose request stays with its
// listener.
func (r *Reconciler) verifyFormer(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any) (held bool) {
	outcome, revision, err := writer.RetireVerify(ctx, request)
	if err != nil {
		r.Logger.Warn("ci verify did not end the episode of a former head; it tries again at its next pass", append(fields, "error", err)...)
		return false
	}
	if !retirementStopped(outcome) {
		head := request.Head
		if number, err := strconv.Atoi(head.Number); err == nil {
			if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, ""); err != nil {
				r.Logger.Warn("ci verify did not mark the issues that hold a pull request of a former head; it marks them at its next pass", append(fields, "error", err)...)
				return false
			}
		}
	}
	if !retirementEndsEpisode(outcome) {
		reason := "the request names no claim, or the record's claim is another's or settled"
		if retirementAnswered(outcome) {
			reason = "the record holds an answer of the request already"
		}
		r.Logger.Info("ci verify left the request of a former head with its listener", append(fields, "reason", reason)...)
		return true
	}
	key := currentnessKey(request)
	ended := r.verifyCurrentness[key]
	ended.retired = true
	remember(&r.verifyCurrentness, key, ended)
	r.Logger.Info("ci verify ended the episode of a former head", append(fields, "stop_revision", revision)...)
	r.doneVerifying(ctx, writer, request)
	return false
}

// markGivenUp marks the issues that hold the pull request of a verify request given up
// (markPullRequest), where the row that wins across the case spellings of its repository still
// holds the request's head as its open pull request's, so the check states settler publishes the
// state the record holds, which the listener will not settle: a rerun's terminal failure that
// replaced a success is published even where GitHub refuses the read. It reports whether the
// mark, or the finding that none is owed, is made; a mark that fails is logged.
func (r *Reconciler) markGivenUp(ctx context.Context, request contracts.CIVerifyRequest, fields []any) bool {
	head := request.Head
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return true
	}
	if err := r.markPullRequest(ctx, r.Pool, head.Owner+"/"+head.Repo, number, head.SHA); err != nil {
		r.Logger.Warn("ci verify did not mark the issues that hold a pull request whose verification it gave up; it marks them at its next pass", append(fields, "error", err)...)
		return false
	}
	return true
}

// namedPullRead is evidence from one unconditional read of a pull request by its own number.
// A successful read has a matching number, an open or closed state and a nonempty head SHA.
// readAt is set even for a failed attempt, but not when a limit or cancellation prevents it.
type namedPullRead struct {
	readAt time.Time
	number int64
	status int
	state  string
	sha    string
}

func (p namedPullRead) fields() []any {
	return []any{"pull_read_at", p.readAt.UTC(), "pull_status", p.status, "pull_number", p.number,
		"pull_state", p.state, "pull_head_sha", p.sha}
}

// readNamedPull reuses the whole read's installation token, scope, counter and pacing.
// No ETag or SHA-wide pull-request listing can supply currentness evidence. Only a 200 with
// every required field is usable; every refusal, missing field or mismatched number is an error.
func (r *Reconciler) readNamedPull(ctx context.Context, pull pullHead, c *counts) (evidence namedPullRead, at *stop, err error) {
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	r.pace(ctx, c)
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	if at := r.limited(ctx, scopes(pull.scope)...); at != nil {
		return evidence, at, nil
	}
	if err := ctx.Err(); err != nil {
		return evidence, nil, err
	}
	path := githubapp.RepoPath(pull.owner, pull.repo) + "/pulls/" + pull.number
	c.restRequests++
	body, status, header, err := r.GitHub.Read(ctx, pull.token, path)
	evidence.readAt, evidence.status = r.clock(), status
	if at := r.stopAt(err, pull.scope); at != nil {
		return evidence, at, nil
	}
	if err != nil {
		return evidence, nil, err
	}
	if err := githubapp.CheckRepositoryResponse(status, header, body, pull.repository(), path); err != nil {
		if at := r.stopAt(err, pull.scope); at != nil {
			return evidence, at, nil
		}
		return evidence, nil, err
	}
	if status != http.StatusOK {
		return evidence, nil, fmt.Errorf("the named pull request read answered HTTP %d, not 200", status)
	}
	var payload struct {
		Number int64  `json:"number"`
		State  string `json:"state"`
		Head   struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return evidence, nil, fmt.Errorf("decode the named pull request: %w", githubapp.ShownErr(err))
	}
	evidence.number, evidence.state, evidence.sha = payload.Number, payload.State, payload.Head.SHA
	number, err := strconv.ParseInt(pull.number, 10, 64)
	if err != nil || number <= 0 || payload.Number != number ||
		(payload.State != "open" && payload.State != "closed") || payload.Head.SHA == "" {
		return evidence, nil, errors.New("the named pull request read lacks matching number, state or head.sha")
	}
	return evidence, nil, nil
}

// hasPullRow checks only that Dispatch can read a row for head's own pull request.
// The row's state and SHA are never evidence for stopping an episode.
func (r *Reconciler) hasPullRow(ctx context.Context, head contracts.CIHead) (bool, error) {
	if r.Pool == nil {
		return false, nil
	}
	number, err := strconv.ParseInt(head.Number, 10, 64)
	if err != nil || number <= 0 {
		return false, nil
	}
	var found bool
	err = r.Pool.QueryRow(ctx, `
		select exists (select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2)
	`, head.Owner+"/"+head.Repo, number).Scan(&found)
	return found, err
}

// retireObsolete is reached only where a suite holds the answer (judgeSuites). It reads this
// request's own pull request at most once each thirty minutes, including failed attempts, and
// keeps the full verify reads unchanged. A missing or unreadable stored row, or a request with no
// claim ID, keeps the hold.
// Only a 200 proving the pull closed or open at another SHA permits RetireVerify. That guarded
// stop authorizes no publication; only Stopped or Ended permits deleting this request's revision.
func (r *Reconciler) retireObsolete(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, pull pullHead, c *counts) (retired, goOn bool) {
	if ctx.Err() != nil {
		return false, false
	}
	if request.ClaimID == "" {
		return false, true
	}
	key := currentnessKey(request)
	held := r.verifyCurrentness[key]
	if !held.readAt.IsZero() && r.clock().Before(held.readAt.Add(verifyCurrentnessInterval)) {
		return false, true
	}
	head := request.Head
	fields := retirementFields(request)
	found, err := r.hasPullRow(ctx, head)
	if err != nil {
		if ctx.Err() == nil {
			r.Logger.Warn("ci verify kept a running-suite hold: its pull request row could not be read", append(fields, "error", err)...)
		}
		return false, ctx.Err() == nil
	}
	if !found {
		return false, true
	}
	evidence, at, err := r.readNamedPull(ctx, pull, c)
	if !evidence.readAt.IsZero() {
		held.readAt = evidence.readAt
		remember(&r.verifyCurrentness, key, held)
	}
	if at != nil {
		return false, at.scope != githubapp.AppScope
	}
	if ctx.Err() != nil {
		return false, false
	}
	if err != nil {
		r.Logger.Warn("ci verify kept a running-suite hold: its named pull request read was inconclusive",
			append(append(fields, evidence.fields()...), "error", err)...)
		return false, true
	}
	if evidence.state == "open" && evidence.sha == head.SHA {
		return false, true
	}
	return r.finishRetirement(ctx, writer, request, fields, func(revision uint64) {
		held.retired = true
		remember(&r.verifyCurrentness, key, held)
		r.Logger.Info("ci verify retired an obsolete episode",
			append(append(fields, evidence.fields()...), "stop_revision", revision)...)
	})
}

func retirementFields(request contracts.CIVerifyRequest) []any {
	head := request.Head
	return []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA,
		"request", request.Revision, "episode", request.Episode, "stream", request.Stream}
}

// finishRetirement runs RetireVerify's stream and episode guards and deletes request only when the
// stop commits or the episode already ended. Before deleting, recordStop records and logs a newly
// proved retirement when supplied.
func (r *Reconciler) finishRetirement(ctx context.Context, writer Writer, request contracts.CIVerifyRequest, fields []any, recordStop func(revision uint64)) (retired, goOn bool) {
	outcome, revision, err := writer.RetireVerify(ctx, request)
	if err != nil {
		r.Logger.Warn("ci verify did not retire an obsolete episode", append(fields, "error", err)...)
		return false, ctx.Err() == nil
	}
	if !retirementEndsEpisode(outcome) {
		return false, true
	}
	if recordStop != nil {
		recordStop(revision)
	}
	r.doneVerifying(ctx, writer, request)
	return true, true
}

// read answers one read request (Verify), and reports whether the pass goes on to the next: false
// when a limit on the App's budget stopped it, or the pass ended. Its calls to GitHub count under
// the verify loop's caller kind (verifyCaller), which answer tags, as a verify request's do.
func (r *Reconciler) read(ctx context.Context, writer Writer, request contracts.CIReadRequest) bool {
	head, key := request.Head, verifyHeadKey(request.Head)
	now := r.clock()
	failed, held := r.readFailed[key]
	if held && failed.gaveUp {
		r.doneReading(ctx, writer, request)
		return true
	}
	if held && now.Before(failed.retryAt) {
		return true
	}
	fields := []any{"repository", head.Owner + "/" + head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision}
	standing, err := r.openHead(ctx, r.Pool, head, request.Created)
	if err != nil {
		r.Logger.Warn("ci verify did not read whether a held head is still open; it reads the head at its next pass", append(fields, "error", err)...)
		return true
	}
	if !standing.current {
		// The pull request closed or merged, moved on to a head the row learned after the
		// listener asked, or replaced this head with a push: no settlement of this head is waited
		// on, and a read would buy nothing.
		r.doneReading(ctx, writer, request)
		return true
	}
	var c counts
	read := r.readRequested(ctx, writer, head, request.Created, &standing, &c, nil)
	r.readRequestCalls.Add(int64(c.restRequests))
	if read.stopped {
		return read.goOn
	}
	if read.err != nil {
		failed, retry := failure(&r.readFailed, key, failed, 0, request.Revision, now, read.err)
		if failed.gaveUp {
			r.Logger.Error("ci verify gave up a read request: no later read of the head mends its failure",
				append(fields, "reason", read.what, "failures", failed.failures, "error", read.err)...)
			r.doneReading(ctx, writer, request)
			return true
		}
		r.Logger.Warn("ci verify did not answer a read request: "+read.what,
			append(fields, "failures", failed.failures, "retry_in", retry.String(), "error", read.err)...)
		return true
	}
	delete(r.readFailed, key)
	r.readRequestsRead.Add(1)
	r.doneReading(ctx, writer, request)
	if read.changed {
		r.Logger.Info("ci verify wrote nothing of a held head it read: its pull request moved on while GitHub answered",
			append(fields, "requests", c.restRequests)...)
		return true
	}
	// Its requests are on this line too: a process that answers read requests and runs no pass
	// writes no pass line to count them on.
	r.Logger.Info("ci verify read a held head from GitHub", append(fields, "requests", c.restRequests)...)
	return true
}

// headStateNone is the state a read answer's line gives a head that no pull request names, and
// headStateUnknown the state it gives a head whose state was not read (ask).
const (
	headStateNone    = "none"
	headStateUnknown = "unknown"
)

// readAnswered is what one answer of a read request of the contract committed, as its line names it:
// the sequence of the record change its write committed, whether that change's record is complete,
// the head's state and why it was not read, and why the answer is not complete.
type readAnswered struct {
	seq      uint64
	complete bool
	state    string
	stateErr error
	cause    string
}

// stated sets the answer's state from its read, which answered state or failed with err: unknown,
// and err, where it failed.
func (a *readAnswered) stated(state string, err error) {
	a.state, a.stateErr = state, err
	if err != nil {
		a.state = headStateUnknown
	}
}

// ask answers one read request of the contract (Verify), and reports whether the pass goes on
// to the next: false when a limit on the App's budget stopped it, or the pass ended.
//
// Nothing Dispatch's rows say of the head gates it, as openHead gates a read request: the request
// may name a head of any age, open, closed or merged, or one GitHub alone knows, and every one is
// read. The answer reads the sequence of the head's evidence record, its snapshot boundary, and
// then the head from GitHub whole (readWhole), and writes it through the writer as one read answer
// with its boundary and read time (cistore.Writer.RecordAnswer), so the revision that change makes
// answers the read. A read that gave up its statuses list or its workflow runs, or did not list one
// because its token holds no Commit statuses or no Actions (headAnswer.unread), is no whole read:
// its answer is written with what it read, not complete, naming each list it lacks and why
// (cistore.Writer.RecordPartialAnswer). A read that meets a failure no later read mends
// (permanentVerifyFailure) -- GitHub refusing the head, the App not installed on its repository, a
// limit the read reached, or the record's bound refusing the answer -- is answered by a change of
// the head's record as it stands, not complete, naming that failure
// (cistore.Writer.RecordUnreadable), at the boundary read before the read began and never read
// again after the failure, so no reader asks for the head for ever. Each answer logs one line,
// `ci read answered`, with the head's repo and sha, the reason the request names, its state,
// record_seq (the sequence its write committed, which the acknowledged revision whose range holds
// it answers), complete, and cause
// where it is not complete; and requests, the GitHub requests the answer sent, as the read
// request's line has them. The state is the line's alone, read once the answer is written
// (headState, rowState): a read of it that fails leaves the answer as written, and the line names
// the state unknown and the failure as state_error.
// The request is then deleted where the answer's boundary covers it (cistore.Writer.DoneAsking):
// at the revision listed, and where a redelivery put it again during the read for no new change,
// at a seq the boundary is at or above. A change committed during the read puts it again at a seq
// past the boundary, and an answer whose change holds a cause newer than its boundary that leaves
// the head owing a read renews it at the answer's own sequence: either stays for the next pass, as
// does a reader's request put again since the listing, which holds no seq. Any other failure, the
// failure of such a renewal among them, leaves the request for a later pass after a wait that
// doubles from verifyRetry to verifyRetryMax (askFailed), named at WARN.
//
// A request that a whole read of its head since the listing discharged (wholeAnswers.covers) is
// passed over: the read's answer deleted it, and it costs no second read.
//
// Its calls to GitHub count under the verify loop's caller kind (verifyCaller), which answer tags,
// as a read request's do.
func (r *Reconciler) ask(ctx context.Context, writer Writer, asked askedRead) bool {
	head := asked.Head
	key := head.String()
	now := r.clock()
	failed, held := r.askFailed[key]
	if held && now.Before(failed.retryAt) || r.answered.covers(asked) {
		return true
	}
	var c counts
	answer, boundary, what, err, stopped, goOn := r.answerAsk(ctx, writer, head, &c)
	if stopped {
		return goOn
	}
	if err != nil && permanentVerifyFailure(err) {
		answer, what, err = r.answerUnreadable(ctx, writer, head, boundary, what+": "+err.Error())
	}
	if err != nil {
		failed.revision, failed.at = asked.Revision, now
		failed.failures++
		retry := verifyRetryAfter(failed.failures)
		failed.retryAt = now.Add(retry)
		remember(&r.askFailed, key, failed)
		r.Logger.Warn("ci verify did not answer a read request of the contract: "+what,
			"repo", head.Owner+"/"+head.Repo, "sha", head.SHA, "request", asked.Revision, "reason", asked.Reason,
			"failures", failed.failures, "retry_in", retry.String(), "error", err)
		return true
	}
	delete(r.askFailed, key)
	line := []any{"repo", head.Owner + "/" + head.Repo, "sha", head.SHA, "reason", asked.Reason, "state", answer.state,
		"record_seq", answer.seq, "complete", answer.complete}
	if answer.stateErr != nil {
		line = append(line, "state_error", answer.stateErr)
	}
	if !answer.complete {
		line = append(line, "cause", answer.cause)
	}
	r.Logger.Info("ci read answered", append(line, "requests", c.restRequests)...)
	r.doneAsking(ctx, writer, asked, boundary)
	return true
}

// answerAsk reads head from GitHub whole and writes it as one read answer (ask) at boundary, the
// head's evidence sequence read before the read begins, which it answers too, and then reads the
// head's state for the answer's line (headState). A read that did not complete answers what failed
// and its error, or stopped, with goOn, where a rate limit or the pass's own end stopped it, as
// readRequested answers them.
func (r *Reconciler) answerAsk(ctx context.Context, writer Writer, head cievidence.Head, c *counts) (answer readAnswered, boundary uint64, what string, err error, stopped, goOn bool) {
	boundary, err = writer.EvidenceSeq(ctx, head)
	if err != nil {
		return readAnswered{}, 0, "the head's evidence record was not read", err, false, true
	}
	read := cievidence.ReadPoint{Boundary: boundary, ReadAt: r.clock()}
	pull, whole, what, err, stopped, goOn := r.readHeadWhole(ctx, head.Owner, head.Repo, "", head.SHA, c)
	if stopped || err != nil {
		return readAnswered{}, boundary, what, err, stopped, goOn
	}
	answer.cause = whole.unread()
	if answer.cause != "" {
		answer.seq, err = writer.RecordPartialAnswer(ctx, r.readAnswer(pull, whole, read), answer.cause)
	} else {
		answer.seq, answer.complete, err = writer.RecordAnswer(ctx, r.readAnswer(pull, whole, read))
		if !answer.complete {
			answer.cause = "the read left a run or a status of the record held"
		}
	}
	if err != nil {
		return readAnswered{}, boundary, "the answer was not written", err, false, true
	}
	answer.stated(r.headState(ctx, pull, c))
	return answer, boundary, "", nil, false, true
}

// answerUnreadable answers a read request of head that no read of GitHub answers whole, for cause,
// by a change of its record as it stands, not complete, at boundary, the head's evidence sequence
// answerAsk read before the read began (cistore.Writer.RecordUnreadable), and then reads the head's
// state for the answer's line: its row's alone, none where no row names it, since GitHub answers
// nothing of a head it refused.
func (r *Reconciler) answerUnreadable(ctx context.Context, writer Writer, head cievidence.Head, boundary uint64, cause string) (answer readAnswered, what string, err error) {
	answer.seq, err = writer.RecordUnreadable(ctx, head, boundary, cause)
	if err != nil {
		return readAnswered{}, "the answer of a head GitHub was not read of was not written", err
	}
	answer.cause = cause
	answer.stated(r.rowState(ctx, head.Owner, head.Repo, head.SHA))
	return answer, "", nil
}

// headState is the state of head's newest pull request, as a read answer's line names it: the
// state of the newest pull request Dispatch's rows hold head as the head of (rowState), else of the
// newest GitHub names for the commit (githubapp.Client.CommitPullRequests, every page, paced as the
// read is): merged where it merged, else open or closed; and none where neither names one.
func (r *Reconciler) headState(ctx context.Context, head pullHead, c *counts) (string, error) {
	state, err := r.rowState(ctx, head.owner, head.repo, head.sha)
	if err != nil || state != headStateNone {
		return state, err
	}
	pulls, err := readList(ctx, r, c, func(ctx context.Context, page int) (githubapp.ObjectPage, error) {
		return r.GitHub.CommitPullRequests(ctx, head.token, head.owner, head.repo, head.sha, page, "")
	})
	if err != nil {
		return "", err
	}
	newest := -1.0
	for _, pull := range pulls {
		number, ok := jsonCount(pull["number"])
		if !ok || number <= newest {
			continue
		}
		newest = number
		switch {
		case pull["merged_at"] != nil:
			state = "merged"
		case pull["state"] == "open":
			state = "open"
		default:
			state = "closed"
		}
	}
	return state, nil
}

// rowState is the state Dispatch's row of the newest pull request whose head is sha holds (open,
// closed or merged), of the repository compared without case as every row is keyed, and none where
// no row holds sha or the Reconciler has no Pool, a test's.
func (r *Reconciler) rowState(ctx context.Context, owner, repo, sha string) (string, error) {
	if r.Pool == nil {
		return headStateNone, nil
	}
	var state string
	err := r.Pool.QueryRow(ctx, `
		select state from pull_request_heads
		where lower(repo) = lower($1) and head_sha = $2
		order by number desc limit 1
	`, owner+"/"+repo, sha).Scan(&state)
	if errors.Is(err, pgx.ErrNoRows) {
		return headStateNone, nil
	}
	return state, err
}

// doneAsking deletes the requests of asked's head that an answer at boundary covers
// (cistore.Writer.DoneAsking).
func (r *Reconciler) doneAsking(ctx context.Context, writer Writer, asked askedRead, boundary uint64) {
	if err := writer.DoneAsking(ctx, asked, boundary); err != nil {
		r.Logger.Warn("ci verify did not delete a read request of the contract",
			"repo", asked.Head.Owner+"/"+asked.Head.Repo, "sha", asked.Head.SHA, "request", asked.Revision, "error", err)
	}
}

// headStanding is what Dispatch's rows say of a head a read or verify request names (openHead):
// whether it may still be the head of an open pull request (current), and whether it is a former
// head of the open pull request instead (former), which no read of GitHub reaches.
type headStanding struct {
	current bool
	former  bool
}

// openHead reads what Dispatch's rows say of a request's head, through q, the pool or the
// transaction that holds the lock of the pull request's head: the row that wins across the case
// spellings of the request's repository (authoritativeHead) decides, read before anything of it is
// tested, so neither the case of the request's name nor a second row under another case answers
// for the pull request. The head is not current where that row says the pull request closed or
// merged, where the head is a former head of it that it does not hold now, and where the row holds
// another head that it learned after the listener wrote the request (event_at after created, the
// request's own time; a verify request carries none): the pull request moved on. It is current
// where the row holds this head, where it holds another head it learned before the request and
// does not name this one a former head -- the row may be the older, as when the `synchronize`
// delivery of this head was lost, so the head is read -- and where Dispatch holds no row of it, a
// pull request no event of has reached Dispatch. A Reconciler with no Pool, a test's, reads every
// head.
func (r *Reconciler) openHead(ctx context.Context, q rowQuerier, head contracts.CIHead, created time.Time) (headStanding, error) {
	if r.Pool == nil {
		return headStanding{current: true}, nil
	}
	number, err := strconv.Atoi(head.Number)
	if err != nil {
		return headStanding{current: true}, nil
	}
	row, found, err := authoritativeHead(ctx, q, head.Owner+"/"+head.Repo, number, head.SHA)
	if err != nil {
		return headStanding{}, err
	}
	switch {
	case !found:
		return headStanding{current: true}, nil
	case row.state != "open":
		return headStanding{}, nil
	case row.sha == head.SHA:
		return headStanding{current: true}, nil
	case row.former:
		return headStanding{former: true}, nil
	}
	newer := row.eventAt != nil && !created.IsZero() && row.eventAt.After(created)
	return headStanding{current: !newer}, nil
}

// doneVerifying deletes request where the key still holds it at its revision.
func (r *Reconciler) doneVerifying(ctx context.Context, writer Writer, request contracts.CIVerifyRequest) {
	head := request.Head
	if err := writer.DoneVerifying(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a verify request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

// doneReading deletes request where the key still holds it at its revision.
func (r *Reconciler) doneReading(ctx context.Context, writer Writer, request contracts.CIReadRequest) {
	head := request.Head
	if err := writer.DoneReading(ctx, head, request.Revision); err != nil {
		r.Logger.Warn("ci verify did not delete a read request",
			"repository", head.Owner+"/"+head.Repo, "pr", head.Number, "sha", head.SHA, "request", request.Revision, "error", err)
	}
}

// verifyRetryAfter is how long the verify loop leaves a head after the failures-th failed answer in
// a row of one episode: verifyRetry, doubled at each failure after the first, up to verifyRetryMax
// (verifyBackoff).
func verifyRetryAfter(failures int) time.Duration {
	return verifyBackoff.Ceiling(failures)
}

// permanentVerifyFailure reports whether err is a failure every later read of the head would
// meet again: the App is not installed on the repository (deleted, or left by the App, after its
// webhooks), GitHub answers a read of the repository or the commit 404, or 403 with no rate limit
// behind it (githubapp.ErrRepositoryUnreadable, which githubapp.CheckRepositoryResponse makes of
// both, so no *githubapp.StatusError carries them), or 410, a page past githubapp's response
// limit, a listing that does not end within maxPages, or the bound's refusal of the answer's own
// write (bus.ErrTooLarge from MarkVerified, where the stamp alone would take the record past its
// bound, and the store writes it marked Overflowed). A write of what GitHub answered past the
// record's bound never reaches here: record takes it as written (refused), the store writes the
// record marked Overflowed, and what ends that episode is the listener letting its claim go on an
// Overflowed record (cistore's checkVerify).
func permanentVerifyFailure(err error) bool {
	var tooLarge *githubapp.ResponseTooLargeError
	var status *githubapp.StatusError
	switch {
	case errors.Is(err, githubapp.ErrNoInstallation), errors.Is(err, githubapp.ErrRepositoryUnreadable), errors.Is(err, errTooManyPages), errors.Is(err, bus.ErrTooLarge), errors.As(err, &tooLarge):
		return true
	case errors.As(err, &status):
		return status.Status == http.StatusNotFound || status.Status == http.StatusGone
	}
	return false
}

// suiteJudgement is what judgeSuites makes of the check suites of one whole read of a head.
type suiteJudgement struct {
	// held names the first suite that holds the answer, "" where none does, and reason says why.
	held, reason string
	// readAgain is when the verify loop reads a held head again.
	readAgain time.Time
	// passed is each GitHub Actions suite that has not completed which the answer goes past.
	passed []passedSuite
	// runs is the run ids of each GitHub Actions suite that has not completed, by suite id.
	runs map[string][]string
}

// passedSuite is a GitHub Actions suite that has not completed which an answer goes past, and its
// newest change (suiteNewest).
type passedSuite struct {
	id     string
	newest time.Time
}

// judgeSuites judges whether the check suites of one whole read of a head, which began at now,
// hold the verify answer, suite by suite. A suite that has completed, or has no run in it
// (latest_check_runs_count not above zero), holds nothing: a suite another App leaves queued with
// no run of its own holds nothing in the record either. Another App's suite that has not completed
// and has runs holds, since no read shows that such an App has finished creating its checks.
//
// A GitHub Actions suite (githubActionsSlug) that has not completed holds while one of its runs on
// the head has not completed, and for actionsSuiteQuiet after its newest change (suiteNewest). Past
// that it holds only where seen, the run ids the head's last whole read found in the suite, lacks
// one of this read's: GitHub added a run since. Otherwise the answer goes past it (passed). Every
// suite is judged, so runs holds the run ids of every such suite, whichever suite holds. Two rare
// cases hold too: a GitHub Actions suite whose updated_at, or the completed_at of one of whose
// runs, does not parse, and a suite GitHub lists with no id.
//
// A held head is read again at the latest end of its holds, a quiet hold's end or verifyRetry
// after now for any other, and never later than verifyRetry after now. Suite and run ids are
// decimal strings (contracts.GithubPRNumber); a run that names no suite belongs to none.
func judgeSuites(suites, runs []object, seen map[string][]string, now time.Time) suiteJudgement {
	var judged suiteJudgement
	retry := now.Add(verifyRetry)
	// latest is the latest end of the holds met: a quiet hold's end, and retry for any other.
	var latest time.Time
	hold := func(suite, reason string, until time.Time) {
		if judged.held == "" {
			judged.held, judged.reason = suite, reason
		}
		if until.After(latest) {
			latest = until
		}
	}
	var bySuite map[string][]object
	for _, raw := range suites {
		if status, _ := raw["status"].(string); status == "" || status == "completed" {
			continue
		}
		if count, ok := jsonCount(raw["latest_check_runs_count"]); !ok || count <= 0 {
			continue
		}
		id := contracts.GithubPRNumber(raw["id"])
		app, _ := raw["app"].(object)
		slug, _ := app["slug"].(string)
		switch {
		case id == "":
			// GitHub gives every suite an id: one with none is matched with no run, and holds.
			hold("unknown", "the suite has no id", retry)
			continue
		case slug != githubActionsSlug:
			hold(id, "another App's suite has not completed", retry)
			continue
		}
		if bySuite == nil {
			bySuite = runsBySuite(runs)
		}
		suiteRuns := bySuite[id]
		ids := make([]string, 0, len(suiteRuns))
		unfinished := false
		for _, run := range suiteRuns {
			ids = append(ids, contracts.GithubPRNumber(run["id"]))
			if status, _ := run["status"].(string); status != "completed" {
				unfinished = true
			}
		}
		remember(&judged.runs, id, ids)
		if unfinished {
			hold(id, "a run of the suite has not completed", retry)
			continue
		}
		newest, ok := suiteNewest(raw, suiteRuns)
		if !ok {
			hold(id, "a time of the suite does not parse", retry)
			continue
		}
		if end := newest.Add(actionsSuiteQuiet); now.Before(end) {
			hold(id, "the suite changed within the quiet time", end)
			continue
		}
		if prior, ok := seen[id]; ok && slices.ContainsFunc(ids, func(run string) bool { return !slices.Contains(prior, run) }) {
			hold(id, "GitHub added a run to the suite since the last read", retry)
			continue
		}
		judged.passed = append(judged.passed, passedSuite{id: id, newest: newest})
	}
	judged.readAgain = latest
	if retry.Before(latest) {
		judged.readAgain = retry
	}
	return judged
}

// runsBySuite is runs grouped by the id of the check suite each names (check_suite.id). A run that
// names none is left out.
func runsBySuite(runs []object) map[string][]object {
	bySuite := make(map[string][]object)
	for _, run := range runs {
		suite, _ := run["check_suite"].(object)
		if id := contracts.GithubPRNumber(suite["id"]); id != "" {
			bySuite[id] = append(bySuite[id], run)
		}
	}
	return bySuite
}

// suiteNewest is the newest change of a check suite whose runs have all completed: the latest of
// its updated_at and its runs' completed_at. It answers false where one of them is missing or is
// not RFC 3339.
func suiteNewest(suite object, runs []object) (time.Time, bool) {
	updated, _ := suite["updated_at"].(string)
	newest, err := time.Parse(time.RFC3339, updated)
	if err != nil {
		return time.Time{}, false
	}
	for _, run := range runs {
		completed, _ := run["completed_at"].(string)
		at, err := time.Parse(time.RFC3339, completed)
		if err != nil {
			return time.Time{}, false
		}
		if at.After(newest) {
			newest = at
		}
	}
	return newest, true
}

// jsonCount is a JSON number as a decoded object carries it.
func jsonCount(value any) (float64, bool) {
	switch n := value.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}
