package setunset

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// run is what one copy of the test binary gave in one mode: the value lines its scenario printed,
// in order, and for each connection through the proxy, in the order the proxies accepted them, the
// records of the work its client asked for (session), or of a session the server refused after
// authentication (recordRefusal), raw.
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

// uuidV4 is a version-4 (random) UUID as PostgreSQL and Go write one: 8-4-4-4-12 lower-case hex
// digits whose 13th digit is 4 and whose 17th is 8, 9, a or b. sequences numbers one that no letter
// or digit adjoins; a UUID of another version, such as a name-based version 3 or 5 one, it leaves.
var uuidV4 = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}`)

// uuidMark stands for a version-4 UUID in a record while normalize runs. It holds zero bytes, which
// no record holds (a Query's or a Parse's SQL text ends at its first zero byte, and the proxy writes
// each value and name as a Go string literal), and no digit, hex digit or quote, so normalize keeps
// each mark whole and in its place.
const uuidMark = "\x00uuid\x00"

// Normalize replaces generated identifier suffixes and quoted hex tokens of at least eight digits
// with <hex>, dates and times with <time>, and the current process's pid inside a single-quoted SQL
// literal with <pid>. SQL comments keep their pid-shaped numbers. Unquoted numbers, including
// migration versions and statement limits, stay unchanged.
// A scenario calls Normalize explicitly for returned values that contain generated names.
func Normalize(text string) string { return normalize(text, os.Getpid()) }

// normalize is Normalize for the process whose pid is pid.
func normalize(text string, pid int) string {
	text = timestamp.ReplaceAllString(text, "<time>")
	text = replaceHexRuns(text)
	if pid > 0 {
		text = replaceQuotedNumber(text, strconv.Itoa(pid), "<pid>")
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

// replaceQuotedNumber replaces each whole occurrence of number inside a single-quoted SQL literal
// by with. Line comments and nested block comments keep every byte. Double-quoted identifiers and
// the proxy's Go-quoted values open no comment or SQL literal.
func replaceQuotedNumber(text, number, with string) string {
	var b strings.Builder
	last := 0
	for i := 0; i < len(text); {
		switch {
		case strings.HasPrefix(text[i:], "--"):
			i += 2
			for i < len(text) && text[i] != '\n' && text[i] != '\r' {
				i++
			}
		case strings.HasPrefix(text[i:], "/*"):
			i += 2
			for depth := 1; depth > 0 && i < len(text); {
				switch {
				case strings.HasPrefix(text[i:], "/*"):
					depth++
					i += 2
				case strings.HasPrefix(text[i:], "*/"):
					depth--
					i += 2
				default:
					i++
				}
			}
		case text[i] == '\'' || text[i] == '"':
			quote := text[i]
			escaped := quote == '"' || i > 0 && (text[i-1] == 'e' || text[i-1] == 'E')
			from := i + 1
			i++
			for i < len(text) {
				if escaped && text[i] == '\\' {
					i = min(i+2, len(text))
					continue
				}
				if text[i] == quote {
					if i+1 >= len(text) || text[i+1] != quote {
						break
					}
					i++
				}
				i++
			}
			if i == len(text) {
				continue
			}
			end := i
			i++
			if quote != '\'' {
				continue
			}
			for from < end {
				at := strings.Index(text[from:end], number)
				if at < 0 {
					break
				}
				start, to := from+at, from+at+len(number)
				from = to
				if digit(text[start-1]) || to < end && digit(text[to]) {
					continue
				}
				b.WriteString(text[last:start])
				b.WriteString(with)
				last = to
			}
		default:
			i++
		}
	}
	if last == 0 {
		return text
	}
	b.WriteString(text[last:])
	return b.String()
}

func digit(c byte) bool { return '0' <= c && c <= '9' }

func alphanumeric(c byte) bool { return digit(c) || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }

// sequences normalizes every record and sorts the per-connection sequences (normalized). It retains
// empty connections, liveness queries and each repeated execution: no record is exempt from the
// comparison.
func (r run) sequences() [][]string {
	sequences := r.normalized()
	slices.SortFunc(sequences, slices.Compare)
	return sequences
}

// normalized is each connection's records, normalized, in the order of r.connections. Each
// version-4 UUID in a connection's records reads <uuidN>, N the order in which that UUID first
// appears in the connection, so a random id a run makes compares equal to the other run's in the
// same place, and a connection that uses one id twice differs from one that uses two.
func (r run) normalized() [][]string {
	sequences := make([][]string, 0, len(r.connections))
	for _, records := range r.connections {
		numbers := map[string]int{}
		var sequence []string
		for _, record := range records {
			sequence = append(sequence, normalizeRecord(record, r.pid, numbers))
		}
		sequences = append(sequences, sequence)
	}
	return sequences
}

// normalizeRecord is normalize(record, pid) with each version-4 UUID that no letter or digit
// adjoins written <uuidN>, N its number in numbers, which holds the numbers of the UUIDs of the
// record's connection so far and gains each one new to it. The UUIDs are marked before normalize
// runs and numbered after, so neither a quoted UUID's first eight digits nor a placeholder's number
// meets normalize's hex and pid rules.
func normalizeRecord(record string, pid int, numbers map[string]int) string {
	var ids []string
	var b strings.Builder
	last := 0
	for _, at := range uuidV4.FindAllStringIndex(record, -1) {
		before, _ := utf8.DecodeLastRuneInString(record[:at[0]])
		after, _ := utf8.DecodeRuneInString(record[at[1]:])
		if letterOrDigit(before) || letterOrDigit(after) {
			continue
		}
		b.WriteString(record[last:at[0]])
		b.WriteString(uuidMark)
		ids = append(ids, record[at[0]:at[1]])
		last = at[1]
	}
	if len(ids) == 0 {
		return normalize(record, pid)
	}
	b.WriteString(record[last:])
	parts := strings.Split(normalize(b.String(), pid), uuidMark)
	b.Reset()
	for i, part := range parts {
		b.WriteString(part)
		if i == len(ids) {
			break
		}
		n, ok := numbers[ids[i]]
		if !ok {
			n = len(numbers) + 1
			numbers[ids[i]] = n
		}
		fmt.Fprintf(&b, "<uuid%d>", n)
	}
	return b.String()
}

func letterOrDigit(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }

// compare answers nil where set and unset printed the same value lines, their connections sent
// the same multiset of normalized statement sequences, and their sessions the server refused
// after authentication came in the same order (refusals), the order the proxies accepted them,
// which holds only where a scenario opens its refused sessions one after another, as every
// scenario does today; and otherwise an error naming the first value line that differs, the first
// statement where the nearest pair of differing connections part, or the first refused session
// out of its place, with both modes' text.
func compare(set, unset run) error {
	for i := range max(len(set.values), len(unset.values)) {
		a, b := line(set.values, i), line(unset.values, i)
		if a != b {
			return fmt.Errorf("value line %d differs between the modes:\n  recorder set:   %s\n  recorder unset: %s", i+1, a, b)
		}
	}
	extraSet, extraUnset := difference(set.sequences(), unset.sequences())
	if len(extraSet) == 0 && len(extraUnset) == 0 {
		return sameRefusalOrder(set, unset)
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

// sameRefusalOrder answers nil where the sessions the server refused after authentication
// (refusals) are the same list in set and in unset, and otherwise an error naming the first
// refused session out of its place, with both modes' text. compare runs it once the two modes'
// connections are the same multiset.
func sameRefusalOrder(set, unset run) error {
	setRefusals, unsetRefusals := refusals(set.normalized()), refusals(unset.normalized())
	for i := range max(len(setRefusals), len(unsetRefusals)) {
		a, b := line(setRefusals, i), line(unsetRefusals, i)
		if a != b {
			return fmt.Errorf("the sessions the server refused after authentication come in another order with the recorder set than with it unset, from refused session %d:\n  recorder set:   %s\n  recorder unset: %s", i+1, a, b)
		}
	}
	return nil
}

// refusals is each record of a session the server refused after authentication (refusedPrefix) in
// connections, as normalized gives them, in their order, the order the proxies accepted them. The
// comparison of connections is a multiset, since connections that run beside each other reach a
// proxy in no fixed order, and compare requires the two modes' refusals to be equal lists besides:
// this order holds only where a scenario opens its refused sessions one after another, as every
// scenario does today.
func refusals(connections [][]string) []string {
	var refused []string
	for _, records := range connections {
		for _, record := range records {
			if strings.HasPrefix(record, refusedPrefix) {
				refused = append(refused, record)
			}
		}
	}
	return refused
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
