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
	interrupted bool
}

type failure struct {
	first         time.Time
	last          time.Time
	elapsed       time.Duration
	interval      *successInterval
	retryInterval *successInterval
	missedWindows int
	pause         time.Duration
	warned        bool
}

type retryState struct {
	mu          sync.Mutex
	capacity    int
	failAfter   time.Duration
	answers     []bool
	nextAnswer  int
	answerCount int
	busyCount   int
	throttled   bool
	lastAnswer  time.Time
	elapsed     time.Duration
	interval    *successInterval
	failures    map[string]*failure
	nextPrune   time.Time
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

func (s *retryState) answered(id string, status int, now, received time.Time) retryDecision {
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
		delete(s.failures, id)
		if s.interval != nil && !s.interval.interrupted {
			s.interval.end = now
			s.elapsed += now.Sub(s.interval.start)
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
			first: now, last: now, elapsed: s.elapsed, interval: s.interval,
			retryInterval: s.interval, pause: firstPause,
		}
		return retryDecision{pause: firstPause}
	}
	if f.retryInterval != s.interval {
		f.retryInterval, f.missedWindows = s.interval, 0
	} else if s.interval != nil {
		f.missedWindows++
		if f.missedWindows == 2 {
			s.interval.interrupted = true
		}
	}
	f.last = now
	f.pause = min(2*f.pause, maxPause)
	elapsed := s.elapsed - f.elapsed
	if f.interval != nil && !f.interval.end.IsZero() {
		before := f.first
		if f.interval.end.Before(before) {
			before = f.interval.end
		}
		elapsed -= before.Sub(f.interval.start)
	}
	limit := s.failAfter
	if now.Sub(received) > oldDelivery {
		limit = min(limit, warningAge)
	}
	warn := elapsed >= warningAge && !f.warned
	f.warned = f.warned || warn
	return retryDecision{pause: f.pause, warn: warn, expired: elapsed >= limit}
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
