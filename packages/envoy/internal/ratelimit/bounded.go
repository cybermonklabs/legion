package ratelimit

import (
	"math"
	"sync"
	"time"
)

// Bounded is one Limit applied to each key separately, as Keyed is, for keys its caller cannot
// bound, keeping at most a fixed number of buckets. A bucket that is full again is a fresh one, so
// its key's state has expired, and it is dropped whenever a new key needs its room. A bucket that
// is not full holds what its key spent, and dropping it would hand that key its burst again, so
// where every bucket kept is such a one, a new key gets no bucket and its take is refused NoRoom:
// the caller refuses that request with the reason, and the memory a flood of new keys takes stays
// bounded with no key's spending forgotten. Keyed, by contrast, keeps a bucket for every key it
// meets once none of its kept buckets is full.
type Bounded struct {
	limit   Limit
	most    int
	mu      sync.Mutex
	buckets map[string]*tokenBucket
}

// NewBounded gives every key its own bucket of limit, keeping at most most buckets at once.
func NewBounded(limit Limit, most int) *Bounded {
	return &Bounded{limit: limit, most: most, buckets: map[string]*tokenBucket{}}
}

// Take is what Bounded.TakeAt answers.
type Take int

const (
	// Taken is a take that took one request of its key's bucket.
	Taken Take = iota
	// Empty is a take whose key's bucket holds no request.
	Empty
	// NoRoom is a take whose key has no bucket, while the most buckets the Bounded keeps are kept
	// and none of them is full.
	NoRoom
)

// TakeAt takes one request of key's bucket at now, making the bucket full first where key has
// none, and answers Taken. Otherwise it takes nothing and answers why, with the wait after which a
// take could be answered otherwise: Empty with the wait until key's bucket holds one request, and
// NoRoom with the wait until the first of the kept buckets is full again, when a new key can have
// its room.
func (b *Bounded) TakeAt(key string, now time.Time) (Take, time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	bucket, ok := b.buckets[key]
	if !ok {
		if len(b.buckets) >= b.most {
			if wait := b.dropFullAt(now); len(b.buckets) >= b.most {
				return NoRoom, wait
			}
		}
		bucket = newTokenBucket(b.limit)
		b.buckets[key] = bucket
	}
	if !bucket.allowAt(now) {
		return Empty, time.Duration((1 - bucket.tokensAt(now)) * float64(b.limit.Every))
	}
	return Taken, 0
}

// Forget drops key's bucket, whatever it holds: for a caller that learns after its take that key
// names nothing it bounds, such as a credential the server refused, whose requests another bound
// holds. A later take of key finds a full bucket.
func (b *Bounded) Forget(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.buckets, key)
}

// dropFullAt drops every bucket that is full at now and answers how long the first of the rest
// takes to be full. The caller holds b.mu.
func (b *Bounded) dropFullAt(now time.Time) time.Duration {
	soonest := time.Duration(math.MaxInt64)
	for key, bucket := range b.buckets {
		missing := float64(bucket.burst) - bucket.tokensAt(now)
		if missing <= 0 {
			delete(b.buckets, key)
			continue
		}
		soonest = min(soonest, time.Duration(missing*float64(b.limit.Every)))
	}
	return soonest
}
