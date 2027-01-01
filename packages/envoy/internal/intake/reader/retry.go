package reader

import (
	"net/http"
	"sync"
	"time"
)

const (
	firstPause   = 10 * time.Second
	maxPause     = 10 * time.Minute
	warningAge   = time.Hour
	oldDelivery  = 3 * 24 * time.Hour
	maxRetention = 31 * 24 * time.Hour
)

// DefaultFailureLimit is the retry time allowed while other deliveries in the lane succeed.
const DefaultFailureLimit = 12 * time.Hour

type retryDecision struct {
	pause   time.Duration
	warn    bool
	expired bool
}

type successInterval struct {
	start       time.Time
	end         time.Time
	counted     time.Duration
	interrupted bool
}

type failure struct {
	first       time.Time
	last        time.Time
	elapsed     time.Duration
	passes      uint64
	peerPassed  bool
	interval    *successInterval
	priorSparse *successInterval
	pause       time.Duration
	warned      bool
}

type retryState struct {
	mu            sync.Mutex
	capacity      int
	failAfter     time.Duration
	answers       []bool
	nextAnswer    int
	answerCount   int
	busyCount     int
	throttled     bool
	lastAnswer    time.Time
	passes        uint64
	outageWarned  bool
	elapsed       time.Duration
	pendingSparse *successInterval
	interval      *successInterval
	failures      map[string]*failure
	nextPrune     time.Time
}

func newRetryState(inHand int, failAfter time.Duration) *retryState {
	if failAfter <= 0 {
		failAfter = DefaultFailureLimit
	}
	return &retryState{capacity: inHand, failAfter: failAfter, answers: make([]bool, min(inHand, 32)), failures: make(map[string]*failure)}
}

func (s *retryState) limit() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.throttled {
		return 1
	}
	return s.capacity
}

func (s *retryState) forget(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.failures, id)
}

func (s *retryState) answered(id string, status int, now, enqueuedAt time.Time) retryDecision {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Before(s.lastAnswer) {
		now = s.lastAnswer
	}
	if s.interval != nil && now.Sub(s.lastAnswer) >= warningAge {
		s.interval.interrupted = true
	}
	s.lastAnswer = now
	s.observeAnswer(status)
	if s.nextPrune.Before(now) {
		for id, failed := range s.failures {
			if now.Sub(failed.last) > maxRetention {
				delete(s.failures, id)
			}
		}
		s.nextPrune = now.Add(time.Hour)
	}
	if success(status) {
		s.passes++
		s.outageWarned = false
		delete(s.failures, id)
		if interval := s.interval; interval != nil && !interval.interrupted {
			interval.end = now
			if now.Sub(interval.start) <= warningAge {
				s.countInterval(interval)
				if s.pendingSparse != nil && now.Sub(s.pendingSparse.end) >= warningAge {
					s.pendingSparse = nil
				}
			} else {
				// Two sparse intervals show that this lane makes progress even
				// with few deliveries. A lone recovery, including a short burst
				// after it, cannot credit the gap that just ended.
				if s.pendingSparse != nil {
					s.countInterval(s.pendingSparse)
				}
				s.pendingSparse = interval
			}
		} else {
			s.pendingSparse = nil
		}
		s.interval = &successInterval{start: now}
		return retryDecision{}
	}
	if permanent(status) {
		return retryDecision{}
	}
	f := s.failures[id]
	if f == nil {
		s.failures[id] = &failure{
			first: now, last: now, elapsed: s.elapsed, passes: s.passes, interval: s.interval,
			priorSparse: s.pendingSparse, pause: firstPause,
		}
		return retryDecision{pause: firstPause}
	}
	f.last = now
	f.pause = min(2*f.pause, maxPause)
	elapsed := s.elapsed - f.elapsed
	if f.priorSparse != nil {
		elapsed -= f.priorSparse.counted
	}
	if f.interval != nil && f.interval.counted > 0 {
		before := f.first
		if f.interval.end.Before(before) {
			before = f.interval.end
		}
		elapsed -= max(0, before.Sub(f.interval.end.Add(-f.interval.counted)))
	}
	failedFor := now.Sub(f.first)
	age := now.Sub(enqueuedAt)
	aged := !enqueuedAt.IsZero() && age > oldDelivery
	// Give the first failure after a peer passes one more try, including at outage recovery.
	oldAndFailing := aged && failedFor >= warningAge && f.peerPassed
	f.peerPassed = f.passes != s.passes
	warn := failedFor >= warningAge && !f.warned
	if warn {
		if !f.peerPassed {
			warn = !s.outageWarned
			s.outageWarned = true
		}
		f.warned = warn
	}
	expired := !aged && elapsed >= s.failAfter || oldAndFailing || !enqueuedAt.IsZero() && age > maxDeliveryAge
	return retryDecision{pause: f.pause, warn: warn, expired: expired}
}

func (s *retryState) countInterval(interval *successInterval) {
	interval.counted = min(interval.end.Sub(interval.start), warningAge)
	s.elapsed += interval.counted
}

func (s *retryState) observeAnswer(status int) {
	if s.throttled {
		if success(status) {
			s.throttled = false
			clear(s.answers)
			s.nextAnswer, s.answerCount, s.busyCount = 0, 0, 0
		}
		return
	}
	if s.answers[s.nextAnswer] {
		s.busyCount--
	}
	busy := status == http.StatusServiceUnavailable
	s.answers[s.nextAnswer] = busy
	if busy {
		s.busyCount++
	}
	s.nextAnswer = (s.nextAnswer + 1) % len(s.answers)
	s.answerCount = min(s.answerCount+1, len(s.answers))
	s.throttled = s.answerCount >= min(3, len(s.answers)) && 2*s.busyCount > s.answerCount
}

func success(status int) bool {
	return status >= 200 && status < 300
}

func permanent(status int) bool {
	return status == http.StatusBadRequest || status == http.StatusRequestEntityTooLarge || status == http.StatusUnprocessableEntity
}
