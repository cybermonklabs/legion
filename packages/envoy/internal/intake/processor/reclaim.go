package processor

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/pending"
)

// Reclaim lists the body store and deletes an unreferenced object only after
// this process has known it for ReclaimAge. Now retains Go's monotonic reading;
// neither a stored timestamp nor another process's listing starts that hour.
// The two stream-committed fences, not an absent read, authorize the delete.
func (p *Processor) Reclaim(ctx context.Context) (int, error) {
	return p.reclaim(ctx, p.bodies, p.firstListed, p.fenceObject)
}

// ReclaimPending lists the pending body store and deletes a pending body that no pending copy
// names only after this process has known it for ReclaimAge, as Reclaim does for the body store,
// and only through the pending fence (fencePendingBody).
func (p *Processor) ReclaimPending(ctx context.Context) (int, error) {
	return p.reclaim(ctx, p.pendingBodies, p.pendingListed, p.fencePendingBody)
}

// reclaim is one pass of the reclaim over store, firstListed being the first listing of each of
// its objects by this process, and fence the fences that authorize a delete of one.
func (p *Processor) reclaim(ctx context.Context, store *bodies.Store, firstListed map[string]time.Time, fence func(context.Context, string) (bool, error)) (int, error) {
	p.reclaimMu.Lock()
	defer p.reclaimMu.Unlock()

	objects, err := store.Objects().List(nats.Context(ctx), nats.ListObjectsShowDeleted())
	if err != nil && !errors.Is(err, nats.ErrNoObjectsFound) {
		return 0, fmt.Errorf("intake reclaim: list bodies: %w", err)
	}
	now := p.config.Clock.Now()
	listed := make(map[string]bool, len(objects))
	var deleted int
	var failures error
	for _, object := range objects {
		listed[object.Name] = true
		first, known := firstListed[object.Name]
		if !known {
			firstListed[object.Name] = now
		}
		// Delete markers are not bodies. Purging one also completes an old
		// marker-first delete that stopped before purging its chunks.
		if !object.Deleted && (!known || now.Sub(first) < ReclaimAge) {
			continue
		}
		if !object.Deleted {
			free, err := fence(ctx, object.Name)
			if err != nil {
				failures = errors.Join(failures, fmt.Errorf("intake reclaim: fence %s: %w", object.Name, err))
				continue
			}
			if !free {
				continue
			}
		}
		// Delete also removes a meta record whose chunks a stopped delete
		// already purged. It never writes into a possibly full body store.
		if err := store.Delete(ctx, object.Name); err != nil {
			failures = errors.Join(failures, err)
			continue
		}
		delete(firstListed, object.Name)
		deleted++
	}
	for name := range firstListed {
		if !listed[name] {
			delete(firstListed, name)
		}
	}
	return deleted, failures
}

// fenceObject reads the attempt's delivery before its sender's held key, since
// holding precedes acknowledgement. A failed or stale read cannot grant a
// delete: the delivery and held streams must each commit the guarded publish.
func (p *Processor) fenceObject(ctx context.Context, name string) (bool, error) {
	parts := strings.Split(name, ".")
	if len(parts) != 4 || (delivery.Route(parts[0]) != delivery.GitHub && delivery.Route(parts[0]) != delivery.Slack) {
		return false, fmt.Errorf("not a body attempt name: %q", name)
	}
	attempt := strings.TrimSuffix(delivery.Filter(delivery.Route(parts[0])), ">") + parts[1] + "." + parts[3]
	_, err := p.config.Bus.JS().GetLastMsg(bus.IntakeDeliveriesStream, attempt, nats.Context(ctx))
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return false, err
	}
	key := parts[0] + "." + parts[1]
	named, revision, err := p.heldStore.NamesObject(ctx, key, name)
	if err != nil || named {
		return false, err
	}
	if err := p.reclaimFence(ctx, bus.IntakeDeliveriesStream, bus.IntakeDeliveryFenceSubject, attempt, 0); err != nil {
		return false, err
	}
	heldSubject := "$KV." + bus.IntakeHeldBucket + "."
	if err := p.reclaimFence(ctx, "KV_"+bus.IntakeHeldBucket, heldSubject+bus.IntakeHeldFenceKey, heldSubject+key, revision); err != nil {
		return false, err
	}
	return true, nil
}

// fencePendingBody reads the pending stream's copy that the pending body name, of the form
// github.<token>.<digest>.<attempt>.<copy>, belongs to: the last message of the copy's own subject,
// with the leader's message get. A copy there names the body, which stays. Where none is, only the
// pending fence authorizes the delete: a publish on the pending stream's fence subject, which its
// durable's filter does not take, expecting last sequence 0 on the copy's subject. A copy stored
// after the fence, from a write that timed out, finds its body gone (pending.BodyAbsent).
func (p *Processor) fencePendingBody(ctx context.Context, name string) (bool, error) {
	parts := strings.Split(name, ".")
	if len(parts) != 5 || delivery.Route(parts[0]) != delivery.GitHub {
		return false, fmt.Errorf("not a pending body name: %q", name)
	}
	copySubject := pending.Subject(parts[1], parts[3], parts[4])
	_, err := p.config.Bus.JS().GetLastMsg(bus.IntakeCIPendingStream, copySubject, nats.Context(ctx))
	if err == nil {
		return false, nil
	}
	if !errors.Is(err, nats.ErrMsgNotFound) {
		return false, err
	}
	if err := p.reclaimFence(ctx, bus.IntakeCIPendingStream, bus.IntakeCIPendingFenceSubject, copySubject, 0); err != nil {
		return false, err
	}
	return true, nil
}

// reclaimFence publishes on a subject distinct from the guarded subject. The
// interest stream drops its fence, but only after checking the condition in its
// replicated log. The held bucket retains exactly one fence value (history 1).
func (p *Processor) reclaimFence(ctx context.Context, stream, subject, guarded string, revision uint64) error {
	msg := nats.NewMsg(subject)
	msg.Header.Set(nats.ExpectedStreamHdr, stream)
	msg.Header.Set(nats.ExpectedLastSubjSeqHdr, strconv.FormatUint(revision, 10))
	msg.Header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, guarded)
	ack, err := p.config.Bus.JS().PublishMsg(msg, nats.Context(ctx))
	if err != nil {
		return err
	}
	if ack == nil || ack.Stream != stream || ack.Sequence == 0 {
		return fmt.Errorf("no committed fence acknowledgement from %s", stream)
	}
	return nil
}

// runReclaim reclaims both body stores at start and once each ReclaimInterval.
func (p *Processor) runReclaim(ctx context.Context) {
	timer := p.config.Clock.NewTimer(ReclaimInterval)
	defer timer.Stop()
	for {
		for _, pass := range []func(context.Context) (int, error){p.Reclaim, p.ReclaimPending} {
			if _, err := pass(ctx); err != nil && ctx.Err() == nil {
				p.config.Logger.Warn("intake reclaim failed", slog.String("error", err.Error()))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-timer.C():
			timer.Reset(ReclaimInterval)
		}
	}
}
