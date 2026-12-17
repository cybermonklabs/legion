// Package safedeletehooks holds the switches a test turns off one check of a document's safe
// delete with, or slows, pauses or fails a step with, to show what that check stops. cmd/dispatch
// builds one Switches for a server with its test hooks on (DISPATCH_TEST_HOOKS=1), and hands the
// same one to the API and to the document service; a test sets it through PUT
// /api/v1/artifacts/_test/safe-delete. Production builds none: a nil *Switches reads every check
// on, no delay, no pause and no failure.
package safedeletehooks

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

// Switches is one server's switches. Each is read on its own, as the code it steers reads it.
type Switches struct {
	capabilityCheckOff  atomic.Bool
	deleteCountFenceOff atomic.Bool
	generationCheckOff  atomic.Bool
	failNextAppend      atomic.Pointer[string]
	storeDelay          atomic.Int64
	observerDelay       atomic.Int64
	holdOffArtifact     atomic.Pointer[string]
	settlementPause     atomic.Pointer[string]
	parkedAppendPause   atomic.Pointer[string]
	earlierPage4410     atomic.Bool
	// pauseMu guards pauseMoved, which Set closes and drops each time it runs, so a settlement or
	// an appender paused on a switch (awaitUnnamed) reads it again.
	pauseMu    sync.Mutex
	pauseMoved chan struct{}
}

// Settings is every switch at once, with the names PUT /api/v1/artifacts/_test/safe-delete takes.
// Its zero value is production's: every check on, no delay and no failure.
type Settings struct {
	// CapabilityCheckOff stops the refusal of an earlier page's document socket to a document
	// whose count of deletes is above 0.
	CapabilityCheckOff bool `json:"capability_check_off"`
	// DeleteCountFenceOff stops the close of a document socket whose count of deletes is below the
	// document's.
	DeleteCountFenceOff bool `json:"delete_count_fence_off"`
	// GenerationCheckOff stops the refusal of a write of caller content that names a count of
	// deletes other than the document's.
	GenerationCheckOff bool `json:"generation_check_off"`
	// FailNextAppend is the id of the one document whose next append of its room's edits to the
	// store fails, once; empty fails none.
	FailNextAppend string `json:"fail_next_append"`
	// StoreDelayMS is how long, in milliseconds, each store of a room's edits waits before it
	// runs.
	StoreDelayMS int64 `json:"store_delay_ms" minimum:"0"`
	// ObserverDelayMS is how long, in milliseconds, a room's persistence observer waits after the
	// room applies an update.
	ObserverDelayMS int64 `json:"observer_delay_ms" minimum:"0"`
	// HoldOffArtifact is the id of the one document whose sockets receive each document message
	// without waiting for its edits to be stored; empty holds every document.
	HoldOffArtifact string `json:"hold_off_artifact"`
	// SettlementCommitPause is the id of the one document whose settlements, and block-id
	// backfills, wait once the repair they write is in the room and sent to its sockets, before
	// their transaction commits, until the switch no longer names it; empty pauses none.
	SettlementCommitPause string `json:"settlement_commit_pause"`
	// ParkedAppendPause is the id of the one document whose room's appender of parked bytes waits
	// once it has taken its batch, before it appends, until the switch no longer names it; empty
	// pauses none.
	ParkedAppendPause string `json:"parked_append_pause"`
	// EarlierPageClose4410 closes an earlier page's document socket with 4410, the code a page
	// with the document-delete capability is closed with, where a delete closes the document's
	// room, in place of the 4412 that keeps an earlier page's editor.
	EarlierPageClose4410 bool `json:"earlier_page_close_4410"`
}

// Set replaces every switch with settings, so a member settings leaves out turns its check back on.
// Each switch is stored on its own, so a reader that runs during Set can see some switches changed
// and others not: set them while no check they steer runs. s is a test's switches, never
// production's nil.
func (s *Switches) Set(settings Settings) {
	s.capabilityCheckOff.Store(settings.CapabilityCheckOff)
	s.deleteCountFenceOff.Store(settings.DeleteCountFenceOff)
	s.generationCheckOff.Store(settings.GenerationCheckOff)
	s.failNextAppend.Store(&settings.FailNextAppend)
	s.storeDelay.Store(int64(time.Duration(settings.StoreDelayMS) * time.Millisecond))
	s.observerDelay.Store(int64(time.Duration(settings.ObserverDelayMS) * time.Millisecond))
	s.holdOffArtifact.Store(&settings.HoldOffArtifact)
	s.earlierPage4410.Store(settings.EarlierPageClose4410)
	s.pauseMu.Lock()
	defer s.pauseMu.Unlock()
	s.settlementPause.Store(&settings.SettlementCommitPause)
	s.parkedAppendPause.Store(&settings.ParkedAppendPause)
	if s.pauseMoved != nil {
		close(s.pauseMoved)
		s.pauseMoved = nil
	}
}

// CapabilityCheckOn reports whether an earlier page's document socket is refused for a document
// whose count of deletes is above 0 (Settings.CapabilityCheckOff).
func (s *Switches) CapabilityCheckOn() bool { return s == nil || !s.capabilityCheckOff.Load() }

// DeleteCountFenceOn reports whether a document socket behind the document's count of deletes is
// closed (Settings.DeleteCountFenceOff).
func (s *Switches) DeleteCountFenceOn() bool { return s == nil || !s.deleteCountFenceOff.Load() }

// GenerationCheckOn reports whether a write of caller content that names a count of deletes other
// than the document's is refused (Settings.GenerationCheckOff).
func (s *Switches) GenerationCheckOn() bool { return s == nil || !s.generationCheckOff.Load() }

// FailNextAppend reports whether the append of the document artifactID's edits that asks is to
// fail (Settings.FailNextAppend). Only the first append of the document the switch names to ask
// after it is set is answered true, and the switch names none once it has been; another
// document's append leaves it set. Never for production's nil.
func (s *Switches) FailNextAppend(artifactID string) bool {
	if s == nil {
		return false
	}
	armed := s.failNextAppend.Load()
	return armed != nil && *armed != "" && *armed == artifactID && s.failNextAppend.CompareAndSwap(armed, nil)
}

// StoreDelay is how long each store of a room's edits waits before it runs
// (Settings.StoreDelayMS): none for production's nil.
func (s *Switches) StoreDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.storeDelay.Load())
}

// ObserverDelay is how long a room's persistence observer waits after the room applies an update
// (Settings.ObserverDelayMS): none for production's nil.
func (s *Switches) ObserverDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.observerDelay.Load())
}

// HoldOn reports whether the sockets of the document artifactID wait for its edits to be stored
// before they receive a document message (Settings.HoldOffArtifact): every document but the one
// the switch names, and every document for production's nil.
func (s *Switches) HoldOn(artifactID string) bool {
	if s == nil {
		return true
	}
	off := s.holdOffArtifact.Load()
	return off == nil || *off == "" || *off != artifactID
}

// EarlierPageClosedWith4410 reports whether a delete's close of its document's room closes an
// earlier page's socket with 4410 rather than 4412 (Settings.EarlierPageClose4410): never for
// production's nil.
func (s *Switches) EarlierPageClosedWith4410() bool { return s != nil && s.earlierPage4410.Load() }

// AwaitSettlementCommit waits while the switch names the document artifactID
// (Settings.SettlementCommitPause), or until ctx ends: it returns at once for every other document
// and for production's nil.
func (s *Switches) AwaitSettlementCommit(ctx context.Context, artifactID string) {
	if s == nil {
		return
	}
	s.awaitUnnamed(ctx, &s.settlementPause, artifactID)
}

// AwaitParkedAppend waits while the switch names the document artifactID
// (Settings.ParkedAppendPause), or until ctx ends: it returns at once for every other document and
// for production's nil.
func (s *Switches) AwaitParkedAppend(ctx context.Context, artifactID string) {
	if s == nil {
		return
	}
	s.awaitUnnamed(ctx, &s.parkedAppendPause, artifactID)
}

// awaitUnnamed waits while paused, one of the pauses, names the document artifactID, or until ctx
// ends, reading it again each time Set runs.
func (s *Switches) awaitUnnamed(ctx context.Context, paused *atomic.Pointer[string], artifactID string) {
	for {
		s.pauseMu.Lock()
		named := paused.Load()
		if named == nil || *named == "" || *named != artifactID {
			s.pauseMu.Unlock()
			return
		}
		if s.pauseMoved == nil {
			s.pauseMoved = make(chan struct{})
		}
		moved := s.pauseMoved
		s.pauseMu.Unlock()
		select {
		case <-moved:
		case <-ctx.Done():
			return
		}
	}
}
