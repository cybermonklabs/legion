// Package safedeletehooks holds the switches a test turns off one check of a document's safe
// delete with, or slows, fails or shortens a step with, to show what that check stops. cmd/dispatch
// builds one Switches for a server with its test hooks on (DISPATCH_TEST_HOOKS=1), and hands the
// same one to the API and to the document service; a test sets it through PUT
// /api/v1/artifacts/_test/safe-delete. Production builds none: a nil *Switches reads every check on,
// no delay, no failure and production's retirement hour.
package safedeletehooks

import (
	"sync/atomic"
	"time"
)

// Switches is one server's switches. Each is read on its own, as the code it steers reads it.
type Switches struct {
	capabilityCheckOff  atomic.Bool
	deleteCountFenceOff atomic.Bool
	earlierPageListsOff atomic.Bool
	eventOmissionOff    atomic.Bool
	generationCheckOff  atomic.Bool
	failNextAppend      atomic.Pointer[string]
	storeDelay          atomic.Int64
	observerDelay       atomic.Int64
	holdOffArtifact     atomic.Pointer[string]
	retiredAfter        atomic.Int64
}

// Settings is every switch at once, with the names PUT /api/v1/artifacts/_test/safe-delete takes.
// Its zero value is production's: every check on, no delay, no failure and production's
// retirement hour.
type Settings struct {
	// CapabilityCheckOff stops the refusal of an earlier page's write of text, and of its document
	// socket, to a document whose count of deletes is above 0.
	CapabilityCheckOff bool `json:"capability_check_off"`
	// DeleteCountFenceOff stops the close of a document socket whose count of deletes is below the
	// document's.
	DeleteCountFenceOff bool `json:"delete_count_fence_off"`
	// EarlierPageListsOff stops an earlier page's reads from answering a deleted document as it
	// stood before the delete.
	EarlierPageListsOff bool `json:"earlier_page_lists_off"`
	// EventOmissionOff stops the omission of the delete and restore events an earlier page cannot
	// draw.
	EventOmissionOff bool `json:"event_omission_off"`
	// GenerationCheckOff stops the refusal of a write of caller content that names a count of
	// deletes other than the document's.
	GenerationCheckOff bool `json:"generation_check_off"`
	// FailNextAppend is the id of the one document whose next append of its room's edits to the
	// store fails, once; empty fails none.
	FailNextAppend string `json:"fail_next_append"`
	// StoreDelayMS is how long, in milliseconds, each store of a room's edits waits before it
	// runs.
	StoreDelayMS int64 `json:"store_delay_ms"`
	// ObserverDelayMS is how long, in milliseconds, a room's persistence observer waits after the
	// room applies an update.
	ObserverDelayMS int64 `json:"observer_delay_ms"`
	// HoldOffArtifact is the id of the one document whose sockets receive each document message
	// without waiting for its edits to be stored; empty holds every document.
	HoldOffArtifact string `json:"hold_off_artifact"`
	// RetirementAfterS is how long, in seconds, the fleet must have served one dashboard build
	// alone before a page of another build is retired, in place of production's hour; 0 keeps the
	// hour.
	RetirementAfterS int64 `json:"retirement_after_s"`
}

// Set makes s hold settings, every switch at once, so a member settings leaves out turns its check
// back on. s is a test's switches, never production's nil.
func (s *Switches) Set(settings Settings) {
	s.capabilityCheckOff.Store(settings.CapabilityCheckOff)
	s.deleteCountFenceOff.Store(settings.DeleteCountFenceOff)
	s.earlierPageListsOff.Store(settings.EarlierPageListsOff)
	s.eventOmissionOff.Store(settings.EventOmissionOff)
	s.generationCheckOff.Store(settings.GenerationCheckOff)
	s.failNextAppend.Store(&settings.FailNextAppend)
	s.storeDelay.Store(int64(time.Duration(settings.StoreDelayMS) * time.Millisecond))
	s.observerDelay.Store(int64(time.Duration(settings.ObserverDelayMS) * time.Millisecond))
	s.holdOffArtifact.Store(&settings.HoldOffArtifact)
	s.retiredAfter.Store(int64(time.Duration(settings.RetirementAfterS) * time.Second))
}

// CapabilityCheckOn reports whether an earlier page's write of text, and its document socket, are
// refused for a document whose count of deletes is above 0 (Settings.CapabilityCheckOff).
func (s *Switches) CapabilityCheckOn() bool { return s == nil || !s.capabilityCheckOff.Load() }

// DeleteCountFenceOn reports whether a document socket behind the document's count of deletes is
// closed (Settings.DeleteCountFenceOff).
func (s *Switches) DeleteCountFenceOn() bool { return s == nil || !s.deleteCountFenceOff.Load() }

// EarlierPageListsOn reports whether an earlier page reads a deleted document as it stood before
// the delete (Settings.EarlierPageListsOff).
func (s *Switches) EarlierPageListsOn() bool { return s == nil || !s.earlierPageListsOff.Load() }

// EventOmissionOn reports whether an earlier page is sent no delete or restore event it cannot draw
// (Settings.EventOmissionOff).
func (s *Switches) EventOmissionOn() bool { return s == nil || !s.eventOmissionOff.Load() }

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

// RetiredAfter is how long the fleet must have served one dashboard build alone before a page of
// another build is retired (Settings.RetirementAfterS): production, the caller's hour, for
// production's nil and for a switch left at 0.
func (s *Switches) RetiredAfter(production time.Duration) time.Duration {
	if s == nil {
		return production
	}
	if after := time.Duration(s.retiredAfter.Load()); after > 0 {
		return after
	}
	return production
}
