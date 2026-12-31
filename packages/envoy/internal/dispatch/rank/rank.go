// Package rank makes keys that sort between two others, byte by byte. Keys and bounds are made of
// the 62 characters of alphabet, in their byte order; a bound with another character is outside
// what the package answers for. Between bounds that do not end in '0' it makes a key that does not
// end in '0' either, so there is always room for another key below it. A bound made elsewhere may
// end in '0', as the zero-padded row numbers migration 0015 wrote into issues.rank do. Where next
// is prev followed by k '0's, only the k-1 keys of prev followed by fewer '0's sort between them;
// between any other ordered bounds, any number of keys do (Fits, Spread).
package rank

import "strings"

const alphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

// Fits reports whether a key sorts strictly between prev and next ("" for either is unbounded).
func Fits(prev, next string) bool {
	return fit(prev, next, 1)
}

// Spread makes n keys in their order after prev and before next, "" for either being unbounded,
// or reports false where fewer than n fit. It makes them from next down, each the key Between
// makes below the one above it, so where only a run of '0's makes room they take its longest keys.
func Spread(prev, next string, n int) ([]string, bool) {
	if !fit(prev, next, n) {
		return nil, false
	}
	keys := make([]string, n)
	for i := n - 1; i >= 0; i-- {
		next = Between(prev, next)
		keys[i] = next
	}
	return keys, true
}

func fit(prev, next string, n int) bool {
	if next == "" {
		return true
	}
	if prev >= next {
		return n <= 0
	}
	zeros, prefixed := strings.CutPrefix(next, prev)
	return !prefixed || strings.Trim(zeros, "0") != "" || len(zeros)-1 >= n
}

// Between makes a key that sorts after prev and before next, "" for either being unbounded. It
// panics where prev does not sort before next. Where next is prev followed by one '0', no key fits
// (Fits), and Between answers prev followed by "0U", which sorts after next: the answer it gave
// before Fits existed, kept for a caller that does not ask Fits first, so a place it cannot make
// stays the place it made before rather than a panic.
func Between(prev, next string) string {
	if prev != "" && next != "" && prev >= next {
		panic("rank bounds must be ordered")
	}
	if prev == "" {
		return before(next)
	}
	if next == "" {
		return after(prev)
	}

	common := 0
	for common < len(prev) && common < len(next) && prev[common] == next[common] {
		common++
	}
	if common == len(prev) {
		return prev + before(next[common:])
	}

	prevDigit := digit(prev[common])
	nextDigit := digit(next[common])
	if nextDigit-prevDigit > 1 {
		return prev[:common] + string(alphabet[(prevDigit+nextDigit)/2])
	}
	return prev[:common+1] + after(prev[common+1:])
}

func after(prev string) string {
	for i := range len(prev) {
		if d := digit(prev[i]); d < len(alphabet)-1 {
			return prev[:i] + string(alphabet[d+1])
		}
	}
	return prev + "U"
}

func before(next string) string {
	if next == "" {
		return "U"
	}
	upper := digit(next[0])
	switch {
	case upper > 1:
		return string(alphabet[upper/2])
	case upper == 1 && strings.Trim(next[1:], "0") == "":
		return "0U"
	case upper == 0 && strings.Trim(next, "0") == "":
		if len(next) == 1 {
			return "0U"
		}
		return next[:len(next)-1]
	}
	return string(alphabet[0]) + before(next[1:])
}

func digit(char byte) int {
	switch {
	case char >= '0' && char <= '9':
		return int(char - '0')
	case char >= 'A' && char <= 'Z':
		return int(char-'A') + 10
	case char >= 'a' && char <= 'z':
		return int(char-'a') + 36
	default:
		panic("rank contains non-base62 character")
	}
}
