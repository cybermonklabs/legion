package wordrecords

import (
	"cmp"
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const Lease = "word-records"

const (
	DefaultInterval    = 10 * time.Second
	DefaultBackoff     = 30 * time.Second
	DefaultMaxBackoff  = time.Hour
	defaultPage        = 500
	defaultBatch       = 100
	defaultConcurrency = 4
)

type Config struct {
	Store *store.Store
	// Horizon is the API background's one safe event horizon.
	Horizon     *events.Horizon
	Classifier  Classifier
	From        time.Time
	Interval    time.Duration
	Backoff     time.Duration
	MaxBackoff  time.Duration
	Page        int
	Batch       int
	Concurrency int
	// Clock controls due-time reads and persisted retries. Nil uses the real clock.
	Clock clock.Clock
}

// Job consumes committed person texts independently of HTTP writes.
// Its singleton cursor and classifications survive restarts.
type Job struct {
	cfg    Config
	reader reader
}

func New(cfg Config) *Job {
	cfg.Interval = cmp.Or(cfg.Interval, DefaultInterval)
	cfg.Backoff = cmp.Or(cfg.Backoff, DefaultBackoff)
	cfg.MaxBackoff = cmp.Or(cfg.MaxBackoff, DefaultMaxBackoff)
	cfg.Page = cmp.Or(cfg.Page, defaultPage)
	cfg.Batch = cmp.Or(cfg.Batch, defaultBatch)
	cfg.Concurrency = cmp.Or(cfg.Concurrency, defaultConcurrency)
	cfg.Clock = cmp.Or[clock.Clock](cfg.Clock, clock.Real())
	cfg.Classifier.Clock = cmp.Or[clock.Clock](cfg.Classifier.Clock, cfg.Clock)
	return &Job{cfg: cfg, reader: reader{pool: cfg.Store.Pool}}
}

// Run holds the existing records lease for the entire pass, model waits included.
func (j *Job) Run(ctx context.Context, leases duty.Leases) {
	duty.RunLeasedOn(ctx, j.cfg.Clock, nil, leases, Lease, j.cfg.Interval, duty.TickAtStart, func(ctx context.Context) {
		if err := j.Pass(ctx); err != nil && ctx.Err() == nil {
			slog.Warn("dispatch: a pass of the records job failed; the next pass goes on from where it stopped", "error", err)
		}
	})
}

// Pass first consumes pages to the safe horizon, then classifies a bounded batch.
// A horizon that has proven nothing is awaited, never replaced with max(events.id).
func (j *Job) Pass(ctx context.Context) error {
	safe, err := j.cfg.Horizon.SafeOrAwait(ctx)
	if err != nil {
		return err
	}
	for {
		full, err := j.cfg.Store.WordRecordsIntake(ctx, j.cfg.From, safe, j.cfg.Page, PersonTexts)
		if err != nil {
			return err
		}
		if !full {
			break
		}
	}
	due, err := j.cfg.Store.DueWordQuestions(ctx, j.cfg.Batch, j.cfg.Clock.Now())
	if err != nil {
		return err
	}
	calls := make(chan struct{}, j.cfg.Concurrency)
	var wg sync.WaitGroup
	for _, q := range due {
		select {
		case calls <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-calls }()
			j.classify(ctx, q)
		}()
	}
	wg.Wait()
	return ctx.Err()
}

// classify leaves a cancelled attempt untouched and still due.
func (j *Job) classify(ctx context.Context, q store.WordQuestion) {
	input, answers, err := j.reader.input(ctx, q)
	if err == nil {
		if input == "" {
			if ctx.Err() != nil {
				return
			}
			if err := j.cfg.Store.DiscardWordQuestion(ctx, q.ID); err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: the records job could not discard a record with no person text; the event is read again", "record", q.ID, "error", err)
			}
			return
		}
		var verdict Verdict
		verdict, err = j.cfg.Classifier.Classify(ctx, input)
		if err == nil {
			if ctx.Err() != nil {
				return
			}
			if err := j.cfg.Store.RecordWordVerdict(ctx, q.ID, store.WordVerdict{
				Verdict: verdict.Verdict, Words: verdict.Words, Model: verdict.Model, Answers: answers,
			}); err != nil && ctx.Err() == nil {
				slog.Warn("dispatch: the records job could not record a verdict; the text is read again", "record", q.ID, "error", err)
			}
			return
		}
	}
	if ctx.Err() != nil {
		return
	}
	retry := j.backoff(q.Attempts + 1)
	slog.Warn("dispatch: the records job could not classify a text; it reads it again later",
		"record", q.ID, "attempt", q.Attempts+1, "retry_in", retry, "error", err)
	if err := j.cfg.Store.RecordWordFailure(ctx, q.ID, answers, err.Error(), retry, j.cfg.Clock.Now()); err != nil && ctx.Err() == nil {
		slog.Warn("dispatch: the records job could not record a failed classification", "record", q.ID, "error", err)
	}
}

func (j *Job) backoff(attempt int) time.Duration {
	wait := min(j.cfg.Backoff, j.cfg.MaxBackoff)
	for range min(max(attempt-1, 0), 63) {
		if wait >= j.cfg.MaxBackoff-wait {
			return j.cfg.MaxBackoff
		}
		wait *= 2
	}
	return wait
}
