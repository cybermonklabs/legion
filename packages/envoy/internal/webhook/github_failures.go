package webhook

import (
	"log"
	"net/http"
	"sync"
	"time"
)

const (
	githubFailuresKept = 4096
	githubFailureAge   = 72 * time.Hour
)

const githubDeliveryKeyMax = 64

type failedDeliveries struct {
	kept int
	age  time.Duration
	now  func() time.Time

	mu     sync.Mutex
	logged map[failedDelivery]struct{}
	order  []loggedFailure
}

type failedDelivery struct{ delivery, line string }

type loggedFailure struct {
	failedDelivery
	at time.Time
}

func newFailedDeliveries(kept int, age time.Duration) *failedDeliveries {
	return &failedDeliveries{kept: kept, age: age, now: time.Now, logged: make(map[failedDelivery]struct{})}
}

func (f *failedDeliveries) deliveryFailed(w http.ResponseWriter, action string, err error, on failedOn) {
	status, answer := f.logFailure(action, err, on)
	http.Error(w, answer, status)
}

type storeRefusal struct {
	status int
	answer string
}

func (r *storeRefusal) write(w http.ResponseWriter) { http.Error(w, r.answer, r.status) }

func (f *failedDeliveries) storeFailed(err error, on failedOn) *storeRefusal {
	status, answer := f.logFailure(githubPublishAction, err, on)
	return &storeRefusal{status, answer}
}

func (f *failedDeliveries) logFailure(action string, err error, on failedOn) (status int, answer string) {
	result, status, answer := failureOutcome(err)
	line := failureLine(action, result, err, on)
	if !f.first(failedDelivery{on.delivery, action + " " + result}) {
		line = "redelivery " + on.delivery + ": " + line
	}
	log.Print(line)
	return status, answer
}

func (f *failedDeliveries) first(failure failedDelivery) bool {
	if failure.delivery == "" || len(failure.delivery) > githubDeliveryKeyMax {
		return true
	}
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

func (f *failedDeliveries) forgetOldest() {
	delete(f.logged, f.order[0].failedDelivery)
	f.order[0] = loggedFailure{}
	f.order = f.order[1:]
}
