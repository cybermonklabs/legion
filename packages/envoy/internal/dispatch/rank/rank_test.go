package rank

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

func TestBetweenProducesBase62KeyStrictlyBetweenBounds(t *testing.T) {
	tests := []struct {
		name       string
		prev, next string
	}{
		{name: "empty range", prev: "", next: ""},
		{name: "before first", prev: "", next: "U"},
		{name: "after last", prev: "U", next: ""},
		{name: "wide digit gap", prev: "A", next: "z"},
		{name: "adjacent digits", prev: "U", next: "V"},
		{name: "common prefix", prev: "Ua", next: "Ub"},
		{name: "prefix with zero", prev: "U", next: "U0U"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Between(tt.prev, tt.next)
			if got == "" {
				t.Fatal("Between returned an empty key")
			}
			if tt.prev != "" && !(tt.prev < got) {
				t.Fatalf("prev %q must sort before key %q", tt.prev, got)
			}
			if tt.next != "" && !(got < tt.next) {
				t.Fatalf("key %q must sort before next %q", got, tt.next)
			}
			for _, char := range got {
				if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", char) {
					t.Fatalf("key %q contains non-base62 character %q", got, char)
				}
			}
		})
	}
}

func TestBetweenSupportsRepeatedHeadInsertion(t *testing.T) {
	first := Between("", "")
	for range 1_024 {
		candidate := Between("", first)
		if !(candidate < first) {
			t.Fatalf("head insertion %q must sort before %q", candidate, first)
		}
		first = candidate
	}
}

func TestBetweenRepeatedMidpointsStayOrderedBoundedAndAvoidSmallestTrailingDigit(t *testing.T) {
	const lower, upper = "U", "V"
	previous := lower
	for index := range 200 {
		got := Between(previous, upper)
		if !(previous < got && got < upper) {
			t.Fatalf("midpoint %d = %q, want strictly between %q and %q", index, got, previous, upper)
		}
		if maxLen := 2 + index/32; len(got) > maxLen {
			t.Fatalf("midpoint %d = %q has length %d, want at most %d", index, got, len(got), maxLen)
		}
		if got[len(got)-1] == alphabet[0] {
			t.Fatalf("midpoint %d = %q ends in the smallest alphabet digit", index, got)
		}
		previous = got
	}
}

func TestBetweenTenThousandSuccessiveAppendsStayOrderedAndBounded(t *testing.T) {
	const appends = 10_000
	const maxLen = 1 + appends/32

	last := Between("", "")
	for range appends {
		next := Between(last, "")
		if !(last < next) {
			t.Fatalf("append must sort strictly after previous key: %q vs %q", last, next)
		}
		if len(next) > maxLen {
			t.Fatalf("key %q has length %d, want at most %d after %d appends", next, len(next), maxLen, appends)
		}
		last = next
	}
}

func TestBetweenAppendAfterLongKeyReturnsShortKey(t *testing.T) {
	tests := []struct {
		name string
		prev string
		want string
	}{
		{
			name: "run of the fallback digit",
			prev: strings.Repeat("U", 794),
			want: "V",
		},
		{
			name: "leading run of the alphabet's largest digit",
			prev: "zzzzUzzzz",
			want: "zzzzV",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := Between(tt.prev, "")
			if got != tt.want {
				t.Fatalf("Between(%q, \"\") = %q, want %q", tt.prev, got, tt.want)
			}
			if !(tt.prev < got) {
				t.Fatalf("key %q must sort after %q", got, tt.prev)
			}
		})
	}
}

func TestBetweenRandomizedInsertionsStayOrderedAndValid(t *testing.T) {
	rng := rand.New(rand.NewPCG(20260927, 20260927))
	var list []string

	for insertion := range 5_000 {
		pos := rng.IntN(len(list) + 1)
		prev, next := "", ""
		if pos > 0 {
			prev = list[pos-1]
		}
		if pos < len(list) {
			next = list[pos]
		}
		key := Between(prev, next)

		list = append(list, "")
		copy(list[pos+1:], list[pos:])
		list[pos] = key

		for index, got := range list {
			if index > 0 && !(list[index-1] < got) {
				t.Fatalf("after insertion %d, list not strictly sorted at index %d: %q >= %q", insertion, index, list[index-1], got)
			}
			for _, char := range got {
				if !strings.ContainsRune(alphabet, char) {
					t.Fatalf("after insertion %d, key %q contains non-base62 character %q", insertion, got, char)
				}
			}
			if got[len(got)-1] == alphabet[0] {
				t.Fatalf("after insertion %d, key %q ends in the smallest alphabet digit", insertion, got)
			}
		}
	}
}

// A key made elsewhere may end in '0': a time with an id (20 digits and 32 hex digits), or the
// zero-padded row number migration 0015 wrote into issues.rank. Between takes such keys as bounds,
// 50 keys in a row toward either bound, and a key that runs on from another in zeros alone, where
// the zeros leave room for one key fewer than they number.
func TestBetweenTakesKeysMadeOfTimesAndIdsOrRowNumbers(t *testing.T) {
	const (
		early = "20261229025303123456" + "0a1b2c3d4e5f60718293a4b5c6d7e8f0"
		late  = "20261229025304000000" + "00000000000000000000000000000000"
	)
	for _, bound := range []struct {
		name, prev, next       string
		towardPrev, towardNext int
	}{
		{"two times", early, late, 50, 50},
		{"before the first time", "", early, 50, 50},
		{"a time and a rank right after it", early, early + "U", 50, 50},
		{"a rank and a time it differs from", "202612290253032", late, 50, 50},
		{"a rank and a time that runs on from it in zeros", late[:15], late, 36, 1},
		{"a rank and a time that runs on from it in two zeros", late[:50], late, 1, 1},
		{"a key and a row number that runs on from it in two zeros", "000000000000000001", "00000000000000000100", 1, 1},
	} {
		if !Fits(bound.prev, bound.next) {
			t.Fatalf("%s: Fits(%q, %q) is false, want a key between them", bound.name, bound.prev, bound.next)
		}
		for toward, keys := range map[string]int{"prev": bound.towardPrev, "next": bound.towardNext} {
			prev, next := bound.prev, bound.next
			for range keys {
				key := Between(prev, next)
				if prev != "" && !(prev < key) || !(key < next) {
					t.Fatalf("%s, toward %s: Between(%q, %q) is %q, not between them", bound.name, toward, prev, next, key)
				}
				for _, char := range key {
					if !strings.ContainsRune(alphabet, char) {
						t.Fatalf("%s: key %q holds %q, outside the alphabet", bound.name, key, char)
					}
				}
				if toward == "prev" {
					next = key
				} else {
					prev = key
				}
			}
		}
	}
}

func TestNoKeyFitsBetweenAKeyAndItWithOneZeroMore(t *testing.T) {
	for _, bound := range []struct{ prev, next string }{{"U", "U0"}, {"", "0"}, {"V", "U"}, {"U", "U"}} {
		if Fits(bound.prev, bound.next) {
			t.Fatalf("Fits(%q, %q) is true, want false", bound.prev, bound.next)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Fatalf("Between(%q, %q) returned a key, want a panic", bound.prev, bound.next)
				}
			}()
			Between(bound.prev, bound.next)
		}()
	}
}

// Spread fails only where next is prev followed by k '0's and n is more than k-1, or where the
// bounds are out of order; anywhere else its keys are in order, strictly between the bounds and made
// of the alphabet. Checked on every pair of keys of up to three characters of 0, 1, U and z.
func TestSpreadMakesKeysInOrderWhereverThatManyFit(t *testing.T) {
	keys := []string{""}
	for _, last := range []int{0, 1, 2} {
		for _, key := range keys {
			if len(key) == last {
				for _, char := range "01Uz" {
					keys = append(keys, key+string(char))
				}
			}
		}
	}
	for _, prev := range keys {
		for _, next := range keys {
			ordered := prev == "" || next == "" || prev < next
			zeros, prefixed := strings.CutPrefix(next, prev)
			room := 1_000
			if next != "" && prefixed && strings.Trim(zeros, "0") == "" {
				room = len(zeros) - 1
			}
			for n := 1; n <= 4; n++ {
				spread, ok := Spread(prev, next, n)
				if want := ordered && n <= room; ok != want {
					t.Fatalf("Spread(%q, %q, %d) fits %t, want %t", prev, next, n, ok, want)
				}
				if ok != Fits(prev, next) && n == 1 {
					t.Fatalf("Spread(%q, %q, 1) fits %t where Fits says %t", prev, next, ok, !ok)
				}
				if !ok {
					continue
				}
				if len(spread) != n {
					t.Fatalf("Spread(%q, %q, %d) made %d keys", prev, next, n, len(spread))
				}
				below := prev
				for _, key := range spread {
					if key == "" || below != "" && !(below < key) || strings.Trim(key, alphabet) != "" {
						t.Fatalf("Spread(%q, %q, %d) made %q: not in order after %q, or outside the alphabet", prev, next, n, spread, prev)
					}
					below = key
				}
				if next != "" && !(below < next) {
					t.Fatalf("Spread(%q, %q, %d) made %q: its last key is not before %q", prev, next, n, spread, next)
				}
			}
		}
	}
}

func TestSpreadTakesTheLongestKeysOfARunOfZeros(t *testing.T) {
	spread, ok := Spread("K", "K0000", 2)
	if want := []string{"K00", "K000"}; !ok || !slices.Equal(spread, want) {
		t.Fatalf("Spread(K, K0000, 2) = %q, %t, want %q", spread, ok, want)
	}
}

// A key fits everywhere but where next is prev followed by one '0', or where the bounds are out of
// order; anywhere it fits, Between's is strictly between the bounds and made of the alphabet. Checked
// on every pair of keys of up to three characters of 0, 1, U and z.
func TestAKeyFitsWhereverTheBoundsLeaveRoom(t *testing.T) {
	t.Parallel()
	keys := []string{""}
	for _, last := range []int{0, 1, 2} {
		for _, key := range keys {
			if len(key) == last {
				for _, char := range "01Uz" {
					keys = append(keys, key+string(char))
				}
			}
		}
	}
	for _, prev := range keys {
		for _, next := range keys {
			ordered := prev == "" || next == "" || prev < next
			fits := Fits(prev, next)
			if want := ordered && next != prev+"0"; fits != want {
				t.Fatalf("Fits(%q, %q) is %t, want %t", prev, next, fits, want)
			}
			if !fits {
				continue
			}
			key := Between(prev, next)
			if key == "" || prev != "" && key <= prev || next != "" && key >= next || strings.Trim(key, alphabet) != "" {
				t.Fatalf("Between(%q, %q) is %q: not between them, or outside the alphabet", prev, next, key)
			}
		}
	}
}
