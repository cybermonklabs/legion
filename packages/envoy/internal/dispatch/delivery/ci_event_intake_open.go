package delivery

import (
	"sync"
	"time"
)

type ciOpenMessages struct {
	mu         sync.Mutex
	inFlight   map[uint64]time.Time
	handedBack map[uint64]time.Time
	holding    map[uint64]time.Time
}

func (o *ciOpenMessages) fetched(published map[uint64]time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.inFlight == nil {
		o.inFlight, o.handedBack, o.holding = map[uint64]time.Time{}, map[uint64]time.Time{}, map[uint64]time.Time{}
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
	switch to {
	case settledHandedBack:
		o.handedBack[seq] = at
	case settledHeld:
		o.holding[seq] = at
	}
}

type settledTo int

const (
	settledAcknowledged settledTo = iota
	settledHandedBack
	settledHeld
)

func (o *ciOpenMessages) released(seq uint64, handedBack bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	at, ok := o.holding[seq]
	if !ok {
		return
	}
	delete(o.holding, seq)
	if handedBack {
		o.handedBack[seq] = at
	}
}

func (o *ciOpenMessages) quiet() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.inFlight) == 0 && len(o.handedBack) == 0 && len(o.holding) == 0
}

// quietButHandedBack reports whether this lane holds no delivery in flight or held back, and then
// the first copy it handed back for a retry, or 0, and the earliest publish time of the copies it
// handed back, zero when it knows no time for one of them. The caller has read that the broker
// holds nothing for any reader, so those copies were applied elsewhere or left the stream.
func (o *ciOpenMessages) quietButHandedBack() (bool, uint64, time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(o.inFlight) != 0 || len(o.holding) != 0 {
		return false, 0, time.Time{}
	}
	var first uint64
	var earliest time.Time
	unknown := false
	for seq, at := range o.handedBack {
		if first == 0 || seq < first {
			first = seq
		}
		switch {
		case at.IsZero():
			unknown = true
		case earliest.IsZero() || at.Before(earliest):
			earliest = at
		}
	}
	if unknown {
		earliest = time.Time{}
	}
	return true, first, earliest
}

// unacknowledged counts this lane's deliveries the durable still holds unacknowledged: those in
// flight and those held back.
func (o *ciOpenMessages) unacknowledged() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.inFlight) + len(o.holding)
}

func (o *ciOpenMessages) publishedAt(seq uint64) time.Time {
	o.mu.Lock()
	defer o.mu.Unlock()
	if at := o.inFlight[seq]; !at.IsZero() {
		return at
	}
	if at := o.holding[seq]; !at.IsZero() {
		return at
	}
	return o.handedBack[seq]
}

func (o *ciOpenMessages) forgetLostHandbacks() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.handedBack)
}

// forgetHandbacksNamed forgets each copy this lane handed back that one of spans names. A span is a
// recorded row's first..last, so the copy is held by a row and a tail need not start at it again; a
// copy no span names stays, and the next tail still starts at it.
func (o *ciOpenMessages) forgetHandbacksNamed(spans [][2]uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for seq := range o.handedBack {
		for _, span := range spans {
			if span[0] <= seq && seq <= span[1] {
				delete(o.handedBack, seq)
				break
			}
		}
	}
}

func (o *ciOpenMessages) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.inFlight)
	clear(o.handedBack)
	clear(o.holding)
}
