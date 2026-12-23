package delivery

// The CI record watch: the marks of the check states that the listener's CI record owes the
// issues holding a pull request. The record has no table, so no trigger marks for its writes, and
// they mark through two paths. A settlement of a pull request's checks (pr.<n>.checks) marks in
// the intake (handleChecksEnvelope). The writes that bring no settlement -- a job still running
// beside one that ended, a suite that holds, an overflow, a verification the listener gave up --
// mark here, from a watch of the record's keys in the CI bucket; and with no GitHub App key, where
// no intake runs and so no settlement is read, every write that can change a state marks here
// (markAll).

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/kvwatch"
)

// ciRecordWatchHoldName is the hold a process with no GitHub App key runs the CI record watch
// under (watchOnlyRecords), so that of every such process one watches at a time. It is not the
// delivery durable's hold (intakeHoldName): a process that only watches must never keep a process
// with the App key from delivering pull requests, and a process that delivers runs its own watch
// under the durable's hold (heldRecordWatch).
const ciRecordWatchHoldName = "dispatch-ci-record-watch"

// recordWatchKeys is the watch's filter: the record keys of the CI bucket, four tokens each
// (cistore.Key: owner, repository, pr<number>, commit), which leaves out the five-token read and
// verify request keys the listener writes beside them.
const recordWatchKeys = "*.*.*.*"

// The waits between two tries of the watch to attach (recordWatch.run): the first after a try
// that failed, doubled after each one after it, up to the last. A bucket the listener has not
// made yet is the usual reason, and the listener makes it at its start.
const (
	recordWatchFirstRetry = time.Second
	recordWatchLastRetry  = 30 * time.Second
)

// recordWatch is the watch of the CI record's keys (recordWatchKeys) in envoy_ci_state, on the
// connection of a bus client, that marks the issues holding a pull request whose record a write
// changed (recordOwesMark) and keeps when the head's record expires (ci_record_expires_at, which
// the CI reconcile reads). It writes nothing to the bucket and reads no record for the settler: it
// is a push subscription, so the settler polls nothing and gains no writer of CI evidence.
type recordWatch struct {
	nats *bus.Client
	pool *store.Pool
	// markAll says no intake reads the settlements of this process (no GitHub App key), so the
	// watch marks a settlement-ready write too (recordOwesMark).
	markAll bool
	// tuning is the intake's: its logger and the test's hook at each attach.
	tuning *intakeTuning
}

// run attaches the watch, and attaches it again each time it ends, until ctx ends. A try that
// cannot attach -- the client is not connected, the bucket does not exist yet, a read the server
// does not answer -- is tried again after recordWatchFirstRetry, doubled after each one up to
// recordWatchLastRetry, or at once when the client's connection changes. A watch that ends -- its
// subscription ended, or the client replaced its connection -- is attached again at once. Each
// line of a try that failed is logged once while the failure stays the same.
func (w *recordWatch) run(ctx context.Context) {
	backoff := duty.Backoff{First: recordWatchFirstRetry, Max: recordWatchLastRetry}
	wait := backoff.Next()
	failing := ""
	for {
		// Taken before the connection is read (watch), so a change between the read and the
		// wait still wakes the wait.
		changed := w.nats.ConnectionChanged()
		err := w.watch(ctx, changed)
		if ctx.Err() != nil {
			return
		}
		if err == nil {
			backoff.Reset()
			wait, failing = backoff.Next(), ""
			continue
		}
		if message := err.Error(); message != failing {
			failing = message
			w.tuning.log.Info("dispatch delivery: the CI record watch is not attached; it tries again", "retry_in", wait, "error", err)
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-changed:
		case <-timer.C:
		}
		timer.Stop()
		wait = backoff.Next()
	}
}

// errRecordWatchNotConnected is a try of the watch while the client has no connection to watch on.
var errRecordWatchNotConnected = errors.New("the NATS client is not connected")

// watch attaches the watch on the client's connection and follows it until it ends: it opens the
// bucket (bus.OpenKeyValue, which creates nothing), reads its age limit, starts the watch FIRST and
// marks every issue with an open head SECOND (markOpenHeadsOwed), so a write that landed while no
// watch ran -- before the bucket was made, while the connection was replaced, before this process
// held the hold -- is marked, and one after the watch started is delivered to it. It then applies
// each put the watch delivers (apply) until ctx ends, the watch's updates end, or the client's
// connection is no longer the one the watch runs on, and answers nil then, for run to attach again.
// It answers the error of a step that failed, and of a write that failed, after which run attaches
// again and marks again what the failed write did not. changed is the client's connection event
// channel taken before the connection was read.
func (w *recordWatch) watch(ctx context.Context, changed <-chan struct{}) error {
	conn := w.nats.Connection()
	if conn == nil || !conn.IsConnected() {
		return errRecordWatchNotConnected
	}
	opening, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	kv, err := bus.OpenKeyValue(opening, conn, w.nats.JS(), bus.CIStateBucket)
	cancel()
	if err != nil {
		return fmt.Errorf("open the CI bucket %s: %w", bus.CIStateBucket, err)
	}
	state, err := kv.ReadStreamState(ctx)
	if err != nil {
		return fmt.Errorf("read the age limit of the CI bucket: %w", err)
	}
	// The watch carries no deadline, as a watch that follows the bucket must (bus.KeyValue.WatchKeys),
	// and ends with ctx, cancelled once it is stopped.
	watching, stop := context.WithCancel(ctx)
	defer stop()
	watcher, err := kv.WatchKeys(watching, recordWatchKeys, jetstream.UpdatesOnly(), jetstream.IgnoreDeletes())
	if err != nil {
		return fmt.Errorf("watch the CI records: %w", err)
	}
	defer func() {
		_ = watcher.Stop()
		go bus.DrainWatcher(watcher)
	}()
	if hook := w.tuning.recordWatchAttached.Load(); hook != nil {
		(*hook)()
	}
	if err := markOpenHeadsOwed(ctx, w.pool); err != nil {
		return err
	}
	w.tuning.log.Info("dispatch delivery: the CI record watch attached and marked every issue with an open head", "mark_all", w.markAll)
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-changed:
			changed = w.nats.ConnectionChanged()
			if w.nats.Connection() != conn {
				return nil
			}
		case entry, open := <-watcher.Updates():
			if !open {
				return nil
			}
			if entry == nil {
				continue
			}
			if err := w.apply(ctx, entry, state.MaxAge); err != nil {
				return err
			}
		}
	}
}

// recordWatchWrite is the one statement of a put of a record: it keeps when the record of the
// head expires on the pull request's open row under every case spelling of its repository
// (ci_record_expires_at, moved later only, as the CI reconcile and the settler move it, and
// written only where it moves), and, where $5 says the write owes a mark, marks the issues that
// hold the open pull request (recordedPullRequestOwed). $1 is the repository as the record
// names it, $2 the pull request's number, $3 the head, $4 the expiry and $5 the mark. A parent's
// pull request read through $1 (read_via) is marked and keeps no deadline here: the CI reconcile
// gives its head up, so no pass of it reads one, and the settler stores the record's expiry on
// the row by the row's own key (api's recordCIExpiry).
var recordWatchWrite = `
	with expiry as (
		update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open'
		  and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)
	)
	` + recordedPullRequestOwed("$5::boolean")

// recordedPullRequestOwed is the statement that marks the check states owed of the issues that hold
// pull request $2 of repository $1 as a CI record and its settlement name it, by the repository of
// the head commit, where gate, SQL over the statement's parameters, holds: those that hold the pull
// request under $1 (check_states_owe_pull_request), and those that hold each parent's pull request
// of that number read through $1 (read_via). Dispatch keeps a parent's pull request under the
// parent's own repository, while the fork's runs of its head commit name it under the fork, as
// they named the row the release before kept under the fork.
func recordedPullRequestOwed(gate string) string {
	return `select check_states_owe_pull_request(owed.repo, owed.number) from (
		select $1::text as repo, $2::integer as number where ` + gate + `
		union all
		select h.repo, h.number from pull_request_heads h
		where ` + gate + ` and lower(h.read_via) = any(check_states_repo_spellings($1)) and h.number = $2
	) owed`
}

// apply takes one put of a record: it decodes it as the listener's own copy does
// (cistore.DecodeState, which drops a retired head and a record under another key than its
// identity's), and writes it for its pull request (writeRecord), under the repository the record
// names, with the record's expiry, its put plus the bucket's age limit (infinity where the bucket
// keeps records for ever), and the mark it owes (recordOwesMark). A put
// that does not decode, or names no pull request number, is no record of a head and is skipped.
func (w *recordWatch) apply(ctx context.Context, entry jetstream.KeyValueEntry, maxAge time.Duration) error {
	st, kept, err := cistore.DecodeState(kvwatch.JetStreamEntry(entry))
	if err != nil {
		w.tuning.log.Warn("dispatch delivery: the CI record watch skipped a record that does not decode", "key", entry.Key(), "error", err)
		return nil
	}
	if !kept {
		return nil
	}
	number, err := strconv.Atoi(st.Number)
	if err != nil || number <= 0 {
		return nil
	}
	expires := pgtype.Timestamptz{InfinityModifier: pgtype.Infinity, Valid: true}
	if maxAge > 0 {
		expires = pgtype.Timestamptz{Time: entry.Created().Add(maxAge), Valid: true}
	}
	return w.writeRecord(ctx, st.Owner+"/"+st.Repo, number, st.SHA, expires, recordOwesMark(st, w.markAll))
}

// writeRecord writes recordWatchWrite for repo's pull request number at sha, with expires and
// mark, as a try (store.Pool.TryExec): a head row another transaction holds is left as it is, and
// the issues that hold the pull request are marked alone (recordWatchMark), whether or not the put
// owed a mark, so the settle the mark starts keeps the record's expiry on the row (api's
// recordCIExpiry, which waits for the row outside its transaction), and the watch goes on to the
// next put.
func (w *recordWatch) writeRecord(ctx context.Context, repo string, number int, sha string, expires pgtype.Timestamptz, mark bool) error {
	_, err := w.pool.TryExec(ctx, recordWatchWrite, repo, number, sha, expires, mark)
	if store.IsLockNotAvailable(err) {
		w.tuning.log.Info("dispatch delivery: the CI record watch found a head row held; it marks the pull request's issues, whose settle keeps the record's expiry",
			"repository", repo, "pr", number, "sha", sha)
		_, err = w.pool.Exec(ctx, recordWatchMark, repo, number)
	}
	if err != nil {
		return fmt.Errorf("mark the issues of %s#%d for a write of its CI record at %s: %w", repo, number, sha, err)
	}
	return nil
}

// recordWatchMark marks the issues that hold the open pull request $2 of the repository $1, as
// recordWatchWrite does, with no write of a head row: marks have no unique key, so it waits on no
// other writer.
const recordWatchMark = `select check_states_owe_pull_request($1, $2)`

// recordOwesMark reports whether a put of st marks the issues that hold its pull request. A
// record the listener will not settle as it stands -- a job still running, a suite that holds, an
// overflow, before or after a settlement (cistore.SettlementReady) -- brings no settlement, so it
// marks. With markAll false, a settlement-ready record marks only where the listener gave up
// verifying this very snapshot (VerifyStopped is its hash, not settled, no claim), which brings no
// settlement either; every other ready write -- the write that makes it ready, the listener's
// claim, MarkVerified and MarkSettled -- is the listener's settlement's to mark, through the
// intake (handleChecksEnvelope). With markAll true no intake reads a settlement, so every ready
// write that is not the listener's bookkeeping of the current generation marks: one not settled
// whose claim is absent or of an older generation (a stale claim a rerun leaves, which rearm keeps
// while it moves the generation on); a claim of the current generation, and a settled record, are
// skipped.
func recordOwesMark(st cistore.State, markAll bool) bool {
	if !cistore.SettlementReady(st) {
		return true
	}
	if markAll {
		return !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation)
	}
	return st.VerifyStopped != "" && st.VerifyStopped == st.Hash() && !st.SettledEmitted && st.Claim == nil
}

// heldRecordWatch is the CI record watch of the delivery intake, which runs it while it holds the
// delivery durable's hold: each take-over that binds the durable (heldDurable.bound) starts it
// under the hold it took, unless it already runs under that hold, on a goroutine of its own, so no
// take-over and no delivery waits for the bucket; a loss of the hold or the end of the intake's Run
// stops it. Every field but running is the run loop's alone.
type heldRecordWatch struct {
	watch *recordWatch
	// ctx is the intake's Run's, which Run sets before it binds anything.
	ctx context.Context
	// hold is the hold the last watch started under.
	hold    *duty.Hold
	running sync.WaitGroup
}

// start starts the watch under hold, unless it was started under that hold already.
func (h *heldRecordWatch) start(hold *duty.Hold) {
	if hold == nil || hold == h.hold || h.ctx == nil {
		return
	}
	h.hold = hold
	ctx, cancel := context.WithCancel(h.ctx)
	h.running.Go(func() {
		defer cancel()
		go func() {
			select {
			case <-hold.Lost():
				cancel()
			case <-ctx.Done():
			}
		}()
		h.watch.run(ctx)
	})
}

// watchOnlyRecords is the CI record watch of a process with no GitHub App key, which runs no
// intake (StartIntakes): it takes a hold of its own (ciRecordWatchHoldName) on the delivery
// intake's reservation of the lease pool, which no intake of this process uses, and runs the watch
// marking every write (markAll) while it holds it. A standby tries for the hold each
// durableBindInterval.
type watchOnlyRecords struct {
	watch    *recordWatch
	leases   DurableLeases
	holder   uuid.UUID
	throttle *bindThrottle
}

// run runs the watch while this process holds ciRecordWatchHoldName, and stands by for the hold
// otherwise, until ctx ends; then it stops the watch and releases the hold, on a context of its
// own, before it returns.
func (o *watchOnlyRecords) run(ctx context.Context) {
	tries := time.NewTicker(durableBindInterval)
	defer tries.Stop()
	for {
		if hold := o.takeHold(ctx); hold != nil {
			o.watchUnder(ctx, hold)
		}
		select {
		case <-ctx.Done():
			return
		case <-tries.C:
		}
	}
}

// takeHold takes the watch's hold when no process holds it live, and answers it, or nil.
func (o *watchOnlyRecords) takeHold(ctx context.Context) *duty.Hold {
	log := o.watch.tuning.log
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	hold, err := duty.TryHold(bounded, o.leases, ciRecordWatchHoldName, o.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Logger: log,
	})
	switch {
	case err != nil:
		if ctx.Err() == nil {
			log.Error("dispatch delivery: take the CI record watch's hold", "hold", ciRecordWatchHoldName, "error", err)
		}
		return nil
	case hold == nil:
		o.throttle.reportStandby(log, ciRecordWatchHoldName, "dispatch delivery: the CI record watch's hold is held by another process; standing by")
		return nil
	}
	log.Info("dispatch delivery: took the CI record watch's hold", "hold", ciRecordWatchHoldName)
	return hold
}

// watchUnder runs the watch until hold is lost or ctx ends, and releases hold once the watch has
// stopped, unless it was lost.
func (o *watchOnlyRecords) watchUnder(ctx context.Context, hold *duty.Hold) {
	watching, cancel := context.WithCancel(ctx)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		o.watch.run(watching)
	}()
	select {
	case <-hold.Lost():
		o.watch.tuning.log.Warn("dispatch delivery: the CI record watch's hold is lost; the watch stops", "hold", ciRecordWatchHoldName)
	case <-ctx.Done():
	}
	cancel()
	<-stopped
	select {
	case <-hold.Lost():
		return
	default:
	}
	releasing, done := context.WithTimeout(context.Background(), intakeHoldRenew)
	defer done()
	if err := hold.Release(releasing); err != nil {
		o.watch.tuning.log.Error("dispatch delivery: release the CI record watch's hold", "hold", ciRecordWatchHoldName, "error", err)
	}
}
