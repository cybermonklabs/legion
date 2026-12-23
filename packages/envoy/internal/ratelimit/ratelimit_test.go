package ratelimit

import (
	"fmt"
	"math"
	"testing"
	"time"
)

var t0 = time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)

func TestKeyedAllowsABurstThenOnePerEveryForEachKey(t *testing.T) {
	k := NewKeyed(Limit{Every: time.Minute, Burst: 2})
	if !k.AllowAt("a", t0) || !k.AllowAt("a", t0) {
		t.Fatal("a burst of 2 was refused")
	}
	if k.AllowAt("a", t0) {
		t.Fatal("a third request inside the burst was allowed")
	}
	if !k.AllowAt("b", t0) {
		t.Fatal("a's requests spent b's bucket")
	}
	if k.AllowAt("a", t0.Add(time.Minute-time.Second)) {
		t.Fatal("a's bucket refilled before Every passed")
	}
	if !k.AllowAt("a", t0.Add(time.Minute)) {
		t.Fatal("a's bucket did not refill once Every passed")
	}
}

func TestKeyedDropsOnlyFullBucketsAtItsBound(t *testing.T) {
	k := NewKeyed(Limit{Every: time.Minute, Burst: 1})
	for i := range maxBuckets - 1 {
		k.AllowAt(fmt.Sprintf("idle-%d", i), t0)
	}
	t1 := t0.Add(time.Minute)
	if !k.AllowAt("flood", t1) {
		t.Fatal("flood's first request was refused")
	}
	if !k.AllowAt("newcomer", t1) {
		t.Fatal("a new key was refused at the bound")
	}
	if k.AllowAt("flood", t1) {
		t.Fatal("flood's spent bucket was dropped at the bound, giving it a fresh burst")
	}
	if n := len(k.buckets); n > maxBuckets {
		t.Fatalf("kept %d buckets, want at most %d", n, maxBuckets)
	}
}

func TestAKeyFloodingItsOwnLimitSpendsNothingShared(t *testing.T) {
	perKey := Limit{Every: time.Hour, Burst: 1}
	k, shared := NewKeyed(perKey), NewBucket(Limit{Every: time.Hour, Burst: 2})
	if _, ok := k.AllowBothAt("flood", shared, t0); !ok {
		t.Fatal("flood's first request was refused")
	}
	for i := range 5 {
		if refused, ok := k.AllowBothAt("flood", shared, t0); ok || refused != perKey {
			t.Fatalf("flood's request %d = %+v, %v; want refused by its own limit", i+2, refused, ok)
		}
	}
	if _, ok := k.AllowBothAt("other", shared, t0); !ok {
		t.Fatal("another key's first request was refused: the flood spent the shared bucket")
	}
}

func TestASharedRefusalSpendsNothingOfTheKeys(t *testing.T) {
	all := Limit{Every: time.Second, Burst: 1}
	k, shared := NewKeyed(Limit{Every: time.Hour, Burst: 1}), NewBucket(all)
	if _, ok := k.AllowBothAt("other", shared, t0); !ok {
		t.Fatal("other's first request was refused")
	}
	for i := range 3 {
		if refused, ok := k.AllowBothAt("caller", shared, t0); ok || refused != all {
			t.Fatalf("caller's request %d = %+v, %v; want refused by the shared limit", i+1, refused, ok)
		}
	}
	if _, ok := k.AllowBothAt("caller", shared, t0.Add(time.Second)); !ok {
		t.Fatal("caller was refused once the shared bucket refilled: the shared refusals spent its own bucket")
	}
}

func TestAGivenBackRequestComesBackAfterALaterTake(t *testing.T) {
	limit := Limit{Every: time.Minute / 60, Burst: 60}
	later := 3 * limit.Every
	for _, row := range []struct {
		name      string
		spent     int
		givenBack time.Duration
		want      int
	}{
		{"an emptied bucket", limit.Burst - 1, later, 3},
		{"a bucket refilled close to its burst", 0, later + limit.Every/2, limit.Burst},
		{"a give-back stamped before the later take", limit.Burst - 1, later - limit.Every, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			k := NewKeyed(limit)
			for range row.spent {
				k.AllowAt("a", t0)
			}
			giveBack, ok := k.TakeAt("a", t0)
			if !ok {
				t.Fatal("the take to give back was refused")
			}
			if _, ok := k.TakeAt("a", t0.Add(later)); !ok {
				t.Fatal("the key's later take was refused")
			}
			giveBack(t0.Add(row.givenBack))
			giveBack(t0.Add(row.givenBack))
			at := t0.Add(max(row.givenBack, later))
			taken := 0
			for taken <= limit.Burst && k.AllowAt("a", at) {
				taken++
			}
			if taken != row.want {
				t.Fatalf("after the give-back a's bucket allowed %d requests, want %d", taken, row.want)
			}
			if wait := k.WaitAt("a", at); wait != limit.Every {
				t.Fatalf("after its %d requests a's bucket waits %s, want %s", taken, wait, limit.Every)
			}
		})
	}
}

func TestARefusedTakeSpendsNothing(t *testing.T) {
	k := NewKeyed(Limit{Every: time.Minute, Burst: 1})
	if _, ok := k.TakeAt("a", t0); !ok {
		t.Fatal("a's first take was refused")
	}
	for i := range 3 {
		if giveBack, ok := k.TakeAt("a", t0.Add(time.Duration(i)*time.Second)); ok || giveBack != nil {
			t.Fatalf("a's take %d inside its empty bucket = %v, want refused with no give-back", i+2, ok)
		}
	}
	if _, ok := k.TakeAt("a", t0.Add(time.Minute)); !ok {
		t.Fatal("a's bucket did not refill once Every passed: the refused takes spent it")
	}
}

func TestKeyedWaitAt(t *testing.T) {
	k := NewKeyed(Limit{Every: 15 * time.Second, Burst: 1})
	if wait := k.WaitAt("unseen", t0); wait != 0 {
		t.Fatalf("a key with no bucket waits %s, want 0: a new bucket is full", wait)
	}
	if _, made := k.buckets["unseen"]; made {
		t.Fatal("WaitAt made a bucket for the key it was asked about")
	}

	giveBack, ok := k.TakeAt("full", t0)
	if !ok {
		t.Fatal("the take that makes a full bucket was refused")
	}
	giveBack(t0)
	if wait := k.WaitAt("full", t0); wait != 0 {
		t.Fatalf("a full bucket waits %s, want 0", wait)
	}

	if _, ok := k.TakeAt("a", t0); !ok {
		t.Fatal("a's first take was refused")
	}
	if wait := k.WaitAt("a", t0); wait != 15*time.Second {
		t.Fatalf("at the take a waits %s, want 15s", wait)
	}
	wait := k.WaitAt("a", t0.Add(5*time.Second))
	if wait != 10*time.Second {
		t.Fatalf("5 s after the take a waits %s, want 10s", wait)
	}
	if seconds := RetryAfterSeconds(wait); seconds != 10 {
		t.Fatalf("RetryAfterSeconds(%s) = %d, want 10", wait, seconds)
	}
	if wait := k.WaitAt("a", t0.Add(15*time.Second)); wait != 0 {
		t.Fatalf("15 s after the take a waits %s, want 0: its bucket holds its request again", wait)
	}

	if seconds := RetryAfterSeconds(time.Nanosecond); seconds != 1 {
		t.Fatalf("RetryAfterSeconds(1ns) = %d, want 1", seconds)
	}
	if got := int64(RetryAfterSeconds(math.MaxInt64)); got != 9_223_372_036 {
		t.Fatalf("RetryAfterSeconds(MaxInt64) = %d, want 9223372036", got)
	}
}

func TestSetRatesAtKeepsEachKeysTokensAndSlowsItsRefill(t *testing.T) {
	k := NewKeyed(Limit{Every: time.Second, Burst: 2})
	free := Limit{Every: time.Millisecond, Burst: 1000}
	shared := NewBucket(free)
	if _, ok := k.AllowBothAt("a", shared, t0); !ok {
		t.Fatal("a's first request was refused")
	}
	slower := Limit{Every: 10 * time.Second, Burst: 2}
	k.SetRatesAt(t0, slower, shared, free)
	if got := k.Every(); got != slower.Every {
		t.Fatalf("Every() = %s after the change, want %s", got, slower.Every)
	}
	if _, ok := k.AllowBothAt("a", shared, t0); !ok {
		t.Fatal("the request a's bucket still held was refused: the rate change emptied it")
	}
	if refused, ok := k.AllowBothAt("a", shared, t0.Add(time.Second)); ok || refused != slower {
		t.Fatalf("a's request one second on = %+v, %v; want refused by the new rate, which gives one back every %s", refused, ok, slower.Every)
	}
	if _, ok := k.AllowBothAt("a", shared, t0.Add(slower.Every)); !ok {
		t.Fatal("a's bucket did not refill once the new Every passed")
	}
	if _, ok := k.AllowBothAt("b", shared, t0.Add(slower.Every)); !ok {
		t.Fatal("a key first seen after the change was refused its burst")
	}
}

func TestSetRatesAtMovesTheSharedBucketAndItsRefusal(t *testing.T) {
	free := Limit{Every: time.Millisecond, Burst: 1000}
	k, shared := NewKeyed(free), NewBucket(Limit{Every: time.Second, Burst: 1})
	if _, ok := k.AllowBothAt("a", shared, t0); !ok {
		t.Fatal("the shared bucket refused the first request of its burst")
	}
	slower := Limit{Every: 5 * time.Second, Burst: 1}
	k.SetRatesAt(t0, free, shared, slower)
	if refused, ok := k.AllowBothAt("a", shared, t0.Add(time.Second)); ok || refused != slower {
		t.Fatalf("a request one second on = %+v, %v; want refused by the new shared rate of one every %s", refused, ok, slower.Every)
	}
	if _, ok := k.AllowBothAt("a", shared, t0.Add(slower.Every)); !ok {
		t.Fatal("the shared bucket did not refill once its new Every passed")
	}
}

// TestPerSecondKeepsAnExactRate exercises a rate no whole nanosecond interval can represent, 2,800
// a second: refilled at its rounded-down Every, 357,142 ns, a bucket gains about 1.1 requests more
// over the 500 seconds here and allows one request past a second's count. A new keyed bucket, the
// shared bucket, and a rate change of each (SetRatesAt) keep the exact rate. A request passes
// only when both buckets allow it, so a row holds one bucket to the rate with the other unlimited,
// and is the one that fails when that bucket gains the extra request: the keyed bucket alone, the
// shared bucket alone, and both. Key a's bucket exists before a change, so the change itself
// moves that bucket's rate rather than a bucket made after it.
//
// Controls: SetRatesAt moving key a's bucket to every(address.Every), and the keyed row's change
// fails; moving the shared bucket to every(sharedLimit.Every), and the shared row's change fails.
func TestPerSecondKeepsAnExactRate(t *testing.T) {
	limit, unlimited := PerSecond(2800, 22400), PerSecond(0, 22400)
	for _, row := range []struct {
		name          string
		keyed, shared Limit
	}{
		{"both buckets", limit, limit},
		{"the keyed bucket", limit, unlimited},
		{"the shared bucket", unlimited, limit},
	} {
		for _, changed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s changed=%t", row.name, changed), func(t *testing.T) {
				keyed, shared := NewKeyed(row.keyed), NewBucket(row.shared)
				if changed {
					slow := Limit{Every: time.Second, Burst: limit.Burst}
					keyed, shared = NewKeyed(slow), NewBucket(slow)
					keyed.mu.Lock()
					keyed.bucket("a", t0)
					keyed.mu.Unlock()
					keyed.SetRatesAt(t0, row.keyed, shared, row.shared)
				}
				take := func(at time.Time, count int) {
					t.Helper()
					for i := range count {
						if _, ok := keyed.AllowBothAt("a", shared, at); !ok {
							t.Fatalf("request %d of %d at %s refused", i+1, count, at.Sub(t0))
						}
					}
					if _, ok := keyed.AllowBothAt("a", shared, at); ok {
						t.Fatalf("request %d at %s allowed", count+1, at.Sub(t0))
					}
				}
				take(t0, 22400)
				for second := 1; second <= 500; second++ {
					take(t0.Add(time.Duration(second)*time.Second), 2800)
				}
			})
		}
	}
}

// TestATakeStampedBeforeTheLastTakeRefillsNoTimeTwice pins the bucket against the order in which
// concurrent callers reach its lock. Each caller reads the clock before it takes the lock (the
// broker's refuseAccountAddress passes time.Now() to AllowAt), so a take can carry a stamp before
// the bucket's last update. Such a take spends one request and leaves that update where it is:
// moving it back to the take's stamp refills the time between the two stamps again at the next
// take. The introspection bucket is 2,800 a second for each process.
func TestATakeStampedBeforeTheLastTakeRefillsNoTimeTwice(t *testing.T) {
	t.Run("one take stamped before the last", func(t *testing.T) {
		limit := Limit{Every: time.Second, Burst: 60}
		k := NewKeyed(limit)
		for range limit.Burst - 1 {
			k.AllowAt("a", t0)
		}
		// 1 request left at t0 and 4 at t0+3s, which this take leaves at 3.
		later := t0.Add(3 * time.Second)
		if !k.AllowAt("a", later) {
			t.Fatal("the take at t0+3s was refused")
		}
		// A caller that read the clock a second earlier and won the lock second spends one more.
		if !k.AllowAt("a", later.Add(-time.Second)) {
			t.Fatal("the take stamped t0+2s was refused")
		}
		taken := 0
		for taken <= limit.Burst && k.AllowAt("a", later) {
			taken++
		}
		if taken != 2 {
			t.Fatalf("at t0+3s a's bucket allowed %d more requests, want 2: a take stamped before the last one refilled its second again", taken)
		}
	})
	// SetRatesAt reads the clock before the lock too (the reread limiter passes time.Now()), so a
	// rate change stamped before the bucket's last take keeps that take's update as well.
	t.Run("a rate change stamped before the last take", func(t *testing.T) {
		limit := Limit{Every: time.Second, Burst: 60}
		k, shared := NewKeyed(limit), NewBucket(limit)
		for range limit.Burst - 1 {
			k.AllowAt("a", t0)
		}
		later := t0.Add(3 * time.Second)
		if !k.AllowAt("a", later) {
			t.Fatal("the take at t0+3s was refused")
		}
		k.SetRatesAt(later.Add(-time.Second), limit, shared, limit)
		taken := 0
		for taken <= limit.Burst && k.AllowAt("a", later) {
			taken++
		}
		if taken != 3 {
			t.Fatalf("at t0+3s a's bucket allowed %d more requests, want 3: a rate change stamped before the last take refilled its second again", taken)
		}
	})
	// Rounds 100 ms apart of 20 takes each, stamped in turn at the round's moment and 50 ms before
	// it, as callers whose clock reads cross at the lock while a burst drains. The bucket allows at
	// most its burst plus its refill over the span of the stamps, whichever bucket holds the limit.
	limit := PerSecond(10, 1000)
	for _, row := range []struct {
		name string
		take func(at time.Time) bool
	}{
		{"a key's bucket", func() func(time.Time) bool {
			k := NewKeyed(limit)
			return func(at time.Time) bool { return k.AllowAt("a", at) }
		}()},
		{"the shared bucket", func() func(time.Time) bool {
			k, shared := NewKeyed(PerSecond(0, 1)), NewBucket(limit)
			return func(at time.Time) bool { _, ok := k.AllowBothAt("a", shared, at); return ok }
		}()},
	} {
		t.Run("interleaved stamps, "+row.name, func(t *testing.T) {
			const rounds = 1000
			step := 100 * time.Millisecond
			allowed := 0
			for i := 1; i <= rounds; i++ {
				at := t0.Add(time.Duration(i) * step)
				for j := range 20 {
					stamp := at
					if j%2 == 1 {
						stamp = at.Add(-step / 2)
					}
					if row.take(stamp) {
						allowed++
					}
				}
			}
			span := time.Duration(rounds)*step - step/2
			bound := limit.Burst + int(span.Seconds()*10)
			if allowed > bound {
				t.Fatalf("%d requests allowed over %s of stamps, more than the burst of %d plus 10 a second (%d)", allowed, span, limit.Burst, bound)
			}
		})
	}
}
