//go:build testhooks

// Package safedeletehooks holds the switches a test turns off one check of a document's safe
// delete with, or slows, pauses or fails a step with, to show what that check stops. dispatchd-test
// (cmd/dispatch built with -tags testhooks) builds one Switches, and hands the same one to the API
// and to the document service; a test sets it through PUT
// /api/v1/artifacts/_test/safe-delete. A nil *Switches reads every check on, no delay, no pause and
// no failure, as the production build's struct{} Switches (nohooks.go) always does.
package safedeletehooks

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
)

// Switches is one server's switches. Each is read on its own, as the code it steers reads it.
type Switches struct {
	capabilityCheckOff     atomic.Bool
	deleteCountFenceOff    atomic.Bool
	generationCheckOff     atomic.Bool
	failNextAppend         atomic.Pointer[string]
	storeDelay             atomic.Int64
	observerDelay          atomic.Int64
	holdOffArtifact        atomic.Pointer[string]
	settlementPause        atomic.Pointer[string]
	parkedAppendPause      atomic.Pointer[string]
	earlierPage4410        atomic.Bool
	countCheckOpenFlagOnly atomic.Bool
	pauseMu                sync.Mutex
	pauseMoved             chan struct{}
}

// Settings is every switch at once, with the names PUT /api/v1/artifacts/_test/safe-delete takes.
// Its zero value is a nil Switches' answers: every check on, no delay and no failure.
type Settings struct {
	CapabilityCheckOff     bool   `json:"capability_check_off"`
	DeleteCountFenceOff    bool   `json:"delete_count_fence_off"`
	GenerationCheckOff     bool   `json:"generation_check_off"`
	FailNextAppend         string `json:"fail_next_append"`
	StoreDelayMS           int64  `json:"store_delay_ms" minimum:"0"`
	ObserverDelayMS        int64  `json:"observer_delay_ms" minimum:"0"`
	HoldOffArtifact        string `json:"hold_off_artifact"`
	SettlementCommitPause  string `json:"settlement_commit_pause"`
	ParkedAppendPause      string `json:"parked_append_pause"`
	EarlierPageClose4410   bool   `json:"earlier_page_close_4410"`
	CountCheckOpenFlagOnly bool   `json:"count_check_open_flag_only"`
}

// Set replaces every switch with settings, so a member settings leaves out turns its check back on.
// Each switch is stored on its own, so a reader that runs during Set can see some switches changed
// and others not: set them while no check they steer runs. s is a test's switches, never nil.
func (s *Switches) Set(settings Settings) {
	s.capabilityCheckOff.Store(settings.CapabilityCheckOff)
	s.deleteCountFenceOff.Store(settings.DeleteCountFenceOff)
	s.generationCheckOff.Store(settings.GenerationCheckOff)
	s.failNextAppend.Store(&settings.FailNextAppend)
	s.storeDelay.Store(int64(time.Duration(settings.StoreDelayMS) * time.Millisecond))
	s.observerDelay.Store(int64(time.Duration(settings.ObserverDelayMS) * time.Millisecond))
	s.holdOffArtifact.Store(&settings.HoldOffArtifact)
	s.earlierPage4410.Store(settings.EarlierPageClose4410)
	s.countCheckOpenFlagOnly.Store(settings.CountCheckOpenFlagOnly)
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

// DeleteCountFenceOn reports whether the delete-count fence is on: a socket of a page with the
// document-delete capability that carries a count other than the document's own, or an earlier
// page's socket that carries a lower count, is closed (Settings.DeleteCountFenceOff).
func (s *Switches) DeleteCountFenceOn() bool { return s == nil || !s.deleteCountFenceOff.Load() }

func (s *Switches) CountCheckOpenFlagOnly() bool {
	return s != nil && s.countCheckOpenFlagOnly.Load()
}

// GenerationCheckOn reports whether a write of caller content that names a count of deletes other
// than the document's is refused (Settings.GenerationCheckOff).
func (s *Switches) GenerationCheckOn() bool { return s == nil || !s.generationCheckOff.Load() }

// FailNextAppend reports whether the append of the document artifactID's edits that asks is to
// fail (Settings.FailNextAppend). Only the first append of the document the switch names to ask
// after it is set is answered true, and the switch names none once it has been; another
// document's append leaves it set. Never for a nil Switches.
func (s *Switches) FailNextAppend(artifactID string) bool {
	if s == nil {
		return false
	}
	armed := s.failNextAppend.Load()
	return armed != nil && *armed != "" && *armed == artifactID && s.failNextAppend.CompareAndSwap(armed, nil)
}

var errFailNextAppend = errors.New("the safe-delete switch fail_next_append failed this append")

// BeforeAppend is the error that the append of the document artifactID's edits about to run fails
// with: one where FailNextAppend says so, and nil otherwise.
func (s *Switches) BeforeAppend(artifactID string) error {
	if s.FailNextAppend(artifactID) {
		return errFailNextAppend
	}
	return nil
}

// StoreDelay is how long each store of a room's edits waits before it runs
// (Settings.StoreDelayMS): none for a nil Switches.
func (s *Switches) StoreDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.storeDelay.Load())
}

// AwaitStoreDelay waits StoreDelay on clk, or until ctx ends.
func (s *Switches) AwaitStoreDelay(ctx context.Context, clk clock.Clock) {
	if delay := s.StoreDelay(); delay > 0 {
		_ = clk.Sleep(ctx, delay)
	}
}

// ObserverDelay is how long a room's persistence observer waits after the room applies an update
// (Settings.ObserverDelayMS): none for a nil Switches.
func (s *Switches) ObserverDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.observerDelay.Load())
}

// DelayObserver waits ObserverDelay.
func (s *Switches) DelayObserver() {
	if delay := s.ObserverDelay(); delay > 0 {
		time.Sleep(delay)
	}
}

// HoldOn reports whether the sockets of the document artifactID wait for its edits to be stored
// before they receive a document message (Settings.HoldOffArtifact): every document but the one
// the switch names, and every document for a nil Switches.
func (s *Switches) HoldOn(artifactID string) bool {
	if s == nil {
		return true
	}
	off := s.holdOffArtifact.Load()
	return off == nil || *off == "" || *off != artifactID
}

// AroundHold gives back hold, or a hold that keeps nothing back where HoldOn is off for the document
// artifactID.
func (s *Switches) AroundHold(artifactID string, hold func() <-chan struct{}) func() <-chan struct{} {
	if s.HoldOn(artifactID) {
		return hold
	}
	return func() <-chan struct{} { return nil }
}

// EarlierPageClosedWith4410 reports whether a delete's close of its document's room closes an
// earlier page's socket with 4410 rather than 4412 (Settings.EarlierPageClose4410): never for a nil
// Switches.
func (s *Switches) EarlierPageClosedWith4410() bool { return s != nil && s.earlierPage4410.Load() }

// AwaitSettlementCommit waits while the switch names the document artifactID
// (Settings.SettlementCommitPause), or until ctx ends: it returns at once for every other document
// and for a nil Switches.
func (s *Switches) AwaitSettlementCommit(ctx context.Context, artifactID string) {
	if s == nil {
		return
	}
	s.awaitUnnamed(ctx, &s.settlementPause, artifactID)
}

// AwaitParkedAppend waits while the switch names the document artifactID
// (Settings.ParkedAppendPause), or until ctx ends: it returns at once for every other document and
// for a nil Switches.
func (s *Switches) AwaitParkedAppend(ctx context.Context, artifactID string) {
	if s == nil {
		return
	}
	s.awaitUnnamed(ctx, &s.parkedAppendPause, artifactID)
}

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
