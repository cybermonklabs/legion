package roombus

import (
	"fmt"
	"slices"
	"sync"
)

// FaultSettings is what a test build breaks on purpose. DropLegacy names Postgres channels, and
// RereadOff switches off the periodic reread: the bus applies neither, its owner reads both.
type FaultSettings struct {
	DropSent     []Kind   `json:"drop_sent,omitempty"`
	DropReceived []Kind   `json:"drop_received,omitempty"`
	Hold         []Kind   `json:"hold,omitempty"`
	DropLegacy   []string `json:"drop_legacy,omitempty"`
	RereadOff    bool     `json:"reread_off,omitempty"`
	OwnerClosed  bool     `json:"owner_closed,omitempty"`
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
}

// NewFaults starts with settings, as Set takes them.
func NewFaults(settings FaultSettings) (*Faults, error) {
	f := &Faults{changed: func() {}}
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

// RereadOff reports whether the periodic reread is to stay off.
func (f *Faults) RereadOff() bool { return f.read().RereadOff }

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

func (f *Faults) onChange(changed func()) {
	if f == nil {
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.changed = changed
}
