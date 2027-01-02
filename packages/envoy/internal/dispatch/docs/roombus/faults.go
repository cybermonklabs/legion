//go:build testhooks

package roombus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

// FaultSettings is what a test build breaks on purpose. DropLegacy names Postgres channels,
// RereadOff switches off every reread, RereadTicksOff leaves only the rereads that something asks
// for, and OutageRenewalOff keeps a process that is cut off from repeating its outage marks: the bus
// applies none of the four, its owner does.
type FaultSettings struct {
	DropSent         []Kind   `json:"drop_sent,omitempty"`
	DropReceived     []Kind   `json:"drop_received,omitempty"`
	Hold             []Kind   `json:"hold,omitempty"`
	DropLegacy       []string `json:"drop_legacy,omitempty"`
	RereadOff        bool     `json:"reread_off,omitempty"`
	RereadTicksOff   bool     `json:"reread_ticks_off,omitempty"`
	OutageRenewalOff bool     `json:"outage_renewal_off,omitempty"`
	OwnerClosed      bool     `json:"owner_closed,omitempty"`
}

// FaultState is the settings in force and the number of messages that a Hold keeps from being sent.
type FaultState struct {
	FaultSettings
	Held int `json:"held"`
}

// Faults holds the faults of one Bus. A nil *Faults has none.
type Faults struct {
	mu       sync.Mutex
	settings FaultSettings
	changed  func()
	unread   chan struct{}
}

// NewFaults starts with settings, as Set takes them.
func NewFaults(settings FaultSettings) (*Faults, error) {
	f := &Faults{changed: func() {}, unread: make(chan struct{}, 1)}
	if err := f.Set(settings); err != nil {
		return nil, err
	}
	return f, nil
}

// Set replaces every setting. A query or an owner message cannot be held, since its asker waits.
func (f *Faults) Set(settings FaultSettings) error {
	for _, kind := range settings.Hold {
		if !slices.Contains(publishedKinds, kind) {
			return fmt.Errorf("roombus: a fault holds kind %q, want one of %q", kind, publishedKinds)
		}
	}
	for _, kind := range slices.Concat(settings.DropSent, settings.DropReceived) {
		if !slices.Contains(everyKind, kind) {
			return fmt.Errorf("roombus: a fault drops kind %q, want one of %q", kind, everyKind)
		}
	}
	f.mu.Lock()
	f.settings = settings
	changed := f.changed
	f.mu.Unlock()
	changed()
	return nil
}

// DropsLegacy reports whether what arrives on a Postgres channel is to be dropped.
func (f *Faults) DropsLegacy(channel string) bool {
	return slices.Contains(f.read().DropLegacy, channel)
}

// RereadOff reports whether every reread is to stay off.
func (f *Faults) RereadOff() bool { return f.read().RereadOff }

// AroundLegacy gives back a function that hands heard each payload of a Postgres channel, but for
// those that arrive while DropsLegacy names the channel.
func (f *Faults) AroundLegacy(channel string, heard func(payload string)) func(payload string) {
	return func(payload string) {
		if !f.DropsLegacy(channel) {
			heard(payload)
		}
	}
}

// AroundReread gives back a function that runs reread, but for the times that RereadOff is set.
func (f *Faults) AroundReread(reread func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if f.RereadOff() {
			return nil
		}
		return reread(ctx)
	}
}

// AroundRereadTick gives back a function that runs reread, but for the times that RereadTicksOff is
// set.
func (f *Faults) AroundRereadTick(reread func()) func() {
	return func() {
		if !f.read().RereadTicksOff {
			reread()
		}
	}
}

// OutageRenewal gives back how long a process that is cut off waits before it repeats its outage
// marks: every, or 0 for never while OutageRenewalOff is set.
func (f *Faults) OutageRenewal(every time.Duration) time.Duration {
	if f.read().OutageRenewalOff {
		return 0
	}
	return every
}

var errDroppedByFault = errors.New("a fault drops this kind of message")

func (f *Faults) aroundRequest(ctx context.Context, kind Kind, request func() error) func() error {
	if !f.dropsSent(kind) {
		return request
	}
	return func() error {
		<-ctx.Done()
		return ctx.Err()
	}
}

func (f *Faults) aroundSend(send func(outgoing)) func(outgoing) {
	return func(message outgoing) {
		if !f.dropsSent(message.kind) {
			send(message)
		}
	}
}

func (f *Faults) afterReceive(kind Kind, err error) error {
	if err == nil && f.dropsReceived(kind) {
		return errDroppedByFault
	}
	return err
}

func (f *Faults) holds(kind Kind) bool { return slices.Contains(f.read().Hold, kind) }

func (f *Faults) dropsSent(kind Kind) bool { return slices.Contains(f.read().DropSent, kind) }

func (f *Faults) dropsReceived(kind Kind) bool { return slices.Contains(f.read().DropReceived, kind) }

func (f *Faults) read() FaultSettings {
	if f == nil {
		return FaultSettings{}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.settings
}

func (f *Faults) attach(b *Bus) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed = func() {
		b.mu.Lock()
		b.startSendingLocked()
		b.mu.Unlock()
		signal(f.unread)
	}
}

func (f *Faults) changes() <-chan struct{} {
	if f == nil {
		return nil
	}
	return f.unread
}

// FaultState is the faults in force and what they hold back.
func (b *Bus) FaultState() FaultState {
	state := FaultState{FaultSettings: b.faults.read()}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, message := range b.queue {
		if slices.Contains(state.Hold, message.kind) {
			state.Held++
		}
	}
	return state
}

func (r *reception) applyOwnerFault(ctx context.Context) {
	owner := r.open[KindOwner]
	closed := r.faults.read().OwnerClosed
	var err error
	switch {
	case closed && owner != nil:
		delete(r.open, KindOwner)
		err = owner.Close()
	case !closed && owner == nil:
		err = r.subscribe(ctx, KindOwner)
	}
	if err != nil {
		r.logger.Error("dispatch: apply the fault of the room bus's owner subscription; the next pass tries again", "error", err)
	}
}
