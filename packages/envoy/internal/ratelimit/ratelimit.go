package ratelimit

import (
	"math"
	"sync"
	"time"
)

type Limit struct {
	Every time.Duration
	Burst int
	// perSecond preserves PerSecond's exact rate. Every remains its rounded-down interval
	// for callers that report a refusal's wait.
	perSecond int
}

// PerSecond allows requests refills per second and burst requests at once.
// A nonpositive rate is unlimited, as an Every of zero is.
func PerSecond(requests, burst int) Limit {
	if requests <= 0 {
		return Limit{Burst: burst}
	}
	return Limit{Every: time.Second / time.Duration(requests), Burst: burst, perSecond: requests}
}

func (l Limit) rate() float64 {
	if l.perSecond > 0 {
		return float64(l.perSecond)
	}
	return every(l.Every)
}

func RetryAfterSeconds(wait time.Duration) int {
	if wait <= 0 {
		return 1
	}
	const maxSeconds = min(math.MaxInt, math.MaxInt64/int64(time.Second))
	return int(min(int64((wait-1)/time.Second)+1, maxSeconds))
}

const maxBuckets = 10000

type Keyed struct {
	limit   Limit
	mu      sync.Mutex
	buckets map[string]*tokenBucket
}

func NewKeyed(limit Limit) *Keyed {
	return &Keyed{limit: limit, buckets: map[string]*tokenBucket{}}
}

func (k *Keyed) Every() time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.limit.Every
}

func (k *Keyed) Allow(key string) bool {
	return k.AllowAt(key, time.Now())
}

func (k *Keyed) AllowAt(key string, now time.Time) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.bucket(key, now).allowAt(now)
}

func (k *Keyed) TakeAt(key string, now time.Time) (giveBack func(at time.Time), ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	bucket := k.bucket(key, now)
	if bucket.tokensAt(now) < 1 {
		return nil, false
	}
	bucket.allowAt(now)
	given := false
	return func(at time.Time) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if given {
			return
		}
		given = true
		bucket.giveBackAt(at)
	}, true
}

func (k *Keyed) WaitAt(key string, now time.Time) time.Duration {
	k.mu.Lock()
	defer k.mu.Unlock()
	bucket, ok := k.buckets[key]
	if !ok {
		return 0
	}
	tokens := bucket.tokensAt(now)
	if tokens >= 1 {
		return 0
	}
	if k.limit.perSecond > 0 {
		return time.Duration((1 - tokens) / float64(k.limit.perSecond) * float64(time.Second))
	}
	return time.Duration((1 - tokens) * float64(k.limit.Every))
}

func (k *Keyed) AllowBothAt(key string, shared *Bucket, now time.Time) (refused Limit, ok bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	bucket := k.bucket(key, now)
	if bucket.tokensAt(now) < 1 {
		return k.limit, false
	}
	if !shared.bucket.allowAt(now) {
		return shared.limit, false
	}
	bucket.allowAt(now)
	return Limit{}, true
}

func (k *Keyed) SetRatesAt(now time.Time, address Limit, shared *Bucket, sharedLimit Limit) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.limit = address
	rate := address.rate()
	for _, bucket := range k.buckets {
		bucket.setRateAt(now, rate)
	}
	shared.limit = sharedLimit
	shared.bucket.setRateAt(now, sharedLimit.rate())
}

func (k *Keyed) bucket(key string, now time.Time) *tokenBucket {
	bucket, ok := k.buckets[key]
	if !ok {
		if len(k.buckets) >= maxBuckets {
			for other, b := range k.buckets {
				if b.tokensAt(now) >= float64(k.limit.Burst) {
					delete(k.buckets, other)
				}
			}
		}
		bucket = newTokenBucket(k.limit)
		k.buckets[key] = bucket
	}
	return bucket
}

type Bucket struct {
	limit  Limit
	bucket *tokenBucket
}

func NewBucket(limit Limit) *Bucket {
	return &Bucket{limit: limit, bucket: newTokenBucket(limit)}
}

const noLimit = math.MaxFloat64

func every(interval time.Duration) float64 {
	if interval <= 0 {
		return noLimit
	}
	return 1 / interval.Seconds()
}

type tokenBucket struct {
	rate   float64
	burst  int
	tokens float64
	last   time.Time
}

func newTokenBucket(limit Limit) *tokenBucket {
	return &tokenBucket{rate: limit.rate(), burst: limit.Burst, tokens: float64(limit.Burst)}
}

func (b *tokenBucket) tokensAt(now time.Time) float64 {
	last := b.last
	if now.Before(last) {
		last = now
	}
	return min(b.tokens+now.Sub(last).Seconds()*b.rate, float64(b.burst))
}

// A take stamped before b's last update spends its request at that update's time: b already
// holds the refill up to last, so last stays where it is, since moving it back to now would
// refill the time from now to last a second time at the next call.
func (b *tokenBucket) allowAt(now time.Time) bool {
	if b.rate == noLimit {
		return true
	}
	tokens := b.tokensAt(now) - 1
	if b.burst < 1 || tokens < 0 && -tokens/b.rate*float64(time.Second) >= 1 {
		return false
	}
	b.tokens = tokens
	if now.After(b.last) {
		b.last = now
	}
	return true
}

// A change stamped before last leaves last where it is, as allowAt does, so it refills no time
// twice.
func (b *tokenBucket) setRateAt(now time.Time, rate float64) {
	b.tokens, b.rate = b.tokensAt(now), rate
	if now.After(b.last) {
		b.last = now
	}
}

func (b *tokenBucket) giveBackAt(now time.Time) {
	b.tokens = min(b.tokensAt(now)+1, float64(b.burst))
	if now.After(b.last) {
		b.last = now
	}
}
