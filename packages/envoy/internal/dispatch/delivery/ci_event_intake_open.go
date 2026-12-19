package delivery

import (
	"sync"
	"time"
)

// ciOpenMessages tracks fetched messages until they are acknowledged, handed back, or released
// by held work. The watch uses the set to determine whether the intake is quiet.
type ciOpenMessages struct {
	mu         sync.Mutex
	inFlight   map[uint64]time.Time
	handedBack map[uint64]time.Time
	holding    map[uint64]time.Time
}

// fetched records the messages at seqs, published as published says, as in flight: a handed-back one
// fetched again is no longer waiting.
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

// settled ends the message at seq's flight: acknowledged (to nowhere), handed back, or held.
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

// settledTo is where a message's flight ends.
type settledTo int

const (
	settledAcknowledged settledTo = iota
	settledHandedBack
	settledHeld
)

// released ends the hold of the message at seq, handed back where handedBack.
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

// quiet reports whether every fetched message has been settled.
func (o *ciOpenMessages) quiet() bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.inFlight) == 0 && len(o.handedBack) == 0 && len(o.holding) == 0
}

// forgetLostHandbacks drops handbacks after the watch has recorded their loss.
func (o *ciOpenMessages) forgetLostHandbacks() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.handedBack)
}


// clear drops every message, at a release of the hold: another holder works them.
func (o *ciOpenMessages) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.inFlight)
	clear(o.handedBack)
	clear(o.holding)
}
