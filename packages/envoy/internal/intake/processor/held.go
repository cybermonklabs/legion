package processor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/lease"
)

func (p *Processor) openHeld() error {
	store, err := held.Open(p.buckets.held, p.config.Clock, held.WithLogger(p.config.Logger.Slog()))
	if err != nil {
		return err
	}
	l, err := lease.New(lease.Config{State: p.buckets.state.Legacy(), Name: held.LeaseName, Holder: p.config.Holder, Term: held.LeaseTerm, Clock: p.config.Clock})
	if err != nil {
		return err
	}
	timer, err := held.NewTimer(held.TimerConfig{
		Store: store, Lease: l, Clock: p.config.Clock, Logger: p.config.Logger.Slog(), Metrics: p.config.Metrics,
		Publish: p.publishHeld, DeleteObject: p.bodies.Delete,
		Processed: func(d delivery.Delivery) {
			p.processed.Inc([2]string{"route", string(d.Route)}, [2]string{"outcome", Processed})
		},
	})
	if err != nil {
		return err
	}
	p.heldStore, p.heldTimer = store, timer
	return nil
}

// HeldRecords is the admin adapter's complete consumer-free, leader-answered
// listing. It does not populate or hold the scheduler index's refresh lock.
func (p *Processor) HeldRecords(ctx context.Context) ([]held.Record, error) {
	return p.heldStore.List(ctx)
}

// publishHeld uses the stored delivery's mapping and publication path, but never
// re-holds or acknowledges a durable. The timer owns its record's conditional
// update/delete and purges its body only after the record no longer names it.
func (p *Processor) publishHeld(ctx context.Context, d delivery.Delivery) error {
	p.ciMu.RLock()
	defer p.ciMu.RUnlock()
	if d.Object != "" {
		body, err := p.bodies.Objects().GetBytes(d.Object, nats.Context(ctx))
		if errors.Is(err, nats.ErrObjectNotFound) {
			p.processed.Inc([2]string{"route", string(d.Route)}, [2]string{"outcome", BodyAbsent})
			p.config.Logger.Error("intake held body absent", slog.String("delivery", d.SenderID), slog.String("route", string(d.Route)), slog.String("object", d.Object))
			return held.ErrBodyAbsent
		}
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		if int64(len(body)) != d.Size || hex.EncodeToString(sum[:]) != d.Digest {
			return fmt.Errorf("intake held: object %s does not match its delivery's size and digest", d.Object)
		}
		d.Body = body
	}
	var payload map[string]any
	if err := json.Unmarshal(d.Body, &payload); err != nil {
		return err
	}
	h := handling{p: p, route: d.Route, ci: p.ci}
	var refusal, err error
	if d.Route == delivery.Slack {
		refusal, err = h.slack(ctx, d, payload)
	} else {
		refusal, err = h.github(ctx, d, payload)
	}
	return errors.Join(refusal, err)
}

func (p *Processor) heldBucketFull(route delivery.Route, err error, newDelivery bool) {
	p.storeFull.Inc([2]string{"store", bus.IntakeHeldBucket})
	p.fullMu.Lock()
	first := !p.fullStores[bus.IntakeHeldBucket]
	p.fullStores[bus.IntakeHeldBucket] = true
	if newDelivery {
		p.heldFull[route]++
	}
	bound := p.routeBounds[route]
	stopped := newDelivery && bound > 0 && p.heldFull[route] >= bound
	p.fullMu.Unlock()
	if first {
		p.config.Logger.Error(StoreFullLine, slog.String("store", bus.IntakeHeldBucket), slog.String("route", string(route)), slog.String("error", err.Error()),
			slog.String("action", "route stops once its unacknowledged bound fills; all deliveries remain stored"), slog.Int("unacknowledged_bound", bound))
	}
	if stopped {
		p.config.Logger.Warn("intake route stopped: held bucket full", slog.String("store", bus.IntakeHeldBucket), slog.String("route", string(route)), slog.Int("unacknowledged_bound", bound))
	}
}

// Reasons are bounded metric labels; the publish alert retains the full error.
func heldReason(err error) string {
	switch {
	case errors.Is(err, bus.ErrPublishDenied):
		return held.ReasonPublishDenied
	case errors.Is(err, bus.ErrTooLarge):
		return held.ReasonTooLarge
	case errors.Is(err, bus.ErrInvalidSubject):
		return held.ReasonInvalidSubject
	default:
		return held.ReasonRefused
	}
}
