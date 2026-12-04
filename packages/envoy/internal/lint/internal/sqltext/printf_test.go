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
// %!v(BADINDEX), a missing argument's %!v(MISSING) or a %%'s %; a star's %!(BADWIDTH) or
// %!(BADPREC), which precedes its verb; and any other complaint of fmt, %!, which no format here
// makes.
var took = regexp.MustCompile(`<a([0-9]+)>|%!.\(BADINDEX\)|%!.\(MISSING\)|%!\(BADWIDTH\)|%!\(BADPREC\)|%!|%`)

// With a known argument count, Directive answers, verb by verb, the argument fmt.Sprintf takes for
// that verb: -1 where fmt takes none (a %%, or a verb whose index fmt refuses, including an index
// past the last argument), and the argument count where no argument remains for a good directive
// (fmt's MISSING). With the count unknown (the zero value), no index is refused for its size and a
// star or verb always takes the next argument.
func TestEachVerbTakesTheArgumentFmtTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		format    string
		arguments int
	}{
		{"%s %s", 4},
		{"%[2]s %[1]s", 4},
		{"%[1]s %[1]s %s", 4},   // the verb after an index takes the argument after it
		{"%[0]s %s", 4},         // an index below 1
		{"%[-1]s %s", 4},        // an index that is not digits
		{"%[+1]s %s", 4},        // the same
		{"%[x]s %s", 4},         // the same
		{"%[]s %s", 4},          // an index with no digits
		{"%[123456789]s %s", 4}, // an index past fmt's bound, a million
		{"%[1s %s", 4},          // a [ with no ]: the reading moves past the [ alone, and 1 is the width
		{"%[1s %[2]s %s", 4},    // a [ whose first ] closes the next directive's index: the two are one
		{"%[1][2]s %s", 4},      // a second index right after the first: fmt reads its [ as the verb
		{"%[3]2d %s", 4},        // an index before a width in digits, which moves the next argument still
		{"%[3].2d %s", 4},       // an index before a precision, the same
		{"%.[3]2d %s", 4},       // an index before a precision's digits, which fmt takes
		{"%*d %s", 4},           // a star takes an argument of its own
		{"%.*s %s", 4},          // a star's precision, the same
		{"%[2]*d %s", 4},        // a star through an index
		{"%[3]*.[2]*d %s", 4},   // two stars, each through an index
		{"%[0]*d %s", 4},        // a star after an index below 1 takes the next argument still
		{"%[x]*d %s", 4},        // a star after an index that is not digits, the same
		{"%.[0]*d %s", 4},       // a star's precision after an index below 1, the same
		{"%% %s", 4},            // %% takes none
		{"%[2]% %s", 4},         // %% after an index takes none, and the index moves the next argument
		{"%-5s %s", 4},          // a flag and a width
		{"%+#08.3v %s", 4},      // flags, a width and a precision
		{"%. %s", 4},            // a precision with no digits, and the space after it the verb
		{"%[9]s %s", 2},         // an index past the last argument leaves the next argument where it was
		{"%[9]*[1]d", 2},        // an index past the last argument before a star makes the directive bad, even with a good index after the star
		{"%[9]*[1]d %s", 2},     // and the good verb index still moves the next argument for a later verb
		{"%[5]d %s", 2},         // an index past the last argument: bad, then argument 0
		{"%s %[9]s %s", 2},      // argument 0, bad, then argument 1
		{"%[3]*[1]s", 1},        // an out-of-range star index with one argument
		{"%[3]*[1]s %s", 1},     // and a later verb takes argument 0
		{"%[3]*[1]s", 0},        // an out-of-range star index with no argument (BADWIDTH and BADINDEX)
		{"%s %s", 1},            // a plain verb past the last argument (MISSING)
		{"%s %s %s", 1},         // repeated verbs past the last argument stay at the count
		{"%s %*s", 1},           // a star past the last argument (BADWIDTH and MISSING)
		{"%s %*[1]s", 1},        // a star past the last argument followed by a good verb index
		{"%s %.*s", 1},          // a precision star past the last argument (BADPREC and MISSING)
		{"%s %[1]s", 0},         // MISSING then BADINDEX with zero arguments
		{"%s %[0]s", 1},         // BADINDEX takes precedence over MISSING
	} {
		arguments := make([]any, tc.arguments)
		for i := range arguments {
			arguments[i] = argument(i)
		}
		reading := sqltext.NewPrintf(tc.arguments)
		var answered []int
		for at := 0; at < len(tc.format); at++ {
			if tc.format[at] != '%' {
				continue
			}
			_, end, taken := reading.Directive(tc.format, at)
			answered = append(answered, taken)
			at = end - 1
		}
		output, _, _ := strings.Cut(fmt.Sprintf(tc.format, arguments...), "%!(EXTRA ")
		var printed []int
		for _, match := range took.FindAllStringSubmatch(output, -1) {
			switch {
			case match[1] != "":
				n, err := strconv.Atoi(match[1])
				if err != nil {
					t.Fatal(err)
				}
				printed = append(printed, n)
			case match[0] == "%!(BADWIDTH)" || match[0] == "%!(BADPREC)":
				// A star's width or precision complaint precedes the verb's own output.
			case strings.HasSuffix(match[0], "(MISSING)"):
				printed = append(printed, tc.arguments)
			case match[0] == "%!":
				t.Fatalf("%q (%d args): fmt.Sprintf prints %q, a complaint this test does not read", tc.format, tc.arguments, output)
			default:
				printed = append(printed, -1)
			}
		}
		if !slices.Equal(answered, printed) {
			t.Errorf("%q (%d args): Directive answers arguments %v, and fmt.Sprintf takes %v (it prints %q)", tc.format, tc.arguments, answered, printed, output)
		}
	}

	// Zero value (count unknown): no index is refused for its size, and each star or verb moves the
	// next argument.
	var unknown sqltext.Printf
	format := "%[5]d %*s %s %[0]s %s"
	var answered []int
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			continue
		}
		_, end, taken := unknown.Directive(format, at)
		answered = append(answered, taken)
		at = end - 1
	}
	want := []int{4, 6, 7, -1, 8}
	if !slices.Equal(answered, want) {
		t.Errorf("%q (unknown count): Directive answers arguments %v, want %v", format, answered, want)
	}
}
