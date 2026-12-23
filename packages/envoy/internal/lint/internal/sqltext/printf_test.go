package sqltext_test

import (
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

type argument int

func (a argument) Format(state fmt.State, _ rune) {
	fmt.Fprintf(state, "<a%d>", int(a))
}

var took = regexp.MustCompile(`<a([0-9]+)>|%!.\(BADINDEX\)|%!.\(MISSING\)|%!\(NOVERB\)|%!\(BADWIDTH\)|%!\(BADPREC\)|%!|%`)

func answers(format string, arguments int) []int {
	reading := sqltext.NewPrintf(arguments)
	var answered []int
	for at := 0; at < len(format); at++ {
		if format[at] != '%' {
			continue
		}
		_, end, taken := reading.Directive(format, at)
		answered = append(answered, taken)
		at = end - 1
	}
	return answered
}

func takes(t *testing.T, format string, arguments int) ([]int, string) {
	t.Helper()
	values := make([]any, arguments)
	for i := range values {
		values[i] = argument(i)
	}
	output, _, _ := strings.Cut(fmt.Sprintf(format, values...), "%!(EXTRA ")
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
		case strings.HasSuffix(match[0], "(MISSING)"):
			printed = append(printed, arguments)
		case match[0] == "%!":
			t.Fatalf("%q (%d args): fmt.Sprintf prints %q, a complaint this test does not read", format, arguments, output)
		default:
			printed = append(printed, -1)
		}
	}
	return printed, output
}

// With a known argument count, Directive answers, verb by verb, the argument fmt.Sprintf takes for
// that verb: -1 where fmt takes none (a %%, a verb whose index fmt refuses, including an index past
// the last argument, and a directive the text ends before its verb), and the argument count where
// no argument remains for a good directive (fmt's MISSING). With the count unknown (the zero
// value), no index is refused for its size and a star or verb always takes the next argument.
func TestEachVerbTakesTheArgumentFmtTakes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		format    string
		arguments int
	}{
		{"%s %s", 4},
		{"%[2]s %[1]s", 4},
		{"%[1]s %[1]s %s", 4},
		{"%[0]s %s", 4},
		{"%[-1]s %s", 4},
		{"%[+1]s %s", 4},
		{"%[x]s %s", 4},
		{"%[]s %s", 4},
		{"%[123456789]s %s", 4},
		{"%[1s %s", 4},
		{"%[1s %[2]s %s", 4},
		{"%[1][2]s %s", 4},
		{"%s %[]", 4},
		{"%[3]2d %s", 4},
		{"%[3].2d %s", 4},
		{"%.[3]2d %s", 4},
		{"%*d %s", 4},
		{"%.*s %s", 4},
		{"%[2]*d %s", 4},
		{"%[3]*.[2]*d %s", 4},
		{"%[0]*d %s", 4},
		{"%[x]*d %s", 4},
		{"%.[0]*d %s", 4},
		{"%% %s", 4},
		{"%[2]% %s", 4},
		{"%-5s %s", 4},
		{"%+#08.3v %s", 4},
		{"%. %s", 4},
		{"%s %", 4},
		{"%s %-5.", 4},
		{"%s %-5.2", 4},
		{"%s %*", 4},
		{"%[9]s %s", 2},
		{"%[9]*[1]d", 2},
		{"%[9]*[1]d %s", 2},
		{"%[5]d %s", 2},
		{"%s %[9]s %s", 2},
		{"%[3]*[1]s", 1},
		{"%[3]*[1]s %s", 1},
		{"%[3]*[1]s", 0},
		{"%s %s", 1},
		{"%s %s %s", 1},
		{"%s %*s", 1},
		{"%s %*[1]s", 1},
		{"%s %.*s", 1},
		{"%s %[1]s", 0},
		{"%s %[0]s", 1},
	} {
		answered := answers(tc.format, tc.arguments)
		printed, output := takes(t, tc.format, tc.arguments)
		if !slices.Equal(answered, printed) {
			t.Errorf("%q (%d args): Directive answers arguments %v, and fmt.Sprintf takes %v (it prints %q)", tc.format, tc.arguments, answered, printed, output)
		}
	}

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

var directivePieces = []string{
	"%", "%", "%", "%%", "#", "0", "+", "-", " ", "1", "2", "12", "*", ".",
	"[0]", "[1]", "[2]", "[3]", "[4]", "[5]", "[-1]", "[x]", "[]", "[", "]",
	"d", "s", "v", "q", "x", "é", "_",
}

// Over random formats, from a fixed seed, Directive answers the argument fmt.Sprintf takes for each
// directive, with 0 to 5 arguments.
func TestRandomFormatsTakeTheArgumentsFmtTakes(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(1, 2))
	failures := 0
	for range 20000 {
		var format strings.Builder
		format.WriteString("%")
		for range random.IntN(12) {
			format.WriteString(directivePieces[random.IntN(len(directivePieces))])
		}
		arguments := random.IntN(6)
		answered := answers(format.String(), arguments)
		printed, output := takes(t, format.String(), arguments)
		if slices.Equal(answered, printed) {
			continue
		}
		t.Errorf("%q (%d args): Directive answers arguments %v, and fmt.Sprintf takes %v (it prints %q)", format.String(), arguments, answered, printed, output)
		if failures++; failures == 10 {
			t.Fatal("ten formats disagree; stopping")
		}
	}
}
