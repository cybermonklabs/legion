package graphstore

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rank"
)

func TestTheNextTimePlaceIsTheLeastTimePlaceAfterAPlace(t *testing.T) {
	t.Parallel()
	key := SiblingPlaceTime(time.Date(2026, 12, 29, 4, 30, 0, 123456000, time.UTC), "0e5c4f1a-6a77-4b8a-9d2e-3c4b5a69788f")
	zeros := func(n int) string { return strings.Repeat("0", n) }
	for _, test := range []struct {
		name, place, want string
		more              bool
	}{
		{"a time place whose last digit is f", key, key[:50] + "90", true},
		{"a time place whose last digit is below f", key[:51] + "3", key[:51] + "4", true},
		{"a rank made after a time place", key + "U", key[:50] + "90", true},
		{"a rank whose last character is no hex digit", key[:51] + "g", key[:50] + "90", true},
		{"a rank that starts time places", "1", "1" + zeros(51), true},
		{"a rank with a letter among the digits of the time", "2026122904U", "2026122905" + zeros(42), true},
		{"a rank above every time place", "U", "", false},
	} {
		if next, more := nextTimePlace(test.place); next != test.want || more != test.more {
			t.Errorf("%s: nextTimePlace(%q) = %q, %v; want %q, %v", test.name, test.place, next, more, test.want, test.more)
		}
	}

	random := rand.New(rand.NewPCG(1, 2))
	timePlace := func() string {
		at := time.Date(2026, 12, 29, 4, 30, 0, 0, time.UTC).Add(time.Duration(random.IntN(2_000_000)) * time.Microsecond)
		return SiblingPlaceTime(at, fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", random.Uint32(), random.IntN(1<<16), random.IntN(1<<16), random.IntN(1<<16), random.Uint64()&(1<<48-1)))
	}
	for range 2000 {
		a, b := timePlace(), timePlace()
		if a > b {
			a, b = b, a
		}
		place := a
		if a != b && rank.Fits(a, b) {
			place = rank.Between(a, b)
		}
		next, more := nextTimePlace(place)
		if !more || next <= place || len(next) != timePlaceLength || strings.Trim(next[:timePlaceDigits], "0123456789") != "" ||
			strings.Trim(next[timePlaceDigits:], "0123456789abcdef") != "" {
			t.Fatalf("nextTimePlace(%q) = %q, %v: want a time place after it", place, next, more)
		}
		if b > place && b < next {
			t.Fatalf("the time place %q lies between %q and its next time place %q", b, place, next)
		}
	}
}
