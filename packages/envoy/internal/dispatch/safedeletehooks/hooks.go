package safedeletehooks

import (
	"context"
	"sync"
	"sync/atomic"
	"time"
)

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
	pauseMu             sync.Mutex
	pauseMoved          chan struct{}
}

type Settings struct {
	CapabilityCheckOff    bool   `json:"capability_check_off"`
	DeleteCountFenceOff   bool   `json:"delete_count_fence_off"`
	GenerationCheckOff    bool   `json:"generation_check_off"`
	FailNextAppend        string `json:"fail_next_append"`
	StoreDelayMS          int64  `json:"store_delay_ms" minimum:"0"`
	ObserverDelayMS       int64  `json:"observer_delay_ms" minimum:"0"`
	HoldOffArtifact       string `json:"hold_off_artifact"`
	SettlementCommitPause string `json:"settlement_commit_pause"`
	ParkedAppendPause     string `json:"parked_append_pause"`
	EarlierPageClose4410  bool   `json:"earlier_page_close_4410"`
}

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

func (s *Switches) CapabilityCheckOn() bool { return s == nil || !s.capabilityCheckOff.Load() }

func (s *Switches) DeleteCountFenceOn() bool { return s == nil || !s.deleteCountFenceOff.Load() }

func (s *Switches) GenerationCheckOn() bool { return s == nil || !s.generationCheckOff.Load() }

func (s *Switches) FailNextAppend(artifactID string) bool {
	if s == nil {
		return false
	}
	armed := s.failNextAppend.Load()
	return armed != nil && *armed != "" && *armed == artifactID && s.failNextAppend.CompareAndSwap(armed, nil)
}

func (s *Switches) StoreDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.storeDelay.Load())
}

func (s *Switches) ObserverDelay() time.Duration {
	if s == nil {
		return 0
	}
	return time.Duration(s.observerDelay.Load())
}

func (s *Switches) HoldOn(artifactID string) bool {
	if s == nil {
		return true
	}
	off := s.holdOffArtifact.Load()
	return off == nil || *off == "" || *off != artifactID
}

func (s *Switches) EarlierPageClosedWith4410() bool { return s != nil && s.earlierPage4410.Load() }

func (s *Switches) AwaitSettlementCommit(ctx context.Context, artifactID string) {
	if s == nil {
		return
	}
	s.awaitUnnamed(ctx, &s.settlementPause, artifactID)
}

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
