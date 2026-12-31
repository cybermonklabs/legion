//go:build testhooks

package roombus

import (
	"context"
	"fmt"
	"slices"
	"sync"
)

// FaultSettings is what a test build breaks on purpose. DropLegacy names Postgres channels,
// RereadOff switches off every reread, RereadTicksOff leaves only the rereads that something asks
// for, and OutageRenewalOff keeps a process that is cut off from repeating its outage marks: the bus
// applies none of the four, its owner reads them.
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

// RereadTicksOff reports whether the reread that comes with each interval is to stay off.
func (f *Faults) RereadTicksOff() bool { return f.read().RereadTicksOff }

// OutageRenewalOff reports whether the outage marks of a process that is cut off are to stay
// unrepeated.
func (f *Faults) OutageRenewalOff() bool { return f.read().OutageRenewalOff }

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

func (r *reception) applyOwnerFault(ctx context.Context) error {
	owner := r.open[KindOwner]
	closed := r.faults.read().OwnerClosed
	switch {
	case closed && owner != nil:
		delete(r.open, KindOwner)
		return owner.Close()
	case !closed && owner == nil:
		return r.subscribe(ctx, KindOwner)
	}
	return nil
}
