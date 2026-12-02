// Package retry holds Dispatch's one capped doubling. Backoff is a schedule: a base wait doubled
// once per attempt, or once per wait used, never above a cap, with an optional Jitter that adds a
// random part to each wait or draws the whole wait below it. Every loop that backs off after a
// failure, and every poll that backs off while it waits, builds its own Backoff from its own
// constants and reads its waits from it. The package also holds the schedule of Dispatch's durable
// retry queues (the events outbox and embedqueue), Delay, which doubles from one second, capped at
// five minutes, and a shared dead-letter threshold after which a queue may stop retrying a row or
// event automatically. It imports only the standard library, so any package may use it.
package retry

import (
	"math"
	"time"
)

const (
	// BaseDelay is the first retry's wait: a row or event that failed once is tried again a
	// second later, so a failure that clears at once costs one second of delay, and each later
	// wait doubles it. Its value is the one Delay had before it read Backoff.
	BaseDelay = time.Second
	// MaxDelay is Delay's ceiling: no caller waits longer than this between attempts, so a row or
	// event whose failure has cleared is tried again within five minutes, and one that keeps
	// failing costs one try every five minutes. Its value is the one Delay had before it read
	// Backoff.
	MaxDelay = 5 * time.Minute
	// DeadLetterAttempts is how many consecutive failures a row or event accumulates before a
	// caller that tracks permanence (embedqueue does, for a row's own content; the events outbox
	// does not, since nothing about a publish failure is ever permanent the way a row's content
	// can be) may stop retrying it automatically.
	DeadLetterAttempts = 10
)

// Delay doubles from BaseDelay, capped at MaxDelay: the nth attempt (1-indexed) waits
// min(2^(n-1) * BaseDelay, MaxDelay), and an attempt below 1 waits BaseDelay.
func Delay(attempts int) time.Duration {
	return Backoff{Base: BaseDelay, Cap: MaxDelay}.Ceiling(attempts)
}

// Backoff is one schedule of waits between tries: Base doubled once per step, never above Cap.
// A caller that counts its attempts reads Ceiling, or Wait when it has a Jitter; a caller that
// keeps the wait it last used reads Next. A Cap below Base reads as Base. The zero Jitter adds
// nothing.
type Backoff struct {
	Base, Cap time.Duration
	Jitter    Jitter
}

// Ceiling is the wait before the attempt'th try, 1 for the first, with no jitter: Base doubled
// attempt-1 times, never above Cap. An attempt below 1 reads as 1. It never overflows: the
// doubling stops at Cap.
func (b Backoff) Ceiling(attempt int) time.Duration {
	return doubled(b.Base, b.limit(), max(attempt, 1)-1)
}

// Next is the wait after previous: Base when previous is zero or less, else twice previous,
// never above Cap, with no overflow for a previous near Cap or past it.
func (b Backoff) Next(previous time.Duration) time.Duration {
	if previous <= 0 {
		return b.Ceiling(1)
	}
	return doubled(previous, b.limit(), 1)
}

// Wait is Ceiling(attempt) with Jitter applied. A caller with no jitter calls Ceiling or Next.
func (b Backoff) Wait(attempt int) time.Duration {
	return b.Jitter.apply(b.Ceiling(attempt))
}

// limit is the highest wait the schedule gives: Cap, or Base when Cap is below it.
func (b Backoff) limit() time.Duration {
	return max(b.Cap, b.Base)
}

// doubled is d doubled n times, never above limit: the package's one doubling, which Ceiling and
// Next both call. It compares d with limit halved n times before it shifts, so no product passes
// limit and none overflows, whatever n is. A d of zero or less has nothing to double.
func doubled(d, limit time.Duration, n int) time.Duration {
	switch {
	case d <= 0:
		return min(d, limit)
	case d > limit>>n:
		return limit
	}
	return d << n
}

// Jitter is what Backoff.Wait does to a ceiling: its zero value leaves it as it is;
// AddUpToCeilingOver adds a random part of it; DrawBelowCeiling draws the whole wait below it.
// Each form holds the random source it was handed, so a test hands in a stub of its own and no
// package variable holds a draw; production hands in math/rand/v2's functions.
type Jitter struct {
	// divisor and draw are AddUpToCeilingOver's: draw is handed int64(ceiling)/divisor+1.
	divisor int64
	draw    func(n int64) int64
	// random is DrawBelowCeiling's: the fraction of the ceiling the wait is.
	random func() float64
}

// AddUpToCeilingOver is the jitter that adds to each ceiling a draw from 0 up to and including
// the ceiling over divisor: draw(int64(ceiling)/divisor + 1), so draw is rand.Int64N (or a stub
// that answers as it does, in [0, n)), and AddUpToCeilingOver(2, rand.Int64N) adds up to half the
// ceiling again. A wait it makes never passes the longest time.Duration. It panics on a divisor
// below 1 or a nil draw.
func AddUpToCeilingOver(divisor int64, draw func(n int64) int64) Jitter {
	if divisor < 1 || draw == nil {
		panic("retry: AddUpToCeilingOver needs a divisor of 1 or more and a draw")
	}
	return Jitter{divisor: divisor, draw: draw}
}

// DrawBelowCeiling is full jitter: each wait is drawn from 0 up to, not including, its ceiling,
// random() times the ceiling, so random is rand.Float64 (or a stub that answers as it does, in
// [0, 1)). It panics on a nil random.
func DrawBelowCeiling(random func() float64) Jitter {
	if random == nil {
		panic("retry: DrawBelowCeiling needs a random source")
	}
	return Jitter{random: random}
}

// apply is the wait j makes of ceiling. A ceiling of zero or less has nothing to draw from.
func (j Jitter) apply(ceiling time.Duration) time.Duration {
	switch {
	case ceiling <= 0:
		return ceiling
	case j.random != nil:
		return time.Duration(j.random() * float64(ceiling))
	case j.draw != nil:
		upTo := min(int64(ceiling)/j.divisor, math.MaxInt64-int64(ceiling))
		return ceiling + time.Duration(j.draw(upTo+1))
	}
	return ceiling
}
