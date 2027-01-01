package searchkit

import (
	"cmp"
	"time"
)

const meaningColdBudget = time.Second

const meaningShareReserve = time.Second

func (q *meaningQueue) timeLeft() time.Duration {
	return q.deadline.Sub(q.clock.Now())
}

func (q *meaningQueue) share() time.Duration {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.shareLocked(q.clock.Now())
}

func (q *meaningQueue) shareLocked(now time.Time) time.Duration {
	left := q.deadline.Sub(now)
	waiting := len(q.shared) + len(q.firstOwn) + len(q.conn0Own) + 1
	takers := max(q.takers, 1)
	reserve := cmp.Or(q.s.MeaningShareReserve, meaningShareReserve)
	return min((left-reserve)/time.Duration((waiting+takers-1)/takers), left)
}

func (q *meaningQueue) coldTimeSpent(now time.Time) time.Duration {
	if q.coldRunning > 0 {
		return q.coldSpent + now.Sub(q.coldFrom)
	}
	return q.coldSpent
}

func (q *meaningQueue) countCold(walks int) {
	now := q.clock.Now()
	q.coldSpent, q.coldFrom = q.coldTimeSpent(now), now
	q.coldRunning += walks
}

func (q *meaningQueue) coldTimeout() (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	now := q.clock.Now()
	if q.s.MeaningColdUnderTimeLeft {
		left := q.deadline.Sub(now)
		return left, left > 0
	}
	timeout := q.shareLocked(now)
	if budget := cmp.Or(q.s.MeaningColdBudget, meaningColdBudget); budget > 0 {
		timeout = min(timeout, budget-q.coldTimeSpent(now))
	}
	return timeout, timeout > 0
}
