package processor

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/admission"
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
		Admit: func(ctx context.Context, route delivery.Route, due time.Time, key string) (held.Admission, error) {
			return p.admission.Gate(route, admission.Held).Queue(ctx, due, key)
		},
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

// HeldRecords returns a complete consumer-free, leader-answered listing for callers
// and tests that want a slice; the admin handler streams through VisitHeldRecords.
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
			p.config.Logger.Error("intake held body absent", slog.String("delivery", receiptLabel(d)), slog.String("route", string(d.Route)), slog.String("object", d.Object))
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
	if p.afterBodyRead != nil {
		p.afterBodyRead(ctx, admission.Held, d)
	}
	payload, err := decodeBody(d)
	if err != nil {
		return err
	}
	h := handling{p: p, route: d.Route, ci: p.ci, materialized: func() {
		d.Body = nil
		held.ReleaseMaterialization(ctx)
	}}
	var refusal error
	if d.Route == delivery.Slack {
		refusal, err = h.slack(ctx, d, payload)
	} else {
		refusal, err = h.github(ctx, d, payload)
	}
	return errors.Join(refusal, err)
}

func (p *Processor) heldBucketFull(route delivery.Route, err error, newDelivery bool, msgSize int) {
	p.storeFull.Inc([2]string{"store", bus.IntakeHeldBucket})
	p.fullMu.Lock()
	first := !p.fullStores[bus.IntakeHeldBucket]
	p.fullStores[bus.IntakeHeldBucket] = true
	if newDelivery {
		p.heldFull[route]++
		p.heldFullBytes[route] += msgSize
	}
	bound := p.routeBounds[route]
	byteBound := p.routeByteBounds[route]
	stopped := newDelivery && ((bound > 0 && p.heldFull[route] >= bound) || (byteBound > 0 && byteBound-p.heldFullBytes[route] < prefetchFloor))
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
