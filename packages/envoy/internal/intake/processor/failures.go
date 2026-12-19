package processor

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/intake/delivery"
)

// failuresKept bounds the failures a process remembers having logged at ERROR (failureLines): the
// newest failuresKept, as the listener remembers its failed deliveries (webhook's
// githubFailuresKept), for LateCopyAge after the first.
const failuresKept = 4096

// failureLines is the listener's rule for a failure tried again (webhook's failedDeliveries) in the
// processor's form: the first failure of a delivery in the process, under one of the listener's
// messages (`github publish refused`, `slack publish failed`, ...), is logged at ERROR, and each
// later failure of the same delivery under the same message is logged at WARN, which no filter
// counts, so a step tried again each minute raises no alert each minute. A delivery is remembered
// by its validated route and receipt token, so a sender's id of any length takes a key
// of a fixed size. The memory is the process's own: each start of a processor logs a delivery's
// first failure once.
type failureLines struct {
	kept int
	age  time.Duration
	now  func() time.Time

	mu     sync.Mutex
	logged map[failureLine]struct{}
	order  []loggedFailure // oldest first: an entry is added once and never refreshed
}

// failureLine is a delivery's failure as its line names it: the delivery's route and sender's
// token, and the line's message.
type failureLine struct {
	route   delivery.Route
	token   string
	message string
}

type loggedFailure struct {
	failureLine
	at time.Time
}

func newFailureLines(kept int, age time.Duration) *failureLines {
	return &failureLines{kept: kept, age: age, now: time.Now, logged: map[failureLine]struct{}{}}
}

// first records the receipt's failure under message, and reports whether it was
// not already recorded. It first forgets failures older than f.age and the oldest
// one when f.kept are held.
func (f *failureLines) first(identity delivery.Identity, message string) bool {
	failure := failureLine{route: identity.Route(), token: identity.Token(), message: message}
	f.mu.Lock()
	defer f.mu.Unlock()
	now := f.now()
	for len(f.order) > 0 && now.Sub(f.order[0].at) >= f.age {
		f.forgetOldest()
	}
	if _, ok := f.logged[failure]; ok {
		return false
	}
	if len(f.order) >= f.kept {
		f.forgetOldest()
	}
	f.logged[failure] = struct{}{}
	f.order = append(f.order, loggedFailure{failure, now})
	return true
}

func (f *failureLines) forgetOldest() {
	delete(f.logged, f.order[0].failureLine)
	f.order[0] = loggedFailure{}
	f.order = f.order[1:]
}
