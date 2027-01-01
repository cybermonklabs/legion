package delivery

import (
	"sync"
	"time"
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
