package store

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// Hold is a renewable hold whose take, renewal and release run through the classed Pool.
// Its storage-free lifecycle uses the same deadlines and renewal schedule as duty.Hold.
type Hold struct {
	pool      *Pool
	name      string
	holder    uuid.UUID
	ttl       float64
	lifecycle duty.HoldLifecycle
}

// TryHold takes name for holder, returning nil, nil when another holder holds it live or the
// compare-token fence refuses it. ctx bounds the take alone; Release stops and joins renewals.
// Each statement runs through Pool.Exec with its normal statement and attempt observation.
func (p *Pool) TryHold(ctx context.Context, name string, holder uuid.UUID, opts duty.HoldOptions) (*Hold, error) {
	var err error
	opts, err = duty.ValidateHoldOptions(name, opts)
	if err != nil {
		return nil, err
	}
	sent := opts.Clock.Now()
	tag, err := p.Exec(ctx, duty.HoldTakeSQL, name, holder, opts.Token, opts.TTL.Seconds(), opts.CompareToken, uuid.New())
	if err != nil {
		return nil, fmt.Errorf("take hold %q: %w", name, err)
	}
	if tag.RowsAffected() == 0 {
		return nil, nil
	}
	h := &Hold{
		pool:   p,
		name:   name,
		holder: holder,
		ttl:    opts.TTL.Seconds(),
	}
	h.lifecycle.Start(name, opts, sent)
	go h.renew()
	return h, nil
}

// Lost closes when the hold's loss deadline passes, its renewal loses ownership or it is released.
func (h *Hold) Lost() <-chan struct{} { return h.lifecycle.Lost() }

// Deadline returns the hold's current send-time loss deadline on its configured clock.
func (h *Hold) Deadline() time.Time { return h.lifecycle.Deadline() }

// Release stops and joins renewal before deleting this holder's row and notifying standbys in
// one statement. A row taken by another holder is left alone and sends no notification.
func (h *Hold) Release(ctx context.Context) error {
	h.lifecycle.Stop()
	if _, err := h.pool.Exec(ctx, duty.HoldReleaseSQL, h.name, h.holder); err != nil {
		return fmt.Errorf("release hold %q: %w", h.name, err)
	}
	return nil
}

func (h *Hold) renew() {
	defer h.lifecycle.RenewalsDone()
	for {
		bounded, sent, ok := h.lifecycle.NextRenewal()
		if !ok {
			return
		}
		tag, err := h.pool.Exec(bounded, duty.HoldRenewSQL, h.name, h.holder, h.ttl)
		h.lifecycle.Renewed(sent, tag.RowsAffected(), err)
	}
}
