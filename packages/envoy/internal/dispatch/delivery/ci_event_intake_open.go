package delivery

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

type ciOpenMessages struct {
	mu         sync.Mutex
	inFlight   map[uint64]time.Time
	handedBack map[uint64]time.Time
}

func (o *ciOpenMessages) fetched(published map[uint64]time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.inFlight == nil {
		o.inFlight, o.handedBack = map[uint64]time.Time{}, map[uint64]time.Time{}
	}
	for seq, at := range published {
		o.inFlight[seq] = at
		delete(o.handedBack, seq)
	}
}

func (o *ciOpenMessages) settled(seq uint64, to settledTo) {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.inFlight[seq]
	if !ok {
		return
	}
	delete(o.inFlight, seq)
	if to == settledHandedBack {
		o.handedBack[seq] = at
	}
}

type settledTo int

const (
	settledAcknowledged settledTo = iota
	settledHandedBack
)

func (o *ciOpenMessages) quiet() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.inFlight) == 0 && len(o.handedBack) == 0
}

func (o *ciOpenMessages) publishedAt(seq uint64) time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	if at := o.inFlight[seq]; !at.IsZero() {
		return at
	}
	return o.handedBack[seq]
}

func (o *ciOpenMessages) afterBatch(raws []cievents.Raw, results []cievents.Result, now time.Time) (settled []time.Time, open time.Time) {
	done := make(map[uint64]bool, len(results))
	for i, result := range results {
		if result.Outcome != cievents.HandBackLater {
			done[raws[i].StreamSeq] = true
			settled = append(settled, raws[i].PublishedAt)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	open = now
	for _, held := range []map[uint64]time.Time{o.inFlight, o.handedBack} {
		for seq, at := range held {
			if !done[seq] && at.Before(open) {
				open = at
			}
		}
	}
	return settled, open
}

func (o *ciOpenMessages) lostBefore(first uint64, fetched []bus.CIMessage) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	for seq := range o.handedBack {
		if seq < first && !slices.ContainsFunc(fetched, func(msg bus.CIMessage) bool { return msg.StreamSeq == seq }) {
			return true
		}
	}
	return false
}

func (o *ciOpenMessages) forgetBefore(first uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	maps.DeleteFunc(o.handedBack, func(seq uint64, _ time.Time) bool { return seq < first })
}

func (o *ciOpenMessages) forgetLostHandbacks() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.handedBack)
}

func (o *ciOpenMessages) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.inFlight)
	clear(o.handedBack)
}
