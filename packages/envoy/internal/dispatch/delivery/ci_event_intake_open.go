package delivery

import (
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
)

type ciOpenMessages struct {
	mu          sync.Mutex
	inFlight    map[uint64]time.Time
	handedBack  map[uint64]time.Time
	firstSeq    uint64
	ackPending  int
	checkedAt   time.Time
	undelivered bool
	holdsAll    bool
}

func (o *ciOpenMessages) checked(reading ciStreamReading, consumer bus.CIConsumerState) {
	o.mu.Lock()
	defer o.mu.Unlock()
	maps.DeleteFunc(o.handedBack, func(seq uint64, _ time.Time) bool { return seq < reading.firstSeq })
	o.firstSeq, o.ackPending = reading.firstSeq, consumer.NumAckPending
	o.checkedAt, o.undelivered = reading.now, consumer.NumPending > 0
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
	held := 0
	for _, open := range []map[uint64]time.Time{o.inFlight, o.handedBack} {
		for seq := range open {
			if seq >= o.firstSeq {
				held++
			}
		}
	}
	o.holdsAll = held == o.ackPending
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

func (o *ciOpenMessages) afterBatch(raws []cievents.Raw, results []cievents.Result) (acknowledged []time.Time, open time.Time) {
	done := make(map[uint64]bool, len(results))
	var newest time.Time
	for i, result := range results {
		if raws[i].PublishedAt.After(newest) {
			newest = raws[i].PublishedAt
		}
		if result.Outcome != cievents.HandBackLater {
			done[raws[i].StreamSeq] = true
			acknowledged = append(acknowledged, raws[i].PublishedAt)
		}
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	open = o.checkedAt
	if o.undelivered {
		open = newest
	}
	if !o.holdsAll {
		return nil, open
	}
	for _, held := range []map[uint64]time.Time{o.inFlight, o.handedBack} {
		for seq, at := range held {
			if !done[seq] && at.Before(open) {
				open = at
			}
		}
	}
	return acknowledged, open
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

func (o *ciOpenMessages) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.inFlight)
	clear(o.handedBack)
	o.firstSeq, o.ackPending, o.holdsAll = 0, 0, false
}
