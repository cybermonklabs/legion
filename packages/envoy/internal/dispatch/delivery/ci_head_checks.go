package delivery

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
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

// ci_head_checks.go is the reader of the revisions Envoy's webhook intake publishes of each head's
// CI record (cievidence.RevisionsStream), which writes each into Dispatch's copy (ci_head_copy.go)
// in intake's source order. It pulls from Dispatch's durable on the stream, which provisioning makes
// as the topology table declares it, and makes, changes and deletes no consumer and no stream: a
// durable it cannot bind is logged and bound again a minute later, and a durable lost while it is
// bound is bound again under the name its name function then gives, with no restart. Every process
// of the server runs it, with no lease: two revisions of one head apply one after the other under
// the lock of the head's row (ApplyCIHeadRevision). Each message is decoded by the contract's own
// revision type and ordered by the contract's own order of observations, so Dispatch keeps no copy
// of either. In the same transaction it records the merge window's checks of each open pull
// request whose head a settled revision is (CIRevisions.Apply).

// CIRevisionsDurable is the name of the durable the reader binds, read at each bind: the contract's
// fixed name (cievidence.DispatchDurable), the one the fixed consumer-name mode selects.
func CIRevisionsDurable() string { return cievidence.DispatchDurable }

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
	// takes (bus.RequestTimeout).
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

// CIRevisions is the reader of intake's CI evidence revisions (Run). NewCIRevisions makes one.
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
	// durable gives the name of the durable to bind, read at each bind: CIRevisionsDurable, or a
	// test's selection (BindNamesFrom).
	durable func() string
	// rebindAfter is how long the reader waits after a bind that failed before it binds again:
	// ciRevisionsRebindAfter, or a test process's shorter wait (RebindAfter).
	rebindAfter time.Duration
	// hour is the count of each outcome since the hour's last line.
	hour [ciRevisionOutcomes]atomic.Int64
	// handled, when set, is handed what the reader did with each message once it is done with it.
	// It is nil outside tests.
	handled func(ciRevisionHandled)
}

// NewCIRevisions makes the reader of the revisions on conn, a connection whose inbox prefix is
// natsgrant.DispatchCIRevisionsInbox, writing the copy on pool under renames' canonical repository
// names. It counts each message that is no revision on registry, where it is not nil. A nil c is
// clock.Real(), and a nil logger the default logger.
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
		logger: cmp.Or(logger, slog.Default()), durable: CIRevisionsDurable, rebindAfter: ciRevisionsRebindAfter,
	}
}

// BindNamesFrom makes the reader bind, at each bind, the durable name gives rather than
// CIRevisionsDurable, for a test process whose own lookup moves the selection with no restart
// (DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE, under the test hooks). A nil name leaves
// CIRevisionsDurable in place. A deployment never sets it: it binds the fixed name.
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

// Run reads the revisions until ctx ends, one message at a time, and logs the hour's line
// (runHours). It binds the durable the name function gives with natsgo.Bind, which reads the
// durable and makes none: a bind that fails, an absent durable or one the connection's grant does
// not let it read, is logged at ERROR with the durable's name and made again after the rebind wait
// (ciRevisionsRebindAfter, or RebindAfter's). A pull that fails once bound, a durable deleted among
// the causes, ends that binding, and Run binds again at once under the name the function then
// gives. It returns once ctx has ended and the message in hand is done with.
func (r *CIRevisions) Run(ctx context.Context) {
	hours := make(chan struct{})
	go func() {
		defer close(hours)
		r.runHours(ctx)
	}()
	defer func() { <-hours }()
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
// revision of its head carries that head's whole record. A revision is written in one transaction
// (write), keyed under its repository's canonical name, at its stream time, and acknowledged only
// once it has committed, so a crash before the acknowledgement has NATS deliver it again, and that
// delivery, not newer than the stored revision, writes nothing. A write that failed gives the
// revision back for ciRevisionGiveBackAfter (NakWithDelay), logged with its head and its age at
// WARN, and at ERROR once it is older than ciRevisionLateAfter. A write a shutdown cut short is no
// failure: the revision goes back to the stream at once, for another process. The first revision
// of a head the backfill asked intake for logs ciHeadBackfilledLine.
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

// openHeadsOfStatement lists the open pull requests whose head row names the head $1, $2, the
// copy's key of it (pull_request_heads_repo_head), with no lock, in repository and number order.
const openHeadsOfStatement = `
	select repo, number from pull_request_heads
	where lower(repo) = $1 and head_sha = $2 and state = 'open'
	order by repo, number`

// recordWindowChecks records the merge window's checks of each open pull request whose head is
// head, a head of a repository of the window (WithMergeWindow), in tx, rev's transaction, after the
// revision is applied: it takes the head's window lock (ciHeadWindowLock), lists those pull
// requests (openHeadsOfStatement), and records each one's checks from the copy where its newest
// revision has settled (recordWindowCopy), in repository and number order, keyed by the window's
// spelling of the repository. It does so whether or not the revision was applied, since a revision
// delivered again records what the copy holds, as the first delivery did. Where the window's
// approval check is configured and the view of the copy names a run of its name, it asks the
// window's reconcile for a read of it (askWindowApprovalCheckRead), under a savepoint: an ask that
// fails is logged and rolled back alone, and the checks stay recorded. It writes no head row, event,
// owner or link read, so no lock it takes waits for a head write that holds the window lock.
func (r *CIRevisions) recordWindowChecks(ctx context.Context, tx pgx.Tx, head CIHead) error {
	if !slices.ContainsFunc(r.windowRepos, func(repo string) bool { return strings.EqualFold(repo, head.Repo) }) {
		return nil
	}
	if _, err := tx.Exec(ctx, ciHeadWindowLock, head.Repo, head.HeadSHA); err != nil {
		return fmt.Errorf("take the window lock of the head: %w", err)
	}
	rows, err := tx.Query(ctx, openHeadsOfStatement, head.Repo, head.HeadSHA)
	if err != nil {
		return fmt.Errorf("list the open pull requests of the head: %w", err)
	}
	type pull struct {
		repo   string
		number int
	}
	pulls, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pull, error) {
		var p pull
		err := row.Scan(&p.repo, &p.number)
		return p, err
	})
	if err != nil {
		return fmt.Errorf("list the open pull requests of the head: %w", err)
	}
	for _, p := range pulls {
		i := slices.IndexFunc(r.windowRepos, func(repo string) bool { return strings.EqualFold(repo, p.repo) })
		if i < 0 {
			continue
		}
		repo := r.windowRepos[i]
		recorded, err := recordWindowCopy(ctx, tx, CopiedCIRecords{}, true, nil, repo, p.number, head)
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
			_, err := askWindowApprovalCheckRead(ctx, savepoint, repo, p.number, head.HeadSHA, r.approvalCheck.Name, run)
			return err
		}); err != nil {
			r.logger.Warn("dispatch: CI revisions: ask the merge window's reconcile for a read of the approval check; the complete pass reads it",
				"repo", repo, "number", p.number, "head", head.HeadSHA, "error", err)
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

// done counts outcome in the hour's counts and hands it to handled, where a test set it.
func (r *CIRevisions) done(msg *natsgo.Msg, streamSeq uint64, outcome ciRevisionOutcome) {
	r.hour[outcome].Add(1)
	if r.handled != nil {
		r.handled(ciRevisionHandled{subject: msg.Subject, streamSeq: streamSeq, outcome: outcome})
	}
}

// runHours logs one line ciRevisionsHourLine at the end of each hour on the reader's clock, from
// the moment it started, with that hour's count of each outcome, every outcome named, zeros
// included, at INFO, since the line is a record and no fault. The hours tick on a clock.Ticker, so
// the next hour's end is armed once the line of the hour before it is logged. When ctx ends it logs
// the part of the hour since its last line where that part counted any message, so a stop loses no
// count.
func (r *CIRevisions) runHours(ctx context.Context) {
	ticks := clock.NewTicker(r.clock, time.Hour, false)
	defer ticks.Stop()
	from := r.clock.Now()
	for {
		select {
		case <-ctx.Done():
			r.logHour(from, r.clock.Now(), false)
			return
		case to := <-ticks.C():
			ticks.Took()
			r.logHour(from, to, true)
			from = to
			ticks.Next()
		}
	}
}

// logHour logs the line of the counts from from to to, and takes them away, so the next line counts
// from zero. It logs nothing where every count is zero, unless always.
func (r *CIRevisions) logHour(from, to time.Time, always bool) {
	attrs := make([]slog.Attr, 0, 2+len(r.hour))
	attrs = append(attrs, slog.Time("from", from), slog.Time("to", to))
	counted := false
	for outcome := range r.hour {
		count := r.hour[outcome].Swap(0)
		counted = counted || count != 0
		attrs = append(attrs, slog.Int64(ciRevisionOutcomeNames[outcome], count))
	}
	if counted || always {
		r.logger.LogAttrs(context.Background(), slog.LevelInfo, ciRevisionsHourLine, attrs...)
	}
}

// ciHeadRevisionOf is rev as the copy stores it: its head keyed under its repository's canonical
// name (CIHeadOf), its number and flags, at, its stream time, as the time of the head's newest
// revision, and each check run and status of its record.
func ciHeadRevisionOf(renames refs.Renames, rev cievidence.Revision, at time.Time) CIHeadRevision {
	head := rev.Head()
	checks := make([]CopiedCheck, len(rev.Record.CheckRuns))
	for i, run := range rev.Record.CheckRuns {
		checks[i] = CopiedCheck{
			AppID: run.AppID, CheckRunID: run.ID, AppSlug: run.AppSlug, CheckSuiteID: run.CheckSuiteID,
			WorkflowEvent: run.WorkflowEvent, Name: run.Name, Status: string(run.Status), Conclusion: string(run.Conclusion),
			StartedAt: run.StartedAt, CompletedAt: run.CompletedAt, URL: run.URL, OutputTitle: run.Output.Title,
			OutputSummary: run.Output.Summary, Unresolved: run.Unresolved, Seq: run.Seq, Read: run.Read,
		}
	}
	statuses := make([]CopiedStatus, len(rev.Record.Statuses))
	for i, status := range rev.Record.Statuses {
		statuses[i] = CopiedStatus{
			Context: status.Context, State: string(status.State), TargetURL: status.TargetURL, Description: status.Description,
			CreatedAt: status.CreatedAt, StatusID: status.ID, CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID,
		}
	}
	return CIHeadRevision{
		Head: CIHeadOf(renames.Canonical(head.Owner+"/"+head.Repo), head.SHA), Revision: int64(rev.Seq),
		Settled: rev.Settled, Complete: rev.Complete, RevisionAt: at, Checks: checks, Statuses: statuses,
	}
}

// ciCheckByContract is the copy's decision of a check run by the contract's order
// (cievidence.CompareRun of the stored observation and the incoming one): a newer observation is
// written as it comes, with its own unresolved state; an equal one is written only where it is a
// read answer, whose other fields and read point the record takes, and the stored row stays
// otherwise; an older one leaves the stored row; and two that neither settles keep the stored
// observation, made unresolved, so the results read derives no pass from it.
func ciCheckByContract(stored, incoming CopiedCheck) (CopiedCheck, bool) {
	switch cievidence.CompareRun(ciRunOfCopy(stored), ciRunOfCopy(incoming)) {
	case cievidence.Newer:
		return incoming, true
	case cievidence.Equal:
		return incoming, incoming.Read != nil
	case cievidence.Unresolved:
		unresolved := !stored.Unresolved
		stored.Unresolved = true
		return stored, unresolved
	default:
		return stored, false
	}
}

// ciStatusByContract is the copy's decision of a status context by the contract's order
// (cievidence.CompareStatus): a newer status is written, and every other leaves the stored one.
func ciStatusByContract(stored, incoming CopiedStatus) (CopiedStatus, bool) {
	return incoming, cievidence.CompareStatus(ciStatusOfCopy(stored), ciStatusOfCopy(incoming)) == cievidence.Newer
}

// ciRunOfCopy is check, a run as the copy holds it, as the contract's order reads a run.
func ciRunOfCopy(check CopiedCheck) cievidence.CheckRun {
	return cievidence.CheckRun{
		ID: check.CheckRunID, AppID: check.AppID, AppSlug: check.AppSlug, Name: check.Name,
		Status: cievidence.RunStatus(check.Status), Conclusion: cievidence.Conclusion(check.Conclusion),
		StartedAt: check.StartedAt, CompletedAt: check.CompletedAt, URL: check.URL, CheckSuiteID: check.CheckSuiteID,
		WorkflowEvent: check.WorkflowEvent, Output: cievidence.Output{Title: check.OutputTitle, Summary: check.OutputSummary},
		Unresolved: check.Unresolved, Read: check.Read, Seq: check.Seq,
	}
}

// ciStatusOfCopy is status, a commit status as the copy holds it, as the contract's order reads one.
func ciStatusOfCopy(status CopiedStatus) cievidence.Status {
	return cievidence.Status{
		ID: status.StatusID, Context: status.Context, State: cievidence.StatusState(status.State), CreatedAt: status.CreatedAt,
		TargetURL: status.TargetURL, Description: status.Description, CreatorLogin: status.CreatorLogin, CreatorID: status.CreatorID,
	}
}
