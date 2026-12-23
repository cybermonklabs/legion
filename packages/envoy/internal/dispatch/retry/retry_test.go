package retry

import (
	"math"
	"testing"
	"time"
)

const (
	ms     = time.Millisecond
	sec    = time.Second
	minute = time.Minute
)

// queueBackoff is the schedule of the durable retry queues (Delay): 1 s doubling to 5 min.
var queueBackoff = Backoff{Base: time.Second, Cap: 5 * time.Minute}

// drawBottom and drawTop stand in for rand.Int64N at the two ends of what it answers: 0, and one
// less than the bound it is handed.
func drawBottom(int64) int64 { return 0 }
func drawTop(n int64) int64  { return n - 1 }

// randomBottom and randomTop stand in for rand.Float64 at the two ends of what it answers: 0, and
// the float64 just below 1.
func randomBottom() float64 { return 0 }
func randomTop() float64    { return math.Nextafter(1, 0) }

func TestDelayDoublesUpToTheMax(t *testing.T) {
	t.Parallel()
	cases := []struct {
		attempts int
		want     time.Duration
	}{
		{-1, time.Second},
		{0, time.Second},
		{1, time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 16 * time.Second},
		{6, 32 * time.Second},
		{7, 64 * time.Second},
		{8, 128 * time.Second},
		{9, 256 * time.Second},
		{10, 5 * time.Minute},
		{11, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := Delay(tc.attempts); got != tc.want {
			t.Errorf("Delay(%d) = %v, want %v", tc.attempts, got, tc.want)
		}
	}
}

func TestABackoffDoublesFromItsBaseToItsCap(t *testing.T) {
	t.Parallel()
	want := []time.Duration{1 * sec, 2 * sec, 4 * sec, 8 * sec, 16 * sec, 32 * sec, 64 * sec, 128 * sec, 256 * sec, 5 * minute, 5 * minute, 5 * minute}
	for i, w := range want {
		if got := queueBackoff.Ceiling(i + 1); got != w {
			t.Errorf("Ceiling(%d) = %v, want %v", i+1, got, w)
		}
	}
}

func TestABackoffReadsAnAttemptBelowOneAsTheFirst(t *testing.T) {
	t.Parallel()
	for _, attempt := range []int{0, -1} {
		if got := queueBackoff.Ceiling(attempt); got != time.Second {
			t.Errorf("Ceiling(%d) = %v, want the first wait, 1s", attempt, got)
		}
		if got := queueBackoff.Wait(attempt); got != time.Second {
			t.Errorf("Wait(%d) = %v, want the first wait, 1s", attempt, got)
		}
	}
}

func TestNextStartsAtTheBaseAndDoublesToTheCap(t *testing.T) {
	t.Parallel()
	cases := []struct {
		previous, want time.Duration
	}{
		{0, time.Second},
		{-1, time.Second},
		{time.Second, 2 * time.Second},
		{1500 * ms, 3 * time.Second},
		{200 * time.Second, 5 * time.Minute},
		{5 * time.Minute, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := queueBackoff.Next(tc.previous); got != tc.want {
			t.Errorf("Next(%v) = %v, want %v", tc.previous, got, tc.want)
		}
	}
}

func TestABackoffNeverOverflows(t *testing.T) {
	t.Parallel()
	longest := time.Duration(math.MaxInt64)
	for _, b := range []Backoff{queueBackoff, {Base: time.Second, Cap: longest}} {
		for _, attempt := range []int{64, 1000, math.MaxInt} {
			if got := b.Ceiling(attempt); got != b.Cap {
				t.Errorf("%+v: Ceiling(%d) = %v, want the cap %v", b, attempt, got, b.Cap)
			}
		}
		for _, previous := range []time.Duration{longest/2 + 1, longest - 1, longest} {
			if got := b.Next(previous); got != b.Cap {
				t.Errorf("%+v: Next(%v) = %v, want the cap %v", b, previous, got, b.Cap)
			}
		}
	}
	added := Backoff{Base: time.Second, Cap: longest, Jitter: AddUpToCeilingOver(1, drawTop)}
	if got := added.Wait(1000); got != longest {
		t.Errorf("a wait that adds up to its whole ceiling to the longest ceiling = %v, want %v", got, longest)
	}
	full := Backoff{Base: time.Second, Cap: longest, Jitter: DrawBelowCeiling(randomTop)}
	if got := full.Wait(1000); got <= 0 || got >= longest {
		t.Errorf("a wait drawn below the longest ceiling = %v, want within (0, %v)", got, longest)
	}
}

func TestACapBelowItsBaseReadsAsTheBase(t *testing.T) {
	t.Parallel()
	b := Backoff{Base: 2 * time.Second, Cap: time.Second}
	for _, attempt := range []int{1, 2, 10} {
		if got := b.Ceiling(attempt); got != 2*time.Second {
			t.Errorf("Ceiling(%d) = %v, want the base, 2s", attempt, got)
		}
	}
	for _, previous := range []time.Duration{0, time.Second, 2 * time.Second, time.Minute} {
		if got := b.Next(previous); got != 2*time.Second {
			t.Errorf("Next(%v) = %v, want the base, 2s", previous, got)
		}
	}
}

func TestEachJitterStaysWithinItsBounds(t *testing.T) {
	t.Parallel()
	ceiling := 10 * time.Second
	cases := []struct {
		name   string
		jitter Jitter
		want   time.Duration
	}{
		{"no jitter", Jitter{}, ceiling},
		{"added half, its draw at 0", AddUpToCeilingOver(2, drawBottom), ceiling},
		{"added half, its draw at its top", AddUpToCeilingOver(2, drawTop), ceiling + ceiling/2},
		{"full, its draw at 0", DrawBelowCeiling(randomBottom), 0},
		{"full, its draw just below 1", DrawBelowCeiling(randomTop), ceiling - time.Nanosecond},
	}
	for _, tc := range cases {
		b := Backoff{Base: ceiling, Cap: ceiling, Jitter: tc.jitter}
		if got := b.Wait(1); got != tc.want {
			t.Errorf("%s: Wait(1) = %v, want %v", tc.name, got, tc.want)
		}
		if got := b.Ceiling(1); got != ceiling {
			t.Errorf("%s: Ceiling(1) = %v, want %v with no jitter", tc.name, got, ceiling)
		}
	}
	var handed int64
	odd := Backoff{Base: 3, Cap: 3, Jitter: AddUpToCeilingOver(2, func(n int64) int64 { handed = n; return n - 1 })}
	if got := odd.Wait(1); got != 4 || handed != 2 {
		t.Errorf("a 3ns ceiling's added half drew from [0, %d) and waited %v, want [0, 2) and 4ns", handed, got)
	}
}

// reading is how a schedule row reads its waits, as its caller does.
type reading int

const (
	// byAttempt: the n'th wait is Ceiling(n).
	byAttempt reading = iota
	// byAttemptJittered: the n'th wait is Wait(n).
	byAttemptJittered
	// byPrevious: the first wait is Next(from), and each later one Next of the one before.
	byPrevious
)
