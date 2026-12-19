package delivery

import (
	"sync"
	"time"
)

// ciOpenMessages are the messages the CI intake has fetched and not settled, each with its publish
// time: in flight (fetched, in a batch not yet committed or handed back), handed back (a batch that
// failed, a RetryLater, a holder's NakWithDelay) and not fetched again, or held. A handed-back or held
// message the stream no longer holds left it without being worked (lostCIRanges); one in flight is
// being worked. Its zero value is ready to use.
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

// snapshot copies the sequences in flight, and the handed-back and held ones with their publish times.
func (o *ciOpenMessages) snapshot() (inFlight map[uint64]bool, waiting map[uint64]time.Time) {
	o.mu.Lock()
	defer o.mu.Unlock()
	inFlight, waiting = make(map[uint64]bool, len(o.inFlight)), make(map[uint64]time.Time, len(o.handedBack)+len(o.holding))
	for seq := range o.inFlight {
		inFlight[seq] = true
	}
	for seq, at := range o.handedBack {
		waiting[seq] = at
	}
	for seq, at := range o.holding {
		waiting[seq] = at
	}
	return inFlight, waiting
}

// forgetBelow drops every handed-back or held message below first, the stream's first sequence: the
// stream no longer holds them, and a watch has accounted for them.
func (o *ciOpenMessages) forgetBelow(first uint64) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for seq := range o.handedBack {
		if seq < first {
			delete(o.handedBack, seq)
		}
	}
	for seq := range o.holding {
		if seq < first {
			delete(o.holding, seq)
		}
	}
}

// clear drops every message, at a release of the hold: another holder works them.
func (o *ciOpenMessages) clear() {
	o.mu.Lock()
	defer o.mu.Unlock()
	clear(o.inFlight)
	clear(o.handedBack)
	clear(o.holding)
}
