package testsleep

import (
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ListPath and SeedPath are the list and its seed, relative to the repository root.
const (
	ListPath = "packages/envoy/internal/lint/testsleep/sleeps.txt"
	SeedPath = "packages/envoy/internal/lint/testsleep/seed.txt"
)

// The categories of a list line: R2's two reasons a real-clock sleep may stay for, and two that
// last only until the list's reasons are written and the sleeps that other issues carry are
// converted.
const (
	// OutsideProcess is a wait for an outside process or server. In packages/daemon its reason
	// names the process and says why that process gives no readiness condition (a port that
	// answers, a line it prints once ready, a health route).
	OutsideProcess = "outside-process-or-server"
	// TimingSubject is a span of time that is the test's subject.
	TimingSubject = "timing-as-subject"
	// Convertible is a sleep that waits on something the test can wait for instead (a fact of
	// the code under test, or a process that gives a readiness condition), whose conversion
	// another issue carries. Its reason names that issue, what the sleep waits on and what to
	// wait for. Each such line leaves the list only as its sleeps are converted, and the category
	// goes with the last of them.
	Convertible = "convertible"
	// Pending is a sleep of the seed whose reason is not yet written. It takes no reason. Its
	// lines and the category leave the list once every reason is written.
	Pending = "pending"
)

// minReasonWords is the fewest words a reason holds.
const minReasonWords = 8

// Line is one line of the list.
type Line struct {
	// Number is the line's number in its file, counted from 1.
	Number   int
	Path     string
	Count    int
	Category string
	Reason   string
}

// ParseList reads a list in sleeps.txt's form: a line "<path> <count> <category> <reason>" for
// each file and category, sorted by path and then by category, each pair once; a line that starts
// with # is a comment, and an empty line is skipped. The path is a clean slash-separated path of a
// .go file of one of Modules, relative to the repository root, below no testdata directory; the
// count is 1 or more, written in decimal; the category is OutsideProcess, TimingSubject,
// Convertible or Pending. A Pending line ends at its category. Every other line has a reason of at
// least 8 words. An OutsideProcess reason in packages/daemon is "<what it waits on>: <why>", at
// most 6 words before the colon and at least 8 after it; a Convertible reason is
// "<carrier>: <what it waits on>: <what to wait for>", where the carrier is the key of the issue
// that carries the conversion (INFRA-7828), and the rest is in the same form. The file's allowance
// is the sum of its lines' counts. The
// error names the first line it cannot read, by its number.
func ParseList(text string) ([]Line, error) {
	var list []Line
	for index, raw := range strings.Split(text, "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		number := index + 1
		fields := strings.SplitN(raw, " ", 4)
		if len(fields) < 3 {
			return nil, fmt.Errorf(`line %d: %q is no "<path> <count> <category> <reason>" line`, number, raw)
		}
		line := Line{Number: number, Path: fields[0], Category: fields[2]}
		if len(fields) == 4 {
			line.Reason = fields[3]
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil || count < 1 || strconv.Itoa(count) != fields[1] {
			return nil, fmt.Errorf("line %d: %q is no count of 1 or more, written in decimal", number, fields[1])
		}
		line.Count = count
		if err := inScope(line.Path); err != nil {
			return nil, fmt.Errorf("line %d: %w", number, err)
		}
		if err := line.reasonHolds(); err != nil {
			return nil, fmt.Errorf("line %d: %s: %w", number, line.Path, err)
		}
		if len(list) > 0 {
			previous := list[len(list)-1]
			if line.Path < previous.Path || line.Path == previous.Path && line.Category <= previous.Category {
				return nil, fmt.Errorf("line %d: %s %s comes after %s %s: the list names each file and category once, sorted by path and then by category", number, line.Path, line.Category, previous.Path, previous.Category)
			}
		}
		list = append(list, line)
	}
	return list, nil
}

// inScope is nil when file is a clean path of a .go file of one of Modules, below no testdata
// directory.
func inScope(file string) error {
	if path.Clean(file) != file || !strings.HasSuffix(file, ".go") || moduleOf(file) == "" || slices.Contains(strings.Split(file, "/"), "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file of %s, relative to the repository root, below no testdata directory", file, strings.Join(slices.Sorted(maps.Values(Modules)), ", "))
	}
	return nil
}

// reasonHolds is nil when the line's reason has the form its category and its module ask.
func (line Line) reasonHolds() error {
	daemon := moduleOf(line.Path) == "packages/daemon"
	switch line.Category {
	case Pending:
		if line.Reason != "" {
			return fmt.Errorf("a %s line holds no reason; a written reason goes with its category", Pending)
		}
		return nil
	case Convertible:
		carrier, rest, ok := strings.Cut(line.Reason, ": ")
		if !ok || !issueKey.MatchString(carrier) {
			return fmt.Errorf(`its reason is "<carrier>: <what it waits on>: <what to wait for>", the carrier the key of the issue that converts it, such as INFRA-7828`)
		}
		return namesWhat(rest, "what it waits on, then what the test can wait for instead")
	case OutsideProcess:
		if daemon {
			return namesWhat(line.Reason, "the process, then why it gives no readiness condition (a port that answers, a ready line, a health route)")
		}
	case TimingSubject:
	default:
		return fmt.Errorf("%q is no category: %s, %s, %s or %s", line.Category, OutsideProcess, TimingSubject, Convertible, Pending)
	}
	if words := len(strings.Fields(line.Reason)); words < minReasonWords {
		return fmt.Errorf("its reason holds %d words, and a reason holds at least %d", words, minReasonWords)
	}
	return nil
}

// namesWhat is nil when reason is "<what>: <text>": at most 6 words before the first ": " and at
// least minReasonWords after it. want says what the two parts name.
func namesWhat(reason, want string) error {
	what, why, ok := strings.Cut(reason, ": ")
	if !ok || len(strings.Fields(what)) == 0 || len(strings.Fields(what)) > 6 {
		return fmt.Errorf(`its reason is "<what>: <why>", naming %s`, want)
	}
	if words := len(strings.Fields(why)); words < minReasonWords {
		return fmt.Errorf("its reason holds %d words after %q, and it holds at least %d there", words, what+":", minReasonWords)
	}
	return nil
}

// issueKey is the key of an issue, such as INFRA-7828.
var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

// Seed is the seed: each file seed.txt names, with its count and its line's number.
type Seed map[string]struct{ Count, Number int }

// ParseSeed reads a seed in seed.txt's form: a line "<path> <count>" for each file, sorted by path,
// each path once, as ParseList reads a path and a count; a line that starts with # is a comment,
// and an empty line is skipped.
func ParseSeed(text string) (Seed, error) {
	seed := Seed{}
	previous := ""
	for index, raw := range strings.Split(text, "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		file, written, ok := strings.Cut(raw, " ")
		count, err := strconv.Atoi(written)
		if !ok || err != nil || count < 1 || strconv.Itoa(count) != written {
			return nil, fmt.Errorf(`line %d: %q is no "<path> <count>" line, a path, one space and a count of 1 or more`, index+1, raw)
		}
		if err := inScope(file); err != nil {
			return nil, fmt.Errorf("line %d: %w", index+1, err)
		}
		if file <= previous {
			return nil, fmt.Errorf("line %d: %s comes after %s: the seed names each file once, sorted by path", index+1, file, previous)
		}
		seed[file] = struct{ Count, Number int }{count, index + 1}
		previous = file
	}
	return seed, nil
}

// parseInherited reads the list of #6934's analyzer: a line "<path> <count>" for each file, its
// path relative to packages/envoy, as ParseSeed reads one. It answers each file by its path
// relative to the repository root.
func parseInherited(text string) (map[string]int, error) {
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		if raw != "" && !strings.HasPrefix(raw, "#") {
			raw = "packages/envoy/" + raw
		}
		lines = append(lines, raw)
	}
	seed, err := ParseSeed(strings.Join(lines, "\n"))
	if err != nil {
		return nil, err
	}
	inherited := map[string]int{}
	for file, row := range seed {
		inherited[file] = row.Count
	}
	return inherited, nil
}

// tally is a list's allowance: each file's total, its counts in the two temporary categories, and
// the number of its first line.
type tally struct {
	total, pending, convertible, first map[string]int
}

func tallied(list []Line) tally {
	t := tally{total: map[string]int{}, pending: map[string]int{}, convertible: map[string]int{}, first: map[string]int{}}
	for _, line := range list {
		t.total[line.Path] += line.Count
		if _, seen := t.first[line.Path]; !seen {
			t.first[line.Path] = line.Number
		}
		switch line.Category {
		case Pending:
			t.pending[line.Path] += line.Count
		case Convertible:
			t.convertible[line.Path] += line.Count
		}
	}
	return t
}

// remedy is what a refused sleep is asked to do instead.
const remedy = "wait for the fact the test needs (testwait.Until, Receive), advance a fake clock (clocktest.Fake) or run the test in a synctest bubble; a sleep that stays needs a line of sleeps.txt with its reason, which only a file of the seed may get"

// Check judges the tree against the list at the head: each real-clock sleep of census past its
// file's allowance (each sleep of a file the list does not name), each file whose allowance is
// above its sleeps, which lowers its lines, and each Pending or Convertible line that seed, the
// seed at the head (nil for none), does not allow. Each finding is one line that names the file and
// the line: "<file>:<line>[:<column>]: testsleep: <detail>".
func Check(census map[string][]Sleep, list []Line, seed Seed) []string {
	var findings []string
	t := tallied(list)
	for _, file := range slices.Sorted(maps.Keys(census)) {
		found, allowed := census[file], t.total[file]
		for index := allowed; index < len(found); index++ {
			each := found[index]
			if allowed == 0 {
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: a real-clock sleep (%s), and %s does not list the file: %s", file, each.Line, each.Column, each.Form, ListPath, remedy))
				continue
			}
			findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: real-clock sleep %d of the file's %d (%s), and %s allows it %d: %s", file, each.Line, each.Column, index+1, len(found), each.Form, ListPath, allowed, remedy))
		}
	}
	for _, file := range slices.Sorted(maps.Keys(t.total)) {
		if held := len(census[file]); held < t.total[file] {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: the list allows %s %d real-clock sleeps and it holds %d: lower its lines to %d, or delete them at 0", ListPath, t.first[file], file, t.total[file], held, held))
		}
	}
	for _, line := range list {
		if line.Category != Pending && line.Category != Convertible {
			continue
		}
		if row, seeded := seed[line.Path]; !seeded || line.Count > row.Count {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: a %s line is allowed only for a file %s names, at most its seed count, and %s gives %s %d", ListPath, line.Number, line.Category, SeedPath, SeedPath, line.Path, row.Count))
		}
	}
	return findings
}

// Base is the list and the seed at the change's base, each as its text, or absent.
type Base struct {
	// Commit names the base in findings.
	Commit           string
	List, Seed       string
	HasList, HasSeed bool
}

// Compare judges the list and the seed at the head against base. Where the base holds a list of
// this form, each file's allowance is at most the base's, and a file the base's list does not name
// has none; its Pending count is at most the base's; what its Pending count gave up may move to
// Convertible or to a reason, and nothing else does, so a Convertible sleep leaves the list only as
// it is converted, and no reasoned sleep becomes a temporary one. Where the base holds a seed, the
// head's seed adds no file and raises no count. Where the base holds #6934's list or none (the
// list's first expansion), each file's allowance is at most its count in #6934's list or else in
// seed, the seed at the head. A base list or seed that cannot be read is an error, which says why.
func Compare(list []Line, seed Seed, base Base) ([]string, error) {
	var findings []string
	head := tallied(list)
	switch {
	case !base.HasList:
		findings = firstExpansion(head, map[string]int{}, seed, base.Commit)
	default:
		baseList, err := ParseList(base.List)
		if err != nil {
			inherited, inheritedErr := parseInherited(base.List)
			if inheritedErr != nil {
				return nil, fmt.Errorf("%s at the base %s is neither this list (%v) nor #6934's (%v)", ListPath, base.Commit, err, inheritedErr)
			}
			findings = firstExpansion(head, inherited, seed, base.Commit)
			break
		}
		was := tallied(baseList)
		for _, file := range slices.Sorted(maps.Keys(head.total)) {
			at := fmt.Sprintf("%s:%d: testsleep: %s", ListPath, head.first[file], file)
			switch {
			case was.total[file] == 0:
				findings = append(findings, fmt.Sprintf("%s is not on the list at the base %s, and a file joins the list only with the seed: the list only gets shorter", at, base.Commit))
			case head.total[file] > was.total[file]:
				findings = append(findings, fmt.Sprintf("%s is allowed %d real-clock sleeps, and the list at the base %s allows it %d: the list only gets shorter", at, head.total[file], base.Commit, was.total[file]))
			}
			gaveUp := was.pending[file] - head.pending[file]
			if gaveUp < 0 {
				findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d: no change adds a %s sleep", at, head.pending[file], Pending, base.Commit, was.pending[file], Pending))
				gaveUp = 0
			}
			if head.convertible[file] > was.convertible[file]+gaveUp {
				findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d and %d %s: a %s sleep comes only from a %s one", at, head.convertible[file], Convertible, base.Commit, was.convertible[file], was.pending[file], Pending, Convertible, Pending))
			}
			reasoned := head.total[file] - head.pending[file] - head.convertible[file]
			wasReasoned := was.total[file] - was.pending[file] - was.convertible[file]
			if reasoned > wasReasoned+gaveUp {
				findings = append(findings, fmt.Sprintf("%s has %d sleeps with a reason, and the list at the base %s gives it %d and %d %s: a %s sleep leaves the list only as it is converted", at, reasoned, base.Commit, wasReasoned, was.pending[file], Pending, Convertible))
			}
		}
	}
	if base.HasSeed {
		baseSeed, err := ParseSeed(base.Seed)
		if err != nil {
			return nil, fmt.Errorf("%s at the base %s: %w", SeedPath, base.Commit, err)
		}
		for _, file := range slices.Sorted(maps.Keys(seed)) {
			row, was := seed[file], baseSeed[file]
			if row.Count > was.Count {
				findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s seeds %s with %d, and the seed at the base %s gives it %d: the seed only gets shorter", SeedPath, row.Number, SeedPath, file, row.Count, base.Commit, was.Count))
			}
		}
	}
	return findings, nil
}

// firstExpansion judges the head's allowance where the base holds #6934's list, inherited (each
// file's count, by its path relative to the repository root), or none: each file is allowed at
// most its count there, or else its count in seed.
func firstExpansion(head tally, inherited map[string]int, seed Seed, commit string) []string {
	var findings []string
	for _, file := range slices.Sorted(maps.Keys(head.total)) {
		bound, from := inherited[file], "#6934's list at the base "+commit
		if _, listed := inherited[file]; !listed {
			bound, from = seed[file].Count, SeedPath
		}
		if head.total[file] > bound {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s is allowed %d real-clock sleeps, and %s gives it %d: the first expanded list holds the seed less its conversions, and #6934's files without growth", ListPath, head.first[file], file, head.total[file], from, bound))
		}
	}
	return findings
}

// SeedBound judges the head's allowance against seed alone, for a run with no base: each file is
// allowed at most its seed count. It proves no shrink-only result.
func SeedBound(list []Line, seed Seed) []string {
	return firstExpansion(tallied(list), map[string]int{}, seed, "")
}
