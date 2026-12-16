// Package safedeletehooks holds the switches a test turns off one check of a document's safe
// delete with, or slows the store with, to show what that check stops. cmd/dispatch builds one
// Switches for a server with its test hooks on (DISPATCH_TEST_HOOKS=1), and hands the same one to
// the API and to the document service; a test sets it through PUT
// /api/v1/artifacts/_test/safe-delete. Production builds none: a nil *Switches reads every check on
// and no store delay.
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
	storeDelay          atomic.Int64
}

// Settings is every switch at once, with the names PUT /api/v1/artifacts/_test/safe-delete takes.
// Its zero value is production's: every check on and no store delay.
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
	// StoreDelayMS is how long, in milliseconds, each store of a room's edits waits before it
	// runs.
	StoreDelayMS int64 `json:"store_delay_ms"`
}

// Set makes s hold settings, every switch at once, so a member settings leaves out turns its check
// back on. s is a test's switches, never production's nil.
func (s *Switches) Set(settings Settings) {
	s.capabilityCheckOff.Store(settings.CapabilityCheckOff)
	s.deleteCountFenceOff.Store(settings.DeleteCountFenceOff)
	s.earlierPageListsOff.Store(settings.EarlierPageListsOff)
	s.eventOmissionOff.Store(settings.EventOmissionOff)
	s.storeDelay.Store(int64(time.Duration(settings.StoreDelayMS) * time.Millisecond))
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

// StoreDelay is how long each store of a room's edits waits before it runs
// (Settings.StoreDelayMS): none for production's nil.
func (s *Switches) StoreDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.storeDelay.Load())
}
