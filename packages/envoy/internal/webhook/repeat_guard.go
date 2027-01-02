package webhook

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

const (
	repeatLease       = time.Minute
	repeatSettleLimit = time.Second
	repeatClaimed     = "claimed"
	repeatHandled     = "handled"
	repeatRetryable   = "retryable"
)

var errRepeatActive = errors.New("delivery already in progress")

// RepeatGuard keeps authenticated delivery IDs and private CI publication IDs in a shared KV bucket.
type RepeatGuard struct {
	open   func(context.Context) (bus.KeyValue, error)
	now    func() time.Time
	settle clock.Clock
}

// RepeatGuardOption changes how a RepeatGuard is made.
type RepeatGuardOption func(*RepeatGuard)

// WithSettleClock sets the clock that limits the write with which a delivery ends its claim.
func WithSettleClock(c clock.Clock) RepeatGuardOption {
	return func(g *RepeatGuard) { g.settle = c }
}

// NewRepeatGuard uses the current connection's binding of the 72-hour bucket for each delivery attempt.
func NewRepeatGuard(open func(context.Context) (bus.KeyValue, error), opts ...RepeatGuardOption) *RepeatGuard {
	guard := &RepeatGuard{open: open, now: time.Now, settle: clock.Real()}
	for _, opt := range opts {
		opt(guard)
	}
	return guard
}

// WithGitHubRepeatGuard enables shared duplicate detection for GitHub deliveries.
func WithGitHubRepeatGuard(guard *RepeatGuard) GitHubOption {
	return func(o *githubOptions) { o.repeatGuard = guard }
}

// WithSlackRepeatGuard enables shared duplicate detection for Slack events.
func WithSlackRepeatGuard(guard *RepeatGuard) HandlerOption {
	return func(w *handlerWaits) { w.repeatGuard = guard }
}

func repeatKey(provider, delivery string) string {
	return fmt.Sprintf("%s.%x", provider, sha256.Sum256([]byte(delivery)))
}

type repeatClaim struct {
	kv                  bus.KeyValue
	key                 string
	rev                 uint64
	ciIDs               ciPublishIDs
	settle              clock.Clock
	completionAttempted bool
}

func (g *RepeatGuard) acquire(ctx context.Context, key string, proposed ciPublishIDs) (*repeatClaim, error) {
	kv, err := g.open(ctx)
	if err != nil {
		return nil, err
	}
	for ctx.Err() == nil {
		var rev uint64
		ids := proposed
		entry, err := kv.GetFromLeader(ctx, key)
		switch {
		case errors.Is(err, nats.ErrKeyNotFound):
		case err != nil:
			return nil, err
		default:
			rev = entry.Revision()
			state, encoded, hasIDs := strings.Cut(string(entry.Value()), " ")
			if hasIDs {
				copyID, receiptID, ok := strings.Cut(encoded, " ")
				if !ok || copyID == "" || receiptID == "" {
					return nil, errors.New("invalid webhook repeat publication IDs")
				}
				ids = ciPublishIDs{copyID: copyID, receiptID: receiptID}
			}
			switch state {
			case repeatHandled:
				return nil, nil
			case repeatClaimed:
				if g.now().Before(entry.Created().Add(repeatLease)) {
					return nil, errRepeatActive
				}
			case repeatRetryable:
			default:
				return nil, errors.New("invalid webhook repeat state")
			}
		}
		claimed, err := kv.UpdateWithin(ctx, key, repeatValue(repeatClaimed, ids), rev)
		if bus.IsCASConflict(err) && !bus.WrongLastSequenceAtZero(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &repeatClaim{kv: kv, key: key, rev: claimed, ciIDs: ids, settle: g.settle}, nil
	}
	return nil, ctx.Err()
}

func repeatValue(state string, ids ciPublishIDs) []byte {
	if ids.copyID == "" {
		return []byte(state)
	}
	return []byte(state + " " + ids.copyID + " " + ids.receiptID)
}

func (g *RepeatGuard) begin(ctx context.Context, line *webhookLine, scope, delivery string, ids ciPublishIDs) (*repeatClaim, bool) {
	if g == nil {
		return nil, true
	}
	claim, err := g.acquire(ctx, repeatKey(scope, delivery), ids)
	if err != nil {
		if errors.Is(err, errRepeatActive) {
			if writer, ok := webhookResponseWriter[interface{ MarkWebhookUncounted(int) }](line); ok {
				writer.MarkWebhookUncounted(http.StatusServiceUnavailable)
			}
		} else {
			log.Printf("%s webhook repeat claim failed: %v", line.route, err)
		}
		answerFailure(line, err, http.StatusServiceUnavailable, "service unavailable")
		return nil, false
	}
	if claim == nil {
		line.duplicate = true
	}
	return claim, true
}

func webhookResponseWriter[T any](w http.ResponseWriter) (T, bool) {
	for {
		marker, ok := w.(T)
		if ok {
			return marker, true
		}
		wrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return marker, false
		}
		w = wrapper.Unwrap()
	}
}

func (c *repeatClaim) markHandled(ctx context.Context) error {
	c.completionAttempted = true
	ctx, cancel := c.settlementContext(ctx)
	defer cancel()
	_, err := c.kv.UpdateWithin(ctx, c.key, []byte(repeatHandled), c.rev)
	return err
}

func (c *repeatClaim) answer(ctx context.Context, line *webhookLine) {
	if c != nil {
		if err := c.markHandled(ctx); err != nil {
			log.Printf("%s webhook repeat settlement failed: %v", line.route, err)
			answerFailure(line, err, http.StatusServiceUnavailable, "service unavailable")
			return
		}
	}
	webhookOK(line)
}

func (c *repeatClaim) release(ctx context.Context) {
	if c == nil || c.completionAttempted {
		return
	}
	ctx, cancel := c.settle.WithTimeout(context.WithoutCancel(ctx), repeatSettleLimit)
	defer cancel()
	if _, err := c.kv.UpdateWithin(ctx, c.key, repeatValue(repeatRetryable, c.ciIDs), c.rev); err != nil && !bus.IsCASConflict(err) {
		log.Printf("webhook repeat release failed: %v", err)
	}
}

func (c *repeatClaim) settlementContext(ctx context.Context) (context.Context, context.CancelFunc) {
	settling, cancel := c.settle.WithTimeout(context.WithoutCancel(ctx), repeatSettleLimit)
	before, ok := ctx.Deadline()
	if !ok {
		return settling, cancel
	}
	bounded, stop := context.WithDeadline(settling, before)
	return bounded, func() {
		stop()
		cancel()
	}
}

func webhookOK(w http.ResponseWriter) {
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

func webhookUncountedOK(w http.ResponseWriter) {
	if writer, ok := webhookResponseWriter[interface{ MarkWebhookUncounted(int) }](w); ok {
		writer.MarkWebhookUncounted(http.StatusOK)
	}
	webhookOK(w)
}
