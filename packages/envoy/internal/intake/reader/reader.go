// Package reader dispatches stored intake deliveries through the listener's webhook routes.
package reader

import (
	"context"
	"crypto/sha256"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bodybudget"
	"github.com/sjawhar/envoy/internal/intake/backlog"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"golang.org/x/sync/semaphore"
)

const (
	takeTimeout      = 25 * time.Second
	operationTimeout = 5 * time.Second
	pollPause        = 250 * time.Millisecond
	maxTakeBatch     = 10
	maxDeliveryAge   = 7 * 24 * time.Hour
)

// Lane configures a queue and its in-hand limit.
type Lane struct {
	Queue  queue.Queue
	InHand int
}

// Config supplies the open routes, their signing secrets, and the listener's queues and observations.
type Config struct {
	Handler      http.Handler
	GitHubSecret string
	SlackSecret  string
	CI           Lane
	Other        Lane
	Failed       queue.Queue
	SetAside     []string
	FailureLimit time.Duration // Zero or less uses DefaultFailureLimit.
	Clock        clock.Clock
	Logger       *slog.Logger
	OnHourFailed func(delivery.Lane)
	Backlog      backlog.Report
}

// Reader takes stored deliveries for the lifetime of the listener.
type Reader struct {
	config   Config
	setAside map[string]struct{}
	bodies   *semaphore.Weighted
}

// New binds the reader to its routes and queues. A nil queue disables that lane.
func New(config Config) *Reader {
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Logger == nil {
		config.Logger = slog.Default()
	}
	setAside := make(map[string]struct{}, len(config.SetAside))
	for _, id := range config.SetAside {
		setAside[id] = struct{}{}
	}
	return &Reader{config: config, setAside: setAside, bodies: semaphore.NewWeighted(bodybudget.DefaultBodyBudget)}
}

// Run reads both enabled lanes until ctx is canceled and their in-hand deliveries are released.
func (r *Reader) Run(ctx context.Context) {
	ctx = queue.WithPubSubLogger(ctx, r.config.Logger)
	var lanes sync.WaitGroup
	if r.config.CI.Queue != nil {
		lanes.Go(func() { r.readLane(ctx, delivery.LaneCI, r.config.CI) })
	}
	if r.config.Other.Queue != nil {
		lanes.Go(func() { r.readLane(ctx, delivery.LaneOther, r.config.Other) })
	}
	<-ctx.Done()
	lanes.Wait()
}

type takeResult struct {
	number uint64
	batch  []queue.Taken
	began  time.Time
	err    error
}

type pendingTake struct {
	cancel      context.CancelFunc
	reserve     int
	interrupted bool
}

func (r *Reader) readLane(ctx context.Context, lane delivery.Lane, config Lane) {
	inHand := max(1, config.InHand)
	retries := newRetryState(inHand, r.config.FailureLimit)
	finished := make(chan struct{})
	results := make(chan takeResult)
	pending := make(map[uint64]pendingTake)
	var next uint64
	var delay clock.Timer
	var pollAfter <-chan time.Time
	stopping := ctx.Done()
	active, reserved := 0, 0
	for {
		if ctx.Err() != nil && active == 0 && reserved == 0 {
			if delay != nil {
				delay.Stop()
			}
			return
		}
		limit := retries.limit()
		if limit == 1 && active+reserved > 1 {
			for number, pull := range pending {
				if !pull.interrupted {
					pull.cancel()
					pull.interrupted = true
					pending[number] = pull
				}
			}
		}
		for free := limit - active - reserved; ctx.Err() == nil && pollAfter == nil && free > 0; free = limit - active - reserved {
			count := min(free, maxTakeBatch)
			number := next
			next++
			call, cancel := context.WithTimeout(ctx, takeTimeout)
			pending[number] = pendingTake{cancel: cancel, reserve: count}
			reserved += count
			go func() {
				began := r.config.Clock.Now()
				// arch: sends id=cloud-queue-listener-webhooks in="Envoy listener" to="Cloud queues" via="Google Pub/Sub over gRPC or Amazon SQS over HTTPS" crosses="Requests to collect webhooks and the queued GitHub and Slack deliveries returned" direction="two-way" when="ENVOY_INTAKE_READ_OTHER"
				batch, err := config.Queue.Take(call, count)
				cancel()
				if earliest := r.config.Clock.Now().Add(-takeTimeout); began.Before(earliest) {
					began = earliest
				}
				results <- takeResult{number: number, batch: batch, began: began, err: err}
			}()
		}
		select {
		case <-finished:
			active--
		case <-stopping:
			stopping = nil
		case <-pollAfter:
			pollAfter = nil
		case result := <-results:
			pull := pending[result.number]
			delete(pending, result.number)
			reserved -= pull.reserve
			if ctx.Err() == nil && !pull.interrupted && (result.err != nil || len(result.batch) == 0) {
				if result.err != nil && !errors.Is(result.err, queue.ErrUnanswered) {
					r.config.Logger.Warn("intake take failed", "lane", lane, "error", result.err)
				}
				if pollAfter == nil {
					delay = r.config.Clock.NewTimer(pollPause)
					pollAfter = delay.C()
				}
			}
			for _, item := range result.batch {
				currentLimit := retries.limit()
				admit := active < currentLimit && ctx.Err() == nil
				active++
				go func() {
					defer func() { finished <- struct{}{} }()
					if admit {
						r.handle(ctx, lane, retries, item, result.began, currentLimit == 1)
					} else if ctx.Err() != nil {
						r.giveBack(ctx, lane, item, 0)
					} else {
						r.giveBack(ctx, lane, item, firstPause)
					}
				}()
			}
		}
	}
}

func (r *Reader) handle(ctx context.Context, lane delivery.Lane, retries *retryState, item queue.Taken, taken time.Time, probe bool) {
	if ctx.Err() != nil {
		r.giveBack(ctx, lane, item, 0)
		return
	}
	lease := r.startLease(ctx, item, taken)
	defer lease.cancel()
	stopped := false
	defer func() {
		if !stopped && lease.stop() {
			r.giveBack(ctx, lane, item, firstPause)
		}
	}()
	message := item.Message()
	result := r.process(lease.ctx, lane, retries, message, probe)
	setAside := result.failure != "" && lease.ctx.Err() == nil && r.putFailed(lease.ctx, lane, message, result.id, result.failure)
	stopped = true
	if !lease.stop() {
		if result.id == "" {
			result.id = delivery.LogID(message.Attributes[delivery.AttrID])
		}
		r.config.Logger.Warn("intake lease lost", "lane", lane, "id", result.id)
		return
	}
	if ctx.Err() != nil {
		r.giveBack(ctx, lane, item, 0)
		return
	}
	if result.handled || setAside {
		if r.confirm(ctx, lane, item, result.id) && setAside {
			retries.forget(result.key)
		}
		return
	}
	r.giveBack(ctx, lane, item, max(firstPause, result.pause))
}

type handlerResult struct {
	id      string
	key     string
	pause   time.Duration
	handled bool
	failure string
}

func (r *Reader) process(ctx context.Context, lane delivery.Lane, retries *retryState, message delivery.Message, probe bool) (result handlerResult) {
	if ctx.Err() != nil || (!probe && retries.limit() == 1) {
		return result
	}
	if size := message.DecodedSize(); size > 0 {
		if err := r.bodies.Acquire(ctx, size); err != nil {
			return result
		}
		defer r.bodies.Release(size)
	}
	stored, err := delivery.Read(message)
	if ctx.Err() != nil {
		return result
	}
	var reason string
	if err != nil {
		reason = delivery.FailureUnreadable
		result.id = delivery.LogID(message.Attributes[delivery.AttrID])
	} else {
		exactID := stored.ID()
		result.id = delivery.LogID(exactID)
		result.key = retryKey(stored, exactID, message.RetryGeneration())
		reason = r.preflight(stored, exactID, result.id)
		if reason == "" && (probe || retries.limit() != 1) {
			status, skipAccounting := r.dispatch(ctx, lane, stored, result.id)
			if skipAccounting {
				if ctx.Err() == nil && success(status) {
					result.handled = true
					retries.forget(result.key)
				}
				return result
			}
			if ctx.Err() == nil {
				result.handled = success(status)
				decision := retries.answered(result.key, status, r.config.Clock.Now(), message.EnqueuedAt)
				result.pause = decision.pause
				if decision.warn {
					r.config.Logger.Warn("intake delivery failing for an hour", "lane", lane, "id", result.id)
					if r.config.OnHourFailed != nil {
						r.config.OnHourFailed(lane)
					}
				}
				switch {
				case status == http.StatusBadRequest:
					reason = delivery.FailureBadRequest
				case status == http.StatusRequestEntityTooLarge:
					reason = delivery.FailureTooLarge
				case status == http.StatusUnprocessableEntity:
					reason = delivery.FailureUnprocessable
				case decision.expired:
					reason = delivery.FailureRetryExpired
				}
			}
		}
	}
	result.failure = reason
	return result
}

func retryKey(stored delivery.Stored, id, generation string) string {
	digest := sha256.Sum256([]byte(id))
	key := string(stored.Route) + ":" + string(digest[:])
	if stored.Route == delivery.GitHub && stored.Header.Get("X-GitHub-Hook-Installation-Target-Type") == "integration" {
		event := stored.Event()
		switch event {
		case "status", "check_run", "repository_ruleset":
			if app := stored.Header.Get("X-GitHub-Hook-Installation-Target-ID"); app != "" {
				target := sha256.Sum256([]byte(app))
				key += ":" + event + ":" + string(target[:])
			}
		}
	}
	if generation != "" {
		resend := sha256.Sum256([]byte(generation))
		key += ":resend:" + string(resend[:])
	}
	return key
}

func (r *Reader) preflight(stored delivery.Stored, exactID, loggedID string) string {
	_, listedRaw := r.setAside[exactID]
	_, listedLogged := r.setAside[loggedID]
	if listedRaw || listedLogged {
		return delivery.FailureSetAside
	}
	if stored.Route == delivery.GitHub && delivery.LaneOf(stored.Route, stored.Event()) == delivery.LaneCI && r.config.Clock.Now().Sub(stored.Received) > maxDeliveryAge {
		return delivery.FailureCITooOld
	}
	return ""
}

func (r *Reader) putFailed(ctx context.Context, lane delivery.Lane, message delivery.Message, id, reason string) bool {
	attrs := make(map[string]string, len(message.Attributes)+1)
	maps.Copy(attrs, message.Attributes)
	attrs[delivery.AttrFailure] = reason
	message.Attributes = attrs
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// arch: sends id=listener-queue-deadletters in="Envoy listener" to="Cloud queues" via="Google Pub/Sub over gRPC or Amazon SQS over HTTPS" crosses="Webhook deliveries marked failed by the listener" when="ENVOY_INTAKE_FAILED"
	if r.config.Failed.Put(call, message) != nil {
		if ctx.Err() == nil {
			r.config.Logger.Warn("intake failed queue write failed", "lane", lane, "id", id, "reason", reason)
		}
		return false
	}
	return true
}

func (r *Reader) confirm(ctx context.Context, lane delivery.Lane, item queue.Taken, id string) bool {
	if ctx.Err() != nil {
		r.giveBack(ctx, lane, item, 0)
		return false
	}
	call, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	switch err := item.Confirm(call); {
	case err == nil:
		r.config.Backlog.Record(backlog.Acknowledged, lane, r.config.Clock.Now())
		return true
	case errors.Is(err, queue.ErrLeaseLost):
		r.config.Logger.Warn("intake lease lost", "lane", lane, "id", id)
	case ctx.Err() != nil:
		r.giveBack(ctx, lane, item, 0)
	default:
		r.config.Logger.Warn("intake confirm failed", "lane", lane, "id", id)
	}
	return false
}

func (r *Reader) giveBack(ctx context.Context, lane delivery.Lane, item queue.Taken, pause time.Duration) {
	call, cancel := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
	defer cancel()
	if ctx.Err() != nil {
		pause = 0
	}
	if item.GiveBack(call, pause) != nil {
		r.config.Logger.Warn("intake give back failed", "lane", lane)
	}
}
