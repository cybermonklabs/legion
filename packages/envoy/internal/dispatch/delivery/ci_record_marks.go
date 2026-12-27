//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7180
package delivery

import (
	"context"
	"fmt"
	"hash/fnv"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const ciRecordWatchHoldName = "dispatch-ci-record-watch"

const recordWatchKeys = "*.*.*.*"

const (
	recordWatchFirstRetry = time.Second
	recordWatchLastRetry  = 30 * time.Second
)

const recordWatchForgetEvery = time.Hour

type recordWatch struct {
	nats    *envoybus.Publisher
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
		err := w.watch(ctx)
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

func (w *recordWatch) watch(ctx context.Context) error {
	var maxAge time.Duration
	seen, forgot := recordFacts{}, time.Now()
	return w.nats.WatchCIRecords(ctx, func(entry envoybus.CIRecordWrite) error {
		if st, kept, err := cistore.DecodeState(entry.Key, entry.Value); err == nil && kept {
			seen.see(entry.Key, st, entry.Created)
		}
		return nil
	}, func(age time.Duration) error {
		maxAge = age
		if hook := w.tuning.recordWatchAttached.Load(); hook != nil {
			(*hook)()
		}
		if err := markOpenHeadsOwed(ctx, w.pool); err != nil {
			return err
		}
		w.tuning.log.Info("dispatch delivery: the CI record watch attached and marked every issue with an open head", "mark_all", w.markAll)
		return nil
	}, func(entry envoybus.CIRecordWrite) error {
		if now := time.Now(); now.Sub(forgot) >= recordWatchForgetEvery {
			seen.forget(now, maxAge)
			forgot = now
		}
		return w.apply(ctx, entry, maxAge, seen)
	})
}

var recordWatchWrite = `
	with expiry as (
		update pull_request_heads set ci_record_expires_at = greatest(ci_record_expires_at, $4::timestamptz)
		where lower(repo) = any(check_states_repo_spellings($1)) and number = $2 and head_sha = $3 and state = 'open'
		  and (ci_record_expires_at is null or ci_record_expires_at > $6::timestamptz)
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

func (w *recordWatch) apply(ctx context.Context, entry envoybus.CIRecordWrite, maxAge time.Duration, seen recordFacts) error {
	st, kept, err := cistore.DecodeState(entry.Key, entry.Value)
	if err != nil {
		w.tuning.log.Warn("dispatch delivery: the CI record watch skipped a record that does not decode", "key", entry.Key, "error", err)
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
		expires = pgtype.Timestamptz{Time: entry.Created.Add(maxAge), Valid: true}
	}
	repo := st.Owner + "/" + st.Repo
	owes := seen.see(entry.Key, st, entry.Created)
	if _, err := w.pool.Exec(ctx, recordWatchWrite, repo, number, st.SHA, expires, recordOwesMark(st, w.markAll) || owes, entry.Created); err != nil {
		return fmt.Errorf("mark the issues of %s#%d for a write of its CI record at %s: %w", repo, number, st.SHA, err)
	}
	return nil
}

func recordOwesMark(st cistore.State, markAll bool) bool {
	if !cistore.SettlementReady(st) {
		return true
	}
	if markAll {
		return !st.SettledEmitted && (st.Claim == nil || st.Claim.Generation != st.Generation)
	}
	return st.VerifyStopped != "" && st.VerifyStopped == st.Hash() && !st.SettledEmitted && st.Claim == nil
}

type recordFacts map[string]seenRecord

type seenRecord struct {
	put    time.Time
	suites map[string]seenSuite
	runs   uint64
}

type seenSuite struct {
	known    bool
	attempts map[int]bool
}

func runsDigest(runs map[string][]cistore.Check) uint64 {
	var digest uint64
	var buf []byte
	h := fnv.New64a()
	for name, held := range runs {
		for _, run := range held {
			buf = append(append(buf[:0], name...), 0)
			buf = append(strconv.AppendUint(buf, uint64(run.CheckRunID), 10), 0)
			buf = append(append(append(buf, run.Status...), 0), run.Conclusion...)
			h.Reset()
			_, _ = h.Write(buf)
			digest += h.Sum64()
		}
	}
	return digest
}

func (f recordFacts) see(key string, st cistore.State, put time.Time) bool {
	before := f[key]
	runs := runsDigest(st.Runs)
	adds := runs != before.runs
	if len(st.SuiteFacts) == 0 && runs == 0 {
		delete(f, key)
		return adds
	}
	suites := make(map[string]seenSuite, len(st.SuiteFacts))
	for id, facts := range st.SuiteFacts {
		suite := seenSuite{known: facts.Known(), attempts: make(map[int]bool, len(facts.Attempts))}
		was, held := before.suites[id]
		adds = adds || !held || (suite.known && !was.known)
		for _, attempt := range facts.Attempts {
			started := attempt.StartedAt != ""
			suite.attempts[attempt.Number] = started
			wasStarted, heldAttempt := was.attempts[attempt.Number]
			adds = adds || !heldAttempt || (started && !wasStarted)
		}
		suites[id] = suite
	}
	f[key] = seenRecord{put: put, suites: suites, runs: runs}
	return adds
}

func (f recordFacts) forget(now time.Time, maxAge time.Duration) {
	if maxAge <= 0 {
		return
	}
	for key, seen := range f {
		if !seen.put.Add(maxAge).After(now) {
			delete(f, key)
		}
	}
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
