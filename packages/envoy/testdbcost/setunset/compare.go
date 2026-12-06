package setunset

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// run is what one copy of the test binary gave in one mode: the value lines its scenario printed,
// in order, and for each connection through the proxy the records of the work its client asked
// for (session), raw.
type run struct {
	mode        string
	pid         int
	values      []string
	connections [][]string
}

// timestamp is a date and time of day as Postgres and Go write one, with a fraction and a zone or
// without.
var timestamp = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}(?::?\d{2})?)?`)

// hexRun is a run of eight or more lower-case hex digits; normalize replaces one that no letter or
// digit adjoins.
var hexRun = regexp.MustCompile(`[0-9a-f]{8,}`)

// quoted is a single-quoted SQL string literal, in which normalize replaces a copy's pid.
var quoted = regexp.MustCompile(`'(?:[^']|'')*'`)

// Normalize replaces generated identifier suffixes and quoted hex tokens of at least eight digits
// with <hex>, dates and times with <time>, and the current process's pid inside a quoted literal
// with <pid>. Unquoted numbers, including migration versions and statement limits, stay unchanged.
// A scenario calls Normalize explicitly for returned values that contain generated names.
func Normalize(text string) string { return normalize(text, os.Getpid()) }

// normalize is Normalize for the process whose pid is pid.
func normalize(text string, pid int) string {
	text = timestamp.ReplaceAllString(text, "<time>")
	text = replaceHexRuns(text)
	if pid > 0 {
		number := strconv.Itoa(pid)
		text = quoted.ReplaceAllStringFunc(text, func(literal string) string { return replaceNumber(literal, number, "<pid>") })
	}
	return text
}

// replaceHexRuns replaces generated suffixes after underscores and whole quoted hex tokens.
func replaceHexRuns(text string) string {
	var b strings.Builder
	last := 0
	for _, at := range hexRun.FindAllStringIndex(text, -1) {
		if at[0] == 0 || text[at[0]-1] != '_' && text[at[0]-1] != '\'' || at[1] < len(text) && alphanumeric(text[at[1]]) {
			continue
		}
		b.WriteString(text[last:at[0]])
		b.WriteString("<hex>")
		last = at[1]
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

// replaceNumber replaces each whole occurrence of number in text, one no digit adjoins, by with.
func replaceNumber(text, number, with string) string {
	var b strings.Builder
	last := 0
	for from := 0; ; {
		i := strings.Index(text[from:], number)
		if i < 0 {
			break
		}
		start, end := from+i, from+i+len(number)
		from = end
		if start > 0 && digit(text[start-1]) || end < len(text) && digit(text[end]) {
			continue
		}
		b.WriteString(text[last:start])
		b.WriteString(with)
		last = end
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func digit(c byte) bool { return '0' <= c && c <= '9' }

func alphanumeric(c byte) bool { return digit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// sequences normalizes every record and sorts the per-connection sequences. It retains empty
// connections, liveness queries and each repeated execution: no record is exempt from the
// comparison.
func (r run) sequences() [][]string {
	var sequences [][]string
	for _, statements := range r.connections {
		var sequence []string
		for _, statement := range statements {
			sequence = append(sequence, normalize(statement, r.pid))
		}
		sequences = append(sequences, sequence)
	}
	slices.SortFunc(sequences, slices.Compare)
	return sequences
}

// compare answers nil where set and unset printed the same value lines and their connections sent
// the same multiset of normalized statement sequences, and otherwise an error naming the first
// value line that differs, or the first statement where the nearest pair of differing connections
// part, with both modes' text.
func compare(set, unset run) error {
	for i := range max(len(set.values), len(unset.values)) {
		a, b := line(set.values, i), line(unset.values, i)
		if a != b {
			return fmt.Errorf("value line %d differs between the modes:\n  recorder set:   %s\n  recorder unset: %s", i+1, a, b)
		}
	}
	extraSet, extraUnset := difference(set.sequences(), unset.sequences())
	if len(extraSet) == 0 && len(extraUnset) == 0 {
		return nil
	}
	if len(extraSet) == 0 || len(extraUnset) == 0 {
		mode, other, extra := set.mode, unset.mode, extraSet
		if len(extraSet) == 0 {
			mode, other, extra = unset.mode, set.mode, extraUnset
		}
		return fmt.Errorf("with the recorder %s, %d connection(s) sent statements no connection sent with the recorder %s; first statement with the recorder %s: %s; with the recorder %s: <none>:\n%s",
			mode, len(extra), other, mode, line(extra[0], 0), other, numbered(extra[0], 0))
	}
	a, b, at := nearest(extraSet, extraUnset)
	return fmt.Errorf("a connection sent other statements with the recorder set than its nearest with the recorder unset, from statement %d:\n  recorder set:   %s\n  recorder unset: %s\nthe connection with the recorder set:\n%s\nits nearest with the recorder unset:\n%s",
		at+1, line(a, at), line(b, at), numbered(a, at), numbered(b, at))
}

// line is lines[i] quoted, or <none> past its end.
func line(lines []string, i int) string {
	if i >= len(lines) {
		return "<none>"
	}
	return strconv.Quote(lines[i])
}

// shown is how many statements numbered lists on each side of the one it is about.
const shown = 5

// numbered is the statements of a connection around statement at, one to a line, each with its
// number, and how many it leaves out on each side.
func numbered(statements []string, at int) string {
	var b strings.Builder
	from, to := max(0, at-shown), min(len(statements), at+shown+1)
	if from > 0 {
		fmt.Fprintf(&b, "    … %d statement(s) before\n", from)
	}
	for i := from; i < to; i++ {
		fmt.Fprintf(&b, "    %d. %q\n", i+1, statements[i])
	}
	if to < len(statements) {
		fmt.Fprintf(&b, "    … %d statement(s) after\n", len(statements)-to)
	}
	return b.String()
}

// difference answers the sequences of a that b does not match, each match taking one of b's, and
// those of b that a does not; a and b are sorted.
func difference(a, b [][]string) (onlyA, onlyB [][]string) {
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch slices.Compare(a[i], b[j]) {
		case 0:
			i++
			j++
		case -1:
			onlyA = append(onlyA, a[i])
			i++
		default:
			onlyB = append(onlyB, b[j])
			j++
		}
	}
	return append(onlyA, a[i:]...), append(onlyB, b[j:]...)
}

// nearest answers the pair of a sequence of a and one of b that share the longest first part, and
// the index of the first statement where they part.
func nearest(a, b [][]string) (x, y []string, at int) {
	at = -1
	for _, p := range a {
		for _, q := range b {
			shared := 0
			for shared < len(p) && shared < len(q) && p[shared] == q[shared] {
				shared++
			}
			if shared > at {
				x, y, at = p, q, shared
			}
		}
	}
	return x, y, at
}
