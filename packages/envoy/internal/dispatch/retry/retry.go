package retry

import (
	"math"
	"time"
)

const (
	BaseDelay          = time.Second
	MaxDelay           = 5 * time.Minute
	DeadLetterAttempts = 10
)

func Delay(attempts int) time.Duration {
	return Backoff{Base: BaseDelay, Cap: MaxDelay}.Ceiling(attempts)
}

type Backoff struct {
	Base, Cap time.Duration
	Jitter    Jitter
}

func (b Backoff) Ceiling(attempt int) time.Duration {
	return doubled(b.Base, b.limit(), max(attempt, 1)-1)
}

func (b Backoff) Next(previous time.Duration) time.Duration {
	if previous <= 0 {
		return b.Ceiling(1)
	}
	return doubled(previous, b.limit(), 1)
}

func (b Backoff) Wait(attempt int) time.Duration {
	return b.Jitter.apply(b.Ceiling(attempt))
}

func (b Backoff) limit() time.Duration {
	return max(b.Cap, b.Base)
}

func doubled(d, limit time.Duration, n int) time.Duration {
	switch {
	case d <= 0:
		return min(d, limit)
	case d > limit>>n:
		return limit
	}
	return d << n
}

type Jitter struct {
	divisor int64
	draw    func(n int64) int64
	random  func() float64
}

func AddUpToCeilingOver(divisor int64, draw func(n int64) int64) Jitter {
	if divisor < 1 || draw == nil {
		panic("retry: AddUpToCeilingOver needs a divisor of 1 or more and a draw")
	}
	return Jitter{divisor: divisor, draw: draw}
}

func DrawBelowCeiling(random func() float64) Jitter {
	if random == nil {
		panic("retry: DrawBelowCeiling needs a random source")
	}
	return Jitter{random: random}
}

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
