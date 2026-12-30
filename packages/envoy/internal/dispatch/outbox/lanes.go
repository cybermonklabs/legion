package outbox

import "sync"

// lanes is what the batches of one scan share: the owners whose events they hold in flight, the
// one statement at a time they run on the outbox's pool, and the wake a released owner gives the
// scan. Each owner is a lane of its own - a batch takes an owner by reading its events and gives
// it back once that owner's sends are settled and recorded (publishBatch), and no other batch
// reads that owner meanwhile - so an owner's events keep their order across the batches running
// side by side, and an owner waiting on an acknowledgement holds back only itself.
type lanes struct {
	// mu guards inFlight. A batch's read is made under it, so that the read and the taking of the
	// owners it read are one act and two batches can never take one owner.
	mu       sync.Mutex
	inFlight map[string]struct{}
	deferred map[string]struct{}
	// statements is the outbox pool's one statement at a time. The pool has two connections, one
	// of them the publisher hold's renewal, so a renewal would queue behind two batches running a
	// statement each. It is held around a statement, the drain of its rows included, and around the
	// sequence of statements one lookup read makes (loadLookups) - every use of the pool a batch
	// makes, since the batches of one scan share one mark of its one-connection-per-caller rule
	// (poolguard.ErrNestedAcquire) - and never across a send.
	statements    sync.Mutex
	afterGateWait func()
	// wake is the scan's wake (Outbox.signal), given when owners are released early, so their next
	// events and the owners a full batch left behind are read at once.
	wake func()
}

func newLanes(wake func()) *lanes {
	return &lanes{inFlight: map[string]struct{}{}, deferred: map[string]struct{}{}, wake: wake}
}

// reserve runs read with the owners in flight, which read leaves alone, and takes the owners of
// the rows it read, both under one lock. excluded reports that owners were left out of the read,
// so the scan knows the batch may have read past their events and reads again once they are
// given back (Outbox.scan). A batch run with no lanes - one by itself, as scanBatch's other
// callers run it - leaves no owner out and takes none.
func (l *lanes) reserve(read func(inFlight []string) ([]pendingEvent, bool, error)) (pending []pendingEvent, stopped, excluded bool, err error) {
	if l == nil {
		pending, stopped, err = read([]string{})
		return pending, stopped, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	inFlight := make([]string, 0, len(l.inFlight))
	for owner := range l.inFlight {
		inFlight = append(inFlight, owner)
	}
	hadInFlight := len(inFlight) != 0
	for owner := range l.deferred {
		inFlight = append(inFlight, owner)
	}
	pending, stopped, err = read(inFlight)
	for _, item := range pending {
		if item.owner != "" {
			l.inFlight[item.owner] = struct{}{}
		}
	}
	return pending, stopped, hadInFlight, err
}

// release gives owner's lane back, telling the scan nothing: a batch that gives its lanes back as
// it ends is read by the scan as the batch it returns, and a wake there would have the scan read
// again at once what a batch that stopped for NATS just released.
func (l *lanes) release(owner string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.inFlight, owner)
	l.mu.Unlock()
}

func (l *lanes) deferOwner(owner string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.inFlight, owner)
	l.deferred[owner] = struct{}{}
	l.mu.Unlock()
}

// releaseEarly gives the lanes of owners back before their batch has ended and wakes the scan once,
// so the owners' next events and the owners their batch left behind are read while that batch is
// still sending. With no owner it wakes nothing.
func (l *lanes) releaseEarly(owners []string) {
	if l == nil || len(owners) == 0 {
		return
	}
	l.mu.Lock()
	for _, owner := range owners {
		delete(l.inFlight, owner)
	}
	l.mu.Unlock()
	l.wake()
}

// lock takes the pool's one statement at a time, and unlock gives it back. Nothing takes mu while
// holding it: a batch's read takes mu first and this second, and every other statement takes this
// alone, so the two orders never cross.
func (l *lanes) lock() {
	if l == nil {
		return
	}
	if l.afterGateWait != nil {
		if l.statements.TryLock() {
			return
		}
		l.afterGateWait()
	}
	l.statements.Lock()
}

func (l *lanes) unlock() {
	if l != nil {
		l.statements.Unlock()
	}
}

func (l *lanes) statement(fn func() error) error {
	l.lock()
	defer l.unlock()
	return fn()
}
