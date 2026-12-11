package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// ciRevisionsDurableName is the name of the durable the reader binds, read at each bind: the
// contract's fixed name (cievidence.DispatchDurable), the one the fixed consumer-name mode selects.
func ciRevisionsDurableName() string { return cievidence.DispatchDurable }

// The reader's waits.
const (
	// ciRevisionsRebindAfter is how long the reader waits after a bind that failed before it binds
	// again: an absent durable is provisioning's to make, and a minute bounds the lines it logs to
	// 60 an hour while it waits.
	ciRevisionsRebindAfter = time.Minute
	// ciRevisionsFetchWait is how long one pull waits on the durable for a message before the
	// reader asks again.
	ciRevisionsFetchWait = 30 * time.Second
	// ciRevisionsRequestWait bounds each JetStream API request of the reader, its bind's read of
	// the durable among them: the ten seconds every production JetStream request of the module
	// takes (internal/bus's RequestTimeout, which Dispatch may not import: it reaches Envoy only
	// through Envoy's public packages).
	ciRevisionsRequestWait = 10 * time.Second
	// ciRevisionInProgressEvery is how often the reader tells NATS that a revision whose write waits
	// on the database is still in hand (InProgress): half the acknowledgement wait the durable
	// declares, two minutes, so NATS delivers no revision again while its write runs.
	ciRevisionInProgressEvery = time.Minute
	// ciRevisionGiveBackAfter is how long a revision whose write failed waits on the stream before
	// NATS delivers it again (NakWithDelay), until its transaction commits.
	ciRevisionGiveBackAfter = time.Minute
	// ciRevisionLateAfter is the age of a revision, from its stream time, past which a failed write
	// of it logs at ERROR rather than WARN.
	ciRevisionLateAfter = time.Hour
)

// The reader's lines. ciRevisionsHourLine and ciHeadBackfilledLine are the production check's
// record, which no Legion identity can read from the stream itself.
const (
	ciRevisionsBoundLine   = "dispatch: CI revisions: the reader bound its durable"
	ciRevisionsUnboundLine = "dispatch: CI revisions: the reader cannot bind its durable; it makes none, and binds again in a minute"
	ciRevisionsLostLine    = "dispatch: CI revisions: the reader lost its pull on its durable, and binds again under the name it reads now"
	ciNotARevisionLine     = "dispatch: CI revisions: a message on the durable is no revision; it is acknowledged and writes nothing"
	ciRevisionFailedLine   = "dispatch: CI revisions: a revision could not be written; it goes back to the stream for a minute"
	ciRevisionsHourLine    = "ci_revisions_hour"
	ciHeadBackfilledLine   = "ci_head_backfilled"
)

// ciNotARevisionMetric counts each message on the durable that is no revision.
const ciNotARevisionMetric = "envoy_dispatch_ci_not_a_revision_total"

// ciRevisionOutcome is what the reader did with one message.
type ciRevisionOutcome int

const (
	// ciRevisionApplied: a revision newer than the head's stored one, written.
	ciRevisionApplied ciRevisionOutcome = iota
	// ciRevisionNotNewer: a revision at or below the head's stored one, which wrote nothing.
	ciRevisionNotNewer
	// ciNotARevision: a message the contract's revision type refuses (cievidence.DecodeRevision).
	ciNotARevision
	// ciRevisionFailed: a revision whose write failed, given back to the stream.
	ciRevisionFailed
	ciRevisionOutcomes
)

// ciRevisionOutcomeNames is each outcome as the hour's line names its count.
var ciRevisionOutcomeNames = [ciRevisionOutcomes]string{"applied", "not_newer", "not_revisions", "failed"}

// ciRevisionHandled is what the reader did with the message on subject at streamSeq, as a test
// reads it (CIRevisions.handled).
type ciRevisionHandled struct {
	subject   string
	streamSeq uint64
	outcome   ciRevisionOutcome
}

// CIRevisions reads intake's CI evidence revisions from ENVOY_CI_REVISIONS into ci_heads,
// ci_head_checks, ci_head_statuses and ci_head_suites (Run). Every server process with NATS runs
// one, with no lease: two revisions of one head apply one after the other under the lock of the
// head's row (ApplyCIHeadRevision). It binds dispatch-ci-revisions (cievidence.DispatchDurable), making,
// changing and deleting no consumer and no stream; provisioning makes the durable.
type CIRevisions struct {
	// conn is the connection the reader binds and pulls on, whose inbox prefix is under
	// natsgrant.ReplyRoot (natsgrant.DispatchCIRevisionsInbox): its caller's, which closes it once
	// Run has returned.
	conn    *natsgo.Conn
	pool    *store.Pool
	renames refs.Renames
	// windowRepos is the merge window's repositories, as DISPATCH_MERGE_WINDOW_REPOS spells them,
	// which key the window's rows, and approvalCheck the window's approval check, Name "" for none
	// (WithMergeWindow): a revision of a head of one of them records the window's checks of each
	// open pull request whose head it is (recordWindowChecks). None by default.
	windowRepos   []string
	approvalCheck mergewindow.ApprovalCheck
	// notARevision counts each message that is no revision (ciNotARevisionMetric), nil, which
	// counts nothing, where the registry is nil.
	notARevision *metrics.Counter
	// clock is what the hour's line ticks on, the waits before a bind and between two InProgress
	// run on, and the age of a revision and the time since an ask are read from: the real clock in
	// production, never the server's clock in a test, whose fake other tests count timers on.
	clock  clock.Clock
	logger *slog.Logger
	// durable gives the name of the durable to bind, read at each bind: ciRevisionsDurableName, or
	// a test's selection (BindNamesFrom).
	durable func() string
	// rebindAfter is how long the reader waits after a bind that failed before it binds again:
	// ciRevisionsRebindAfter, or a test process's shorter wait (RebindAfter).
	rebindAfter time.Duration
	// hour is the count of each outcome since the hour's last line, ciRevisionsHourLine, which Run
	// logs on the reader's clock.
	hour *CIHourCounts
	// handled, when set, is handed what the reader did with each message once it is done with it.
	// It is nil outside tests.
	handled func(ciRevisionHandled)
}

// NewCIRevisions makes the reader on conn, its own connection as Dispatch's NATS user, whose inbox
// prefix is _INBOX_envoy._dispatch_ci_revisions (natsgrant.DispatchCIRevisionsInbox, under
// natsgrant.ReplyRoot); the publisher and intakes use nats.go's _INBOX. prefix. Dispatch's grant
// permits the durable's info, pull and acknowledgements and subscribes the reader's prefix.
// It permits no consumer create, update or delete on ENVOY_CI_REVISIONS, no stream call and no
// stored-message or direct get of that stream (natsgrant.Dispatch).
//
// The server also gives conn to CIHeadReads, Dispatch's one sender of intake's read request.
// It puts the contract's request at the head's key (cievidence.AskKey, kvask.Ask) in envoy_ci_state.
// The first ask opens the bucket's handle, never creates the bucket; an already-waiting request
// is no failure. natsgrant.ReadRequestCalls names the permitted calls: the bucket's stream info,
// a put of a ci.ask. key, and a direct get of that key when the put finds it written, to tell a
// waiting request from one intake answered and deleted.
//
// The reader writes the copy on pool under renames' canonical repository names. It counts each
// message that is no revision on registry, where it is not nil. A nil c is clock.Real(), and a
// nil logger the default logger.
func NewCIRevisions(conn *natsgo.Conn, pool *store.Pool, renames refs.Renames, registry *metrics.Registry, c clock.Clock, logger *slog.Logger) *CIRevisions {
	if c == nil {
		c = clock.Real()
	}
	var notARevision *metrics.Counter
	if registry != nil {
		notARevision = registry.NewCounter(ciNotARevisionMetric,
			"Messages on Dispatch's durable of intake's CI evidence revisions that are no revision, acknowledged with nothing written")
	}
	return &CIRevisions{
		conn: conn, pool: pool, renames: renames, notARevision: notARevision, clock: c,
		logger: cmp.Or(logger, slog.Default()), durable: ciRevisionsDurableName, rebindAfter: ciRevisionsRebindAfter,
		hour: NewCIHourCounts(ciRevisionsHourLine, ciRevisionOutcomeNames[:]),
	}
}

// BindNamesFrom makes the reader bind, at each bind, the durable name gives rather than
// ciRevisionsDurableName, for a test process whose own lookup moves the selection with no restart
// (DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE, under the test hooks). A nil name leaves
// ciRevisionsDurableName in place. A deployment never sets it: it binds the fixed name.
func (r *CIRevisions) BindNamesFrom(name func() string) *CIRevisions {
	if name != nil {
		r.durable = name
	}
	return r
}

// RebindAfter makes the reader wait d after a bind that failed, rather than
// ciRevisionsRebindAfter, for an end-to-end test whose window is seconds rather than minutes
// (DISPATCH_TEST_CI_REVISIONS_REBIND_AFTER, under the test hooks). A non-positive d leaves the
// minute in place. A deployment never sets it: the minute bounds the lines a reader logs while its
// durable is absent.
func (r *CIRevisions) RebindAfter(d time.Duration) *CIRevisions {
	if d > 0 {
		r.rebindAfter = d
	}
	return r
}

// WithMergeWindow has the reader record the merge window's checks of repos, the window's
// repositories as DISPATCH_MERGE_WINDOW_REPOS spells them, from each settled revision it applies,
// and ask the window's reconcile for a read of check, the window's approval check (Name "" for
// none), where a revision names a run of it (recordWindowChecks). It answers r.
func (r *CIRevisions) WithMergeWindow(repos []string, check mergewindow.ApprovalCheck) *CIRevisions {
	r.windowRepos, r.approvalCheck = slices.Clone(repos), check
	return r
}

// Run reads the revisions until ctx ends, one message at a time, and logs ci_revisions_hour at
// INFO at the end of each hour on the reader's clock (CIHourCounts.Run). Its counts are applied,
// not_newer, not_revisions and failed (ciRevisionOutcomeNames).
// It binds the durable the name function gives with natsgo.Bind, which reads the durable and
// makes none: a bind that fails, an absent durable or one the connection's grant refuses, is
// logged at ERROR with the durable's name and tried again after a minute (ciRevisionsRebindAfter,
// or RebindAfter's test wait). The server keeps serving. A pull that fails once bound, a durable
// deleted among the causes, ends that binding, and Run binds again at once under the name the
// function then gives, without a restart.
// The server ends ctx with the intakes at the signal and joins Run before closing the database
// pool. Run returns once the message in hand is done with. It joins the hour loop and logs the
// remainder since the last hour line only after its reads return, including the message in hand
// at shutdown; a remainder with no outcome stays silent (CIHourCounts.LogTheRest).
func (r *CIRevisions) Run(ctx context.Context) {
	hourDone := make(chan struct{})
	go func() {
		defer close(hourDone)
		r.hour.Run(ctx, r.clock, func() *slog.Logger { return r.logger })
	}()
	defer func() {
		<-hourDone
		r.hour.LogTheRest()
	}()
	js, err := r.conn.JetStream(natsgo.MaxWait(ciRevisionsRequestWait))
	if err != nil {
		r.logger.Error("dispatch: CI revisions: open JetStream on the reader's connection; the reader reads nothing", "error", err)
		return
	}
	for ctx.Err() == nil {
		name := r.durable()
		sub, err := js.PullSubscribe(cievidence.RevisionsSubjects, name, natsgo.Bind(cievidence.RevisionsStream, name))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			r.logger.Error(ciRevisionsUnboundLine, "stream", cievidence.RevisionsStream, "durable", name, "error", err)
			if r.clock.Sleep(ctx, r.rebindAfter) != nil {
				return
			}
			continue
		}
		r.logger.Info(ciRevisionsBoundLine, "stream", cievidence.RevisionsStream, "durable", name)
		err = r.pull(ctx, sub)
		_ = sub.Unsubscribe()
		if ctx.Err() != nil {
			return
		}
		r.logger.Warn(ciRevisionsLostLine, "stream", cievidence.RevisionsStream, "durable", name, "error", err)
	}
}

// pull fetches one message at a time from sub and handles it, until ctx ends or a fetch fails
// otherwise than by finding no message within ciRevisionsFetchWait, and answers that failure.
func (r *CIRevisions) pull(ctx context.Context, sub *natsgo.Subscription) error {
	for {
		fetching, cancel := context.WithTimeout(ctx, ciRevisionsFetchWait)
		msgs, err := sub.Fetch(1, natsgo.Context(fetching))
		cancel()
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, natsgo.ErrTimeout), errors.Is(err, context.DeadlineExceeded):
			continue
		case err != nil:
			return err
		}
		for _, msg := range msgs {
			r.handle(ctx, msg)
		}
	}
}

// handle takes one message. A message that is no revision, one the contract's revision type
// refuses (cievidence.DecodeRevision, whose rules refuse a head GitHub cannot name too), writes
// nothing: it is acknowledged, counted (ciNotARevisionMetric, and the hour's line) and logged at
// ERROR with its subject and stream sequence, so it holds back no revision after it, and the next
// revision of its head carries that head's whole record. A revision at or below the head's stored
// revision writes nothing. A newer revision is written in one transaction (write), keyed under
// its repository's canonical name, at its stream time. Each check run and status is ordered
// against the stored one by cievidence.CompareRun and cievidence.CompareStatus. The revision is
// acknowledged only after commit. A revision committed before a crash writes nothing on redelivery.
// While a write waits, keepInHand sends InProgress each minute (ciRevisionInProgressEvery).
// A failed write gives the revision back for a minute (ciRevisionGiveBackAfter, NakWithDelay),
// logged with its head and age at WARN, or ERROR once older than an hour (ciRevisionLateAfter).
// A write a shutdown cut short is no failure: the revision goes back to the stream at once.
// The first revision of a head the backfill asked intake for logs ci_head_backfilled at INFO with
// repo, head, revision, complete and since_ask, the elapsed time since the pre-recorded ask.
func (r *CIRevisions) handle(ctx context.Context, msg *natsgo.Msg) {
	var streamSeq uint64
	var streamAt time.Time
	if meta, err := msg.Metadata(); err == nil {
		streamSeq, streamAt = meta.Sequence.Stream, meta.Timestamp
	}
	rev, err := cievidence.DecodeRevision(msg.Subject, msg.Data)
	if err != nil {
		r.notARevision.Inc()
		r.logger.Error(ciNotARevisionLine, "subject", msg.Subject, "stream_seq", streamSeq, "error", err)
		r.ack(msg, streamSeq)
		r.done(msg, streamSeq, ciNotARevision)
		return
	}
	copied := ciHeadRevisionOf(r.renames, rev, streamAt)
	applied, err := r.write(ctx, msg, copied)
	if err != nil {
		if ctx.Err() != nil {
			if err := msg.Nak(); err != nil {
				r.logger.Warn("dispatch: CI revisions: give a revision back at shutdown; NATS delivers it again after the durable's acknowledgement wait",
					"subject", msg.Subject, "stream_seq", streamSeq, "error", err)
			}
			return
		}
		age := r.clock.Now().Sub(streamAt)
		level := slog.LevelWarn
		if age > ciRevisionLateAfter {
			level = slog.LevelError
		}
		r.logger.Log(ctx, level, ciRevisionFailedLine, "repo", copied.Head.Repo, "head", copied.Head.HeadSHA,
			"revision", rev.Seq, "stream_seq", streamSeq, "age", age, "error", err)
		if err := msg.NakWithDelay(ciRevisionGiveBackAfter); err != nil {
			r.logger.Warn("dispatch: CI revisions: give a revision back; NATS delivers it again after the durable's acknowledgement wait",
				"subject", msg.Subject, "stream_seq", streamSeq, "error", err)
		}
		r.done(msg, streamSeq, ciRevisionFailed)
		return
	}
	r.ack(msg, streamSeq)
	if !applied.Applied {
		r.done(msg, streamSeq, ciRevisionNotNewer)
		return
	}
	if applied.First && applied.AskedAt != nil {
		r.logger.Info(ciHeadBackfilledLine, "repo", copied.Head.Repo, "head", copied.Head.HeadSHA, "revision", rev.Seq,
			"complete", rev.Complete, "since_ask", r.clock.Now().Sub(*applied.AskedAt))
	}
	r.done(msg, streamSeq, ciRevisionApplied)
}

// write applies rev (Apply). While it runs it tells NATS each ciRevisionInProgressEvery that msg is
// still in hand (keepInHand).
func (r *CIRevisions) write(ctx context.Context, msg *natsgo.Msg, rev CIHeadRevision) (CIHeadApplied, error) {
	stop := r.keepInHand(msg)
	defer stop()
	return r.Apply(ctx, rev)
}

// Apply writes rev in one transaction of its own at READ COMMITTED: it applies rev to the copy
// (ApplyCIHeadRevision, with the contract's order), records the merge window's checks of each open
// pull request whose head is rev's head (recordWindowChecks), and commits. A failure of either
// writes nothing, so the revision is delivered again and applies again.
func (r *CIRevisions) Apply(ctx context.Context, rev CIHeadRevision) (CIHeadApplied, error) {
	tx, err := r.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return CIHeadApplied{}, fmt.Errorf("begin revision %d of CI head %s@%s: %w", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	applied, err := ApplyCIHeadRevision(ctx, tx, rev, ciCheckByContract, ciStatusByContract)
	if err != nil {
		return CIHeadApplied{}, err
	}
	if err := r.recordWindowChecks(ctx, tx, rev.Head); err != nil {
		return CIHeadApplied{}, fmt.Errorf("record the merge window's checks at revision %d of CI head %s@%s: %w", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return CIHeadApplied{}, fmt.Errorf("commit revision %d of CI head %s@%s: %w", rev.Revision, rev.Head.Repo, rev.Head.HeadSHA, err)
	}
	return applied, nil
}

// ciHeadWindowLock is the transaction advisory lock that orders a head's two arrivals at the merge
// window, a revision of the head stored in the copy (CIRevisions.recordWindowChecks) and a pull
// request's head row naming the head (UpsertPullRequestHead): each takes it, as a statement of its
// own, before it reads anything of the other, and holds it to its commit, so whichever takes it
// second reads what the first committed, and the window's checks are recorded whichever comes
// second. $1 is the head's repository, lower-cased here as the copy keys it (CIHeadOf), and $2 its
// commit.
const ciHeadWindowLock = `select pg_advisory_xact_lock(hashtextextended('ci-head-window:' || lower($1) || '@' || $2, 0))`

// openHeadsOfStatement lists the numbers of the open pull requests whose head row names the head
// $1, $2, the copy's key of it (pull_request_heads_repo_head), with no lock, in repository and
// number order.
const openHeadsOfStatement = `
	select number from pull_request_heads
	where lower(repo) = $1 and head_sha = $2 and state = 'open'
	order by repo, number`

// recordWindowChecks records the merge window's checks of each open pull request whose head is
// head, a head of a repository of the window (WithMergeWindow), in tx, rev's transaction, after the
// revision is applied: it takes the head's window lock (ciHeadWindowLock), lists those pull
// requests (openHeadsOfStatement), and records each one's checks from the copy where its newest
// revision has settled (recordArrivedWindowCopy), in repository and number order, keyed by the
// window's spelling of the repository. It does so whether or not the revision was applied, since a
// revision delivered again records what the copy holds, as the first delivery did. Where the window's
// approval check is configured and the view of the copy names a run of its name, it asks the
// window's reconcile for a read of it (askWindowApprovalCheckRead), under a savepoint: an ask that
// fails is logged and rolled back alone, and the checks stay recorded. It writes no head row, event,
// owner or link read, so no lock it takes waits for a head write that holds the window lock.
func (r *CIRevisions) recordWindowChecks(ctx context.Context, tx pgx.Tx, head CIHead) error {
	// Each open pull request of the head is in head.Repo, compared without case
	// (openHeadsOfStatement), so the window's spelling of that repository is every one's.
	window := slices.IndexFunc(r.windowRepos, func(repo string) bool { return strings.EqualFold(repo, head.Repo) })
	if window < 0 {
		return nil
	}
	repo := r.windowRepos[window]
	if _, err := tx.Exec(ctx, ciHeadWindowLock, head.Repo, head.HeadSHA); err != nil {
		return fmt.Errorf("take the window lock of the head: %w", err)
	}
	rows, err := tx.Query(ctx, openHeadsOfStatement, head.Repo, head.HeadSHA)
	if err != nil {
		return fmt.Errorf("list the open pull requests of the head: %w", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		return fmt.Errorf("list the open pull requests of the head: %w", err)
	}
	for _, number := range numbers {
		recorded, err := recordArrivedWindowCopy(ctx, tx, repo, number, head)
		if err != nil {
			return err
		}
		if recorded == nil || r.approvalCheck.Name == "" {
			continue
		}
		run, named := recorded.runOf(r.approvalCheck.Name)
		if !named {
			continue
		}
		if err := inSavepoint(ctx, tx, func(savepoint pgx.Tx) error {
			return askWindowApprovalCheckRead(ctx, savepoint, repo, number, head.HeadSHA, r.approvalCheck.Name, run)
		}); err != nil {
			r.logger.Warn("dispatch: CI revisions: ask the merge window's reconcile for a read of the approval check; the complete pass reads it",
				"repo", repo, "number", number, "head", head.HeadSHA, "error", err)
		}
	}
	return nil
}

// keepInHand tells NATS each ciRevisionInProgressEvery on the reader's clock that msg is still in
// hand (InProgress), which restarts the durable's acknowledgement wait, until the stop it answers
// runs. The stop returns once no InProgress can follow it, so none follows the acknowledgement.
func (r *CIRevisions) keepInHand(msg *natsgo.Msg) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	timer := r.clock.NewTimer(ciRevisionInProgressEvery)
	go func() {
		defer close(stopped)
		defer timer.Stop()
		for {
			select {
			case <-done:
				return
			case <-timer.C():
				if err := msg.InProgress(); err != nil {
					r.logger.Warn("dispatch: CI revisions: tell NATS a revision is still in hand", "subject", msg.Subject, "error", err)
				}
				timer.Reset(ciRevisionInProgressEvery)
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// ack acknowledges msg. An acknowledgement that fails is logged at WARN: NATS delivers the message
// again after the durable's acknowledgement wait, and that delivery writes nothing new.
func (r *CIRevisions) ack(msg *natsgo.Msg, streamSeq uint64) {
	if err := msg.Ack(); err != nil {
		r.logger.Warn("dispatch: CI revisions: acknowledge a message; NATS delivers it again after the durable's acknowledgement wait, and it writes nothing new",
			"subject", msg.Subject, "stream_seq", streamSeq, "error", err)
	}
}

func (r *CIRevisions) done(msg *natsgo.Msg, streamSeq uint64, outcome ciRevisionOutcome) {
	r.hour.Add(int(outcome), 1)
	if r.handled != nil {
		r.handled(ciRevisionHandled{subject: msg.Subject, streamSeq: streamSeq, outcome: outcome})
	}
}

// ciHeadRevisionOf is rev as the copy stores it: its head keyed under its repository's canonical
// name (CIHeadOf), its number and flags, at, its stream time, as the time of the head's newest
// revision, and each check run, status and suite of its record as the contract holds it.
func ciHeadRevisionOf(renames refs.Renames, rev cievidence.Revision, at time.Time) CIHeadRevision {
	head := rev.Head()
	checks := make([]CopiedCheck, len(rev.Record.CheckRuns))
	for i, run := range rev.Record.CheckRuns {
		checks[i] = CopiedCheck{CheckRun: run}
	}
	statuses := make([]CopiedStatus, len(rev.Record.Statuses))
	for i, status := range rev.Record.Statuses {
		statuses[i] = CopiedStatus{Status: status}
	}
	return CIHeadRevision{
		Head: CIHeadOf(renames.Canonical(head.Owner+"/"+head.Repo), head.SHA), Revision: int64(rev.Seq),
		Settled: rev.Settled, Complete: rev.Complete, RevisionAt: at, Checks: checks, Statuses: statuses,
		CheckSuites: rev.Record.CheckSuites,
	}
}

// ciCheckByContract applies the contract's observation order (cievidence.CompareRun) to the copy.
// A newer observation is written with its own unresolved state.
// An equal one is written for a read answer, a changed source sequence, or a newly unresolved run.
// The incoming source sequence is copied in either direction for later read boundaries.
// An equal ordinary observation cannot clear stored unresolved state.
// An older observation leaves the stored row.
// Two observations that neither settles keep the stored observation, marked unresolved, so the
// results read derives no pass from it.
func ciCheckByContract(stored, incoming CopiedCheck) (CopiedCheck, bool) {
	switch cievidence.CompareRun(stored.CheckRun, incoming.CheckRun) {
	case cievidence.Newer:
		return incoming, true
	case cievidence.Equal:
		write := incoming.Read != nil || incoming.Seq != stored.Seq || incoming.Unresolved && !stored.Unresolved
		if incoming.Read == nil {
			incoming.Unresolved = incoming.Unresolved || stored.Unresolved
		}
		return incoming, write
	case cievidence.Unresolved:
		unresolved := !stored.Unresolved
		stored.Unresolved = true
		return stored, unresolved
	default:
		return stored, false
	}
}

func ciStatusByContract(stored, incoming CopiedStatus) (CopiedStatus, bool) {
	return incoming, cievidence.CompareStatus(stored.Status, incoming.Status) == cievidence.Newer
}
