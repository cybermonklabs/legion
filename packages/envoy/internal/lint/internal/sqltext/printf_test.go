package sqltext_test

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// argument is an argument of fmt.Sprintf that prints its own position, <aN>, under any verb, so
// fmt's output names the argument each verb took; an int underneath, it serves a * as its width
// or precision too.
type argument int

func (a argument) Format(state fmt.State, _ rune) {
	fmt.Fprintf(state, "<a%d>", int(a))
}

// took reads fmt's output: an argument a verb took, <aN>; a verb that took none, a bad index's
// %!v(BADINDEX) or a %%'s %; and any other complaint of fmt, %!, which no format here makes.
var took = regexp.MustCompile(`<a([0-9]+)>|%!.\(BADINDEX\)|%!|%`)

// Directive answers, verb by verb, the argument fmt.Sprintf takes for that verb, and -1 exactly
// where fmt takes none: for a %%, and for a verb whose index fmt refuses. Each format has the four
// arguments it needs at most, so no index here is past the last one.
func TestEachVerbTakesTheArgumentFmtTakes(t *testing.T) {
	t.Parallel()
	arguments := []any{argument(0), argument(1), argument(2), argument(3)}
	for _, format := range []string{
		"%s %s",
		"%[2]s %[1]s",
		"%[1]s %[1]s %s",   // the verb after an index takes the argument after it
		"%[0]s %s",         // an index below 1
		"%[-1]s %s",        // an index that is not digits
		"%[+1]s %s",        // the same
		"%[x]s %s",         // the same
		"%[]s %s",          // an index with no digits
		"%[123456789]s %s", // an index past fmt's bound, a million
		"%[1s %s",          // a [ with no ]: the reading moves past the [ alone, and 1 is the width
		"%[1s %[2]s %s",    // a [ whose first ] closes the next directive's index: the two are one
		"%[1][2]s %s",      // a second index right after the first: fmt reads its [ as the verb
		"%[3]2d %s",        // an index before a width in digits, which moves the next argument still
		"%[3].2d %s",       // an index before a precision, the same
		"%.[3]2d %s",       // an index before a precision's digits, which fmt takes
		"%*d %s",           // a star takes an argument of its own
		"%.*s %s",          // a star's precision, the same
		"%[2]*d %s",        // a star through an index
		"%[3]*.[2]*d %s",   // two stars, each through an index
		"%[0]*d %s",        // a star after an index below 1 takes the next argument still
		"%[x]*d %s",        // a star after an index that is not digits, the same
		"%.[0]*d %s",       // a star's precision after an index below 1, the same
		"%% %s",            // %% takes none
		"%[2]% %s",         // %% after an index takes none, and the index moves the next argument
		"%-5s %s",          // a flag and a width
		"%+#08.3v %s",      // flags, a width and a precision
		"%. %s",            // a precision with no digits, and the space after it the verb
	} {
		var reading sqltext.Printf
		var answered []int
		for at := 0; at < len(format); at++ {
			if format[at] != '%' {
				continue
			}
			_, end, taken := reading.Directive(format, at)
			answered = append(answered, taken)
			at = end - 1
		}
		output, _, _ := strings.Cut(fmt.Sprintf(format, arguments...), "%!(EXTRA ")
		var printed []int
		for _, match := range took.FindAllStringSubmatch(output, -1) {
			switch {
			case match[1] != "":
				n, err := strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
				printed = append(printed, n)
			case match[0] == "%!":
				t.Fatalf("%q: fmt.Sprintf prints %q, a complaint this test does not read", format, output)
			default:
				printed = append(printed, -1)
			}
		}
		if !slices.Equal(answered, printed) {
			t.Errorf("%q: Directive answers arguments %v, and fmt.Sprintf takes %v (it prints %q)", format, answered, printed, output)
		}
	}
}
