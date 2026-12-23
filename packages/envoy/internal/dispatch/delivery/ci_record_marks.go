package delivery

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

const ciRecordWatchHoldName = "dispatch-ci-record-watch"

const recordWatchKeys = "*.*.*.*"

const (
	recordWatchFirstRetry = time.Second
	recordWatchLastRetry  = 30 * time.Second
)

type recordWatch struct {
	nats    *bus.Client
	pool    *store.Pool
	markAll bool
	tuning  *intakeTuning
}

func (w *recordWatch) run(ctx context.Context) {
	backoff := duty.Backoff{First: recordWatchFirstRetry, Max: recordWatchLastRetry}
	wait := backoff.Next()
	failing := ""
	for {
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

var errRecordWatchNotConnected = errors.New("the NATS client is not connected")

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

var recordWatchWrite = `
	with expiry as (
		update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open'
		  and ci_record_expires_at is distinct from greatest(ci_record_expires_at, $4::timestamptz)
	)
	` + recordedPullRequestOwed("$5::boolean")

func recordedPullRequestOwed(gate string) string {
	return `select check_states_owe_pull_request(owed.repo, owed.number) from (
		select $1::text as repo, $2::integer as number where ` + gate + `
		union all
		select h.repo, h.number from pull_request_heads h
		where ` + gate + ` and lower(h.read_via) = any(check_states_repo_spellings($1)) and h.number = $2
	) owed`
}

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

const recordWatchMark = `select check_states_owe_pull_request($1, $2)`

func recordOwesMark(st cistore.State, markAll bool) bool {
	if !cistore.SettlementReady(st) {
		return true
	}
	if markAll {
		return !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation)
	}
	return st.VerifyStopped != "" && st.VerifyStopped == st.Hash() && !st.SettledEmitted && st.Claim == nil
}

type heldRecordWatch struct {
	watch   *recordWatch
	ctx     context.Context
	hold    *duty.Hold
	running sync.WaitGroup
}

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

type watchOnlyRecords struct {
	watch    *recordWatch
	leases   DurableLeases
	holder   uuid.UUID
	throttle *bindThrottle
}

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
