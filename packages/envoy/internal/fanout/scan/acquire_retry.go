package scan

import "time"

// The waits of an arm's retried acquisitions (AcquisitionRetries).
const (
	// AcquisitionFastPhase is how long a streak of failed acquisitions of a slot stays in its fast
	// phase, from the streak's first failure: the wait after its n-th failure is 2^(n-1) seconds, at
	// most AcquisitionFastWaitMax, so its attempts come at 0, 1, 3, 7, 15, 25, … 115 and 125 s.
	AcquisitionFastPhase = 120 * time.Second
	// AcquisitionFastWaitMax is the longest wait of a fast phase.
	AcquisitionFastWaitMax = 10 * time.Second
	// AcquisitionSlowWait is the wait after each failure past the fast phase, and after each failure
	// of a streak that has no fast phase.
	AcquisitionSlowWait = 15 * time.Minute
	// AcquisitionFastPhaseEvery is the least time between the starts of two fast phases of one slot:
	// a streak that begins sooner after the slot's last fast phase began has none.
	AcquisitionFastPhaseEvery = time.Hour
	// AcquisitionHeldReset is how long an owner of the replica must have held a slot for its end to
	// begin a new streak.
	AcquisitionHeldReset = time.Hour
)

// AcquisitionRetries are an arm's waits before it attempts again to acquire each slot, a partition
// or the router's (listenerwire.RouterSlot). Only an attempt that stored its copy fence's version
// and made no owner is a failure (store.ErrCopyFenceStored): each starts or extends the slot's
// streak, and the slot's next attempt starts at the first liveness round at or after the wait the
// streak sets, from the start of the attempt that failed (Due), so attempts in a fast phase start
// at most AcquisitionFastWaitMax apart however long each takes. An attempt that stored nothing
// waits for nothing. A slot another holder holds at a round's liveness read (Reset), and the end of
// an owner of the replica's that held the slot for AcquisitionHeldReset (OwnerEnded), end the
// streak, so the next attempt starts at once; a new replica starts with no streak. So a slot that
// fails at every attempt costs at most 20 copy-fence versions in any hour of one replica: 16 in a
// fast phase and 4 at AcquisitionSlowWait. The zero value holds no streak; its arm guards it with
// its own mutex.
type AcquisitionRetries struct {
	slots map[uint32]acquisitionRetry
}

type acquisitionRetry struct {
	n              int
	fast           bool
	fastFrom, next time.Time
}

// Due reports whether an attempt to acquire slot may start at now.
func (r *AcquisitionRetries) Due(slot uint32, now time.Time) bool {
	return !now.Before(r.slots[slot].next)
}

// Failed records an attempt to acquire slot that started at attempted, stored its copy fence's
// version and made no owner, and answers when the slot's next attempt may start: the streak's
// first failure begins a fast phase where the slot's last one began AcquisitionFastPhaseEvery or
// more before, and the wait is AcquisitionSlowWait outside a fast phase.
func (r *AcquisitionRetries) Failed(slot uint32, attempted time.Time) time.Time {
	if r.slots == nil {
		r.slots = map[uint32]acquisitionRetry{}
	}
	s := r.slots[slot]
	s.n++
	if s.n == 1 {
		s.fast = s.fastFrom.IsZero() || attempted.Sub(s.fastFrom) >= AcquisitionFastPhaseEvery
		if s.fast {
			s.fastFrom = attempted
		}
	}
	wait := AcquisitionSlowWait
	if s.fast && attempted.Sub(s.fastFrom) < AcquisitionFastPhase {
		wait = time.Second
		for i := 1; i < s.n && wait < AcquisitionFastWaitMax; i++ {
			wait *= 2
		}
		wait = min(wait, AcquisitionFastWaitMax)
	}
	s.next = attempted.Add(wait)
	r.slots[slot] = s
	return s.next
}

// Reset ends slot's streak, as a liveness read that finds another holder holding the slot does:
// its next attempt starts at once, and the start of its last fast phase stands.
func (r *AcquisitionRetries) Reset(slot uint32) {
	if s, ok := r.slots[slot]; ok {
		r.slots[slot] = acquisitionRetry{fastFrom: s.fastFrom}
	}
}

// OwnerEnded records the end at ended of the replica's owner of slot, which acquired it at
// acquired: an owner that held the slot for AcquisitionHeldReset ends its streak (Reset).
func (r *AcquisitionRetries) OwnerEnded(slot uint32, acquired, ended time.Time) {
	if ended.Sub(acquired) >= AcquisitionHeldReset {
		r.Reset(slot)
	}
}
