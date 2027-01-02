package delivery

import (
	"cmp"
	"context"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	windowViewsAtOnce     = 20
	windowViewsAloneAfter = 2 * time.Second
	windowViewsFirstRetry = time.Second
	windowViewsLastRetry  = 30 * time.Second
	findBehindTimeout     = 30 * time.Second
)

type windowViews struct {
	window   CIWindow
	pool     *store.Pool
	log      *slog.Logger
	failures *metrics.Counter
	waits    *metrics.Histogram

	mu    sync.Mutex
	noted map[cievents.HeadRef]*notedHead
	wake  chan struct{}
}

type notedHead struct {
	since   time.Time
	again   time.Time
	writing bool
	refused bool
	after   time.Time
	retry   duty.Backoff
}

func newWindowViews(window CIWindow, pool *store.Pool, log *slog.Logger, met *metrics.Registry) *windowViews {
	v := &windowViews{window: window, pool: pool, log: log, noted: map[cievents.HeadRef]*notedHead{}, wake: make(chan struct{}, 1),
		failures: met.NewCounter("envoy_dispatch_ci_intake_window_failures_total",
			"Heads whose merge window view the CI intake could not write; each stays noted and is tried again"),
		waits: met.NewHistogram("envoy_dispatch_ci_intake_view_wait_seconds",
			"Seconds from a committed batch that changed a head to the write of the head's merge window view",
			[]float64{0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 300})}
	met.NewGaugeFunc("envoy_dispatch_ci_intake_noted_heads",
		"Heads that a committed batch of the CI intake changed and whose merge window view is not written yet", v.count)
	met.NewFloatGaugeFunc("envoy_dispatch_ci_intake_oldest_noted_head_seconds",
		"Seconds that the oldest noted head has waited for its merge window view; 0 while none is noted",
		func() float64 { return v.oldest(time.Now()).Seconds() })
	return v
}

func (v *windowViews) count() int64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	return int64(len(v.noted))
}

func (v *windowViews) oldest(now time.Time) time.Duration {
	v.mu.Lock()
	defer v.mu.Unlock()
	var oldest time.Duration
	for _, head := range v.noted {
		oldest = max(oldest, now.Sub(head.since))
	}
	return oldest
}

func (v *windowViews) noteChanged(applied []cievents.Applied) {
	if v == nil {
		return
	}
	var heads []cievents.HeadRef
	for _, a := range applied {
		if repo, window := windowRepoOf(v.window.Repos, a.Repo); window && a.EvidenceChanged() && a.SHA != "" {
			heads = append(heads, cievents.HeadRef{Repo: repo, SHA: a.SHA})
		}
	}
	v.note(heads, time.Now())
}

func (v *windowViews) note(heads []cievents.HeadRef, now time.Time) {
	if len(heads) == 0 {
		return
	}
	v.mu.Lock()
	for _, ref := range heads {
		head := v.noted[ref]
		switch {
		case head == nil:
			v.noted[ref] = &notedHead{since: now, retry: duty.Backoff{First: windowViewsFirstRetry, Max: windowViewsLastRetry}}
		case head.writing && head.again.IsZero():
			head.again = now
		}
	}
	v.mu.Unlock()
	select {
	case v.wake <- struct{}{}:
	default:
	}
}

func (v *windowViews) takeRound(now time.Time) (heads []cievents.HeadRef, wait time.Duration) {
	return v.take(now, windowViewsAtOnce, func(*notedHead) bool { return true })
}

func (v *windowViews) takeRefused(now time.Time) []cievents.HeadRef {
	heads, _ := v.take(now, 1, func(head *notedHead) bool { return head.refused && now.Sub(head.since) > windowViewsAloneAfter })
	return heads
}

func (v *windowViews) take(now time.Time, atMost int, wanted func(*notedHead) bool) (heads []cievents.HeadRef, wait time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	wait = windowViewsLastRetry
	for ref, head := range v.noted {
		if due := head.after.Sub(now); due > 0 {
			wait = min(wait, due)
			continue
		}
		if wanted(head) {
			heads = append(heads, ref)
		}
	}
	slices.SortFunc(heads, func(a, b cievents.HeadRef) int {
		first, second := v.noted[a], v.noted[b]
		switch {
		case first.refused && !second.refused:
			return 1
		case !first.refused && second.refused:
			return -1
		}
		return cmp.Or(first.since.Compare(second.since), cmp.Compare(a.Repo, b.Repo), cmp.Compare(a.SHA, b.SHA))
	})
	heads = heads[:min(len(heads), atMost)]
	for _, ref := range heads {
		v.noted[ref].writing = true
	}
	return heads, wait
}

func (v *windowViews) wrote(ref cievents.HeadRef, end viewEnd, err error, now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	head := v.noted[ref]
	head.writing, head.refused = false, end == viewOvertaken
	switch {
	case err != nil:
		head.after = now.Add(head.retry.Next())
	case end == viewOvertaken:
		head.after = time.Time{}
		head.retry.Reset()
	default:
		if end == viewWritten {
			v.waits.Observe(now.Sub(head.since).Seconds())
		}
		if head.again.IsZero() {
			delete(v.noted, ref)
			return
		}
		head.since, head.after = head.again, time.Time{}
		head.retry.Reset()
	}
	head.again = time.Time{}
}

const ciWindowFailed = "dispatch ci intake: the merge window's view of a head was not written; it is tried again"

func (v *windowViews) run(ctx context.Context) {
	for ctx.Err() == nil {
		heads, wait := v.takeRound(time.Now())
		if len(heads) == 0 {
			timer := time.NewTimer(wait)
			select {
			case <-ctx.Done():
			case <-v.wake:
			case <-timer.C:
			}
			timer.Stop()
			continue
		}
		v.record(ctx, heads)
		if refused := v.takeRefused(time.Now()); len(refused) > 0 {
			v.record(ctx, refused)
		}
	}
}

func (v *windowViews) record(ctx context.Context, heads []cievents.HeadRef) {
	ends, errs := v.window.recordHeads(ctx, v.pool, cievents.StoreReader{Queryer: v.pool}, heads)
	if ctx.Err() != nil {
		return
	}
	for i, ref := range heads {
		if errs[i] != nil {
			v.failures.Inc()
			v.log.Error(ciWindowFailed, "repo", ref.Repo, "sha", ref.SHA, "error", errs[i])
		}
		v.wrote(ref, ends[i], errs[i], time.Now())
	}
}

func (v *windowViews) findBehind(ctx context.Context, log *slog.Logger) {
	backoff := duty.Backoff{First: windowViewsFirstRetry, Max: windowViewsLastRetry}
	for {
		heads, err := v.behind(ctx)
		if err == nil {
			v.note(heads, time.Now())
			log.Info("dispatch ci intake: noted the open heads whose merge window view is behind the record", "heads", len(heads))
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait := backoff.Next()
		log.Error("dispatch ci intake: find the open heads whose merge window view is behind the record; it tries again", "retry_in", wait, "error", err)
		if clock.Real().Sleep(ctx, wait) != nil {
			return
		}
	}
}

const headsBehind = `select distinct w.repo, p.head_sha
	from unnest($1::text[]) as w (repo)
	join pull_request_heads p on lower(p.repo) = lower(w.repo) and p.state = 'open'
	join ci_head_evidence e on e.repo = lower(w.repo) and e.head_sha = p.head_sha
	where not exists (select from pull_request_event_window_checks v
		where v.repo = w.repo and v.number = p.number and v.head_sha = p.head_sha
			and ci_window_evidence_current(v.repo, v.head_sha, v.settlement))`

func (v *windowViews) behind(ctx context.Context) ([]cievents.HeadRef, error) {
	bounded, cancel := context.WithTimeout(ctx, findBehindTimeout)
	defer cancel()
	rows, err := v.pool.Query(bounded, headsBehind, v.window.Repos)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[cievents.HeadRef])
}
