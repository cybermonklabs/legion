package store

import (
	"math/rand/v2"
	"slices"
	"time"
)

const shortestPlacePause, longestPlacePause = 20 * time.Millisecond, 200 * time.Millisecond

func elsewherePause() time.Duration { return 10*time.Millisecond + rand.N(20*time.Millisecond) }

func (q *turnQueue) pauseBeforeNextTry(t *turn, mayStand bool) time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	t.wantsPlace = mayStand && !t.yieldsSomewhere()
	if !t.wantsPlace {
		return elsewherePause()
	}
	t.pause = min(max(2*t.pause, shortestPlacePause), q.longestPause)
	return t.pause - rand.N(t.pause/4)
}

func (q *turnQueue) mayStand(t *turn) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	free := q.freePlaces(t)
	if len(t.known) == 0 || t.yieldsSomewhere() || free <= 0 && !t.outside {
		return false
	}
	order := q.order()
	if !order.mayGo(t) {
		return false
	}
	if t.outside {
		return true
	}
	for _, other := range q.turns {
		if other.wantsPlace && other.requests == t.requests && other.number < t.number && !other.yieldsSomewhere() && (other.state == turnTrying || order.mayGo(other)) {
			free--
		}
	}
	return free > 0
}

func (t *turn) leavesPause() { t.wantsPlace, t.pause = false, 0 }

func (t *turn) yieldsSomewhere() bool { return slices.ContainsFunc(t.order, t.yieldsAt) }
