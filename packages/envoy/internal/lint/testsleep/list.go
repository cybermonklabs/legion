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
// .go file, relative to the repository root, below no testdata directory; the count is 1 or more,
// written in decimal; the category is OutsideProcess, TimingSubject, Convertible or Pending. A
// Pending line ends at its category. Every other line has a reason of at least 8 words. An
// OutsideProcess reason in packages/daemon is
// "<what it waits on>: <why>", at most 6 words before the colon and at least 8 after it; a
// Convertible reason is "<carrier>: <what it waits on>: <what to wait for>", where the carrier is
// the key of the issue that carries the conversion (INFRA-7828), and the rest is in the same form.
// The file's allowance is the sum of its lines' counts. The error names the first line it cannot
// read, by its number.
func (s Scope) ParseList(text string) ([]Line, error) {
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
		if err := s.inScope(line.Path); err != nil {
			return nil, fmt.Errorf("line %d: %w", number, err)
		}
		if err := line.reasonHolds(strings.HasPrefix(line.Path, "packages/daemon/")); err != nil {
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

// inScope is nil when file is a clean path of a .go file, below no testdata directory.
func (s Scope) inScope(file string) error {
	if path.Clean(file) != file || !strings.HasSuffix(file, ".go") || slices.Contains(strings.Split(file, "/"), "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file, relative to the repository root, below no testdata directory", file)
	}
	return nil
}

// reasonHolds is nil when the line's reason has the form its category asks, and in
// packages/daemon (daemon) the form its module asks.
func (line Line) reasonHolds(daemon bool) error {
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
func (s Scope) ParseSeed(text string) (Seed, error) {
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
		if err := s.inScope(file); err != nil {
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
func (s Scope) parseInherited(text string) (map[string]int, error) {
	var lines []string
	for _, raw := range strings.Split(text, "\n") {
		if raw != "" && !strings.HasPrefix(raw, "#") {
			raw = "packages/envoy/" + raw
		}
		lines = append(lines, raw)
	}
	seed, err := s.ParseSeed(strings.Join(lines, "\n"))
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

// Classes is a list's lines and sleeps in each category.
type Classes map[string]struct{ Lines, Sleeps int }

func classesOf(list []Line) Classes {
	classes := Classes{}
	for _, line := range list {
		class := classes[line.Category]
		class.Lines++
		class.Sleeps += line.Count
		classes[line.Category] = class
	}
	return classes
}

// String names each category, the two temporary ones first, with its lines and sleeps:
// "pending 335 lines 655 sleeps, convertible …".
func (classes Classes) String() string {
	var each []string
	for _, category := range []string{Pending, Convertible, TimingSubject, OutsideProcess} {
		each = append(each, fmt.Sprintf("%s %d lines %d sleeps", category, classes[category].Lines, classes[category].Sleeps))
	}
	return strings.Join(each, ", ")
}

// remedy is what a refused sleep is asked to do instead.
const remedy = "wait for the fact the test needs (testwait.Until, Receive), advance a fake clock (clocktest.Fake) or run the test in a synctest bubble; a sleep that stays needs a line of sleeps.txt with its reason, which only a file of the seed may get"

// Check judges the files of census against the list's lines for them, a file and the paths the
// moves carried it to as one (groups): each real-clock sleep of census past its file's allowance
// (each sleep of a file the list does not name), and each file whose allowance is above its sleeps,
// which lowers its lines; a line whose file census does not hold allows a file of 0 sleeps. Each
// finding is one line, "<file>[:<line>[:<column>]]: testsleep: <detail>": a finding about a line
// names the list and not the line's number, which a package's slice of the list does not keep.
func Check(census map[string][]Sleep, list []Line, groups *Groups) []string {
	var findings []string
	t := tallied(list)
	groups.follow(t.total)
	allowed := groups.sum(t.total)
	named, _ := groups.named(t.first)
	held := map[string]int{}
	for file, found := range census {
		held[groups.Find(file)] += len(found)
	}
	seen := map[string]int{}
	for _, file := range slices.Sorted(maps.Keys(census)) {
		group := groups.Find(file)
		for _, each := range census[file] {
			seen[group]++
			index := seen[group]
			switch {
			case index <= allowed[group]:
			case allowed[group] == 0:
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: a real-clock sleep (%s), and %s does not list the file: %s", file, each.Line, each.Column, each.Form, ListPath, remedy))
			case named[group] == file && held[group] == len(census[file]):
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: real-clock sleep %d of the file's %d (%s), and %s allows it %d: %s", file, each.Line, each.Column, index, held[group], each.Form, ListPath, allowed[group], remedy))
			default:
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: real-clock sleep %d of the %d that %s holds where the moves put it (%s), and %s allows it %d: %s", file, each.Line, each.Column, index, held[group], named[group], each.Form, ListPath, allowed[group], remedy))
			}
		}
	}
	for _, group := range slices.Sorted(maps.Keys(named)) {
		if allowed[group] > held[group] {
			findings = append(findings, fmt.Sprintf("%s: testsleep: the list allows %s %d real-clock sleeps and it holds %d: lower its lines to %d, or delete them at 0", ListPath, named[group], allowed[group], held[group], held[group]))
		}
	}
	return findings
}

// SeedLines judges each Pending or Convertible line of the list against seed, the seed at the head
// (nil for none): it is allowed only for a file the seed names, at most its seed count.
func SeedLines(list []Line, seed Seed) []string {
	var findings []string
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

// Rows answers the lines of list, the text of sleeps.txt, whose file is in the Bazel package whose
// directory is dir and whose subpackages, the packages directly below it, are subpackages, each
// relative to the repository root ("." for the root package): a file at or below dir and below no
// subpackage. That is the slice of the list that the package's sleep test judges its files against,
// in the list's order and without the lines' numbers, so that an edit of another package's lines,
// or one that moves them up or down, leaves the slice as it was. Comments and empty lines are left
// out.
func Rows(list, dir string, subpackages []string) string {
	var rows strings.Builder
	for line := range strings.SplitSeq(list, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		file, _, _ := strings.Cut(line, " ")
		if _, below := under(file, dir); !below && dir != "." {
			continue
		}
		if slices.ContainsFunc(subpackages, func(sub string) bool { _, below := under(file, sub); return below }) {
			continue
		}
		rows.WriteString(line + "\n")
	}
	return rows.String()
}

// Base is the list and the seed at the change's base, each as its text, or absent.
type Base struct {
	// Commit names the base in findings.
	Commit           string
	List, Seed       string
	HasList, HasSeed bool
}

// FirstExpansion is the note of a comparison with a base that holds #6934's list: what it did not
// judge, and why.
const FirstExpansion = "the base holds #6934's list and no seed, so this is the list's first expansion: each file's allowance is judged against its count in #6934's list or else in the seed, and the seed's bound, the census of the base's tree, is not read, since it needs the base's bytes of every file the seed names, and the test holds the base's sleeps.txt and seed.txt alone"

// Compare judges the list and the seed at the head against base, which holds a list: one of this
// form, or #6934's. A file and the paths it stands for are one (groups): a path a list or seed
// names, at the head or at the base, and each path the tree's maps take it to, so a file's lines
// follow it across a move a map records, and a file that only takes a listed file's name
// elsewhere, or that git alone renamed, is a new file. Against a list of this form, each file's
// allowance is at most the base's, and a file the base's list does not name has none; its Pending
// count is at most the base's; what its Pending count gave up may move to Convertible or to a
// reason, and nothing else does, so a Convertible sleep leaves the list only as it is converted,
// and no reasoned sleep becomes a temporary one; and where the base holds a seed, the head's seed
// adds no file and raises no count. Against #6934's list (the list's first expansion), each file's
// allowance is at most its count in #6934's list or else in seed, the seed at the head, and note is
// FirstExpansion. A base with no list, a base that holds #6934's list and a seed, and a base list
// or seed that cannot be read are errors, which say why.
func Compare(list []Line, seed Seed, base Base, groups *Groups) (findings []string, note string, err error) {
	if !base.HasList {
		return nil, "", fmt.Errorf("the base %s holds no %s: a base holds the list, and the seed alone is judged only by a run with no base (CI_COMPARISON_KIND=none)", base.Commit, ListPath)
	}
	head := tallied(list)
	baseList, err := groups.tree.ParseList(base.List)
	if err != nil {
		inherited, inheritedErr := groups.tree.parseInherited(base.List)
		switch {
		case inheritedErr != nil:
			return nil, "", fmt.Errorf("%s at the base %s is neither this list (%v) nor #6934's (%v)", ListPath, base.Commit, err, inheritedErr)
		case base.HasSeed:
			return nil, "", fmt.Errorf("%s at the base %s is #6934's, and the base holds %s, which comes only with this list's form", ListPath, base.Commit, SeedPath)
		}
		findings = firstExpansion(head, inherited, seed, base.Commit, groups)
		note = FirstExpansion
	} else {
		was := tallied(baseList)
		groups.follow(head.total, was.total)
		headTotal, headPending, headConvertible := groups.sum(head.total), groups.sum(head.pending), groups.sum(head.convertible)
		wasTotal, wasPending, wasConvertible := groups.sum(was.total), groups.sum(was.pending), groups.sum(was.convertible)
		named, first := groups.named(head.first)
		for _, group := range byName(named) {
			at := fmt.Sprintf("%s:%d: testsleep: %s", ListPath, first[group], named[group])
			switch {
			case wasTotal[group] == 0:
				findings = append(findings, fmt.Sprintf("%s is not on the list at the base %s, and a file joins the list only with the seed: the list only gets shorter", at, base.Commit))
			case headTotal[group] > wasTotal[group]:
				findings = append(findings, fmt.Sprintf("%s is allowed %d real-clock sleeps, and the list at the base %s allows it %d: the list only gets shorter", at, headTotal[group], base.Commit, wasTotal[group]))
			}
			gaveUp := wasPending[group] - headPending[group]
			if gaveUp < 0 {
				findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d: no change adds a %s sleep", at, headPending[group], Pending, base.Commit, wasPending[group], Pending))
				gaveUp = 0
			}
			if headConvertible[group] > wasConvertible[group]+gaveUp {
				findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d and %d %s: a %s sleep comes only from a %s one", at, headConvertible[group], Convertible, base.Commit, wasConvertible[group], wasPending[group], Pending, Convertible, Pending))
			}
			reasoned := headTotal[group] - headPending[group] - headConvertible[group]
			wasReasoned := wasTotal[group] - wasPending[group] - wasConvertible[group]
			if reasoned > wasReasoned+gaveUp {
				findings = append(findings, fmt.Sprintf("%s has %d sleeps with a reason, and the list at the base %s gives it %d and %d %s: a %s sleep leaves the list only as it is converted", at, reasoned, base.Commit, wasReasoned, wasPending[group], Pending, Convertible))
			}
		}
	}
	if base.HasSeed {
		parsed, err := groups.tree.ParseSeed(base.Seed)
		if err != nil {
			return nil, "", fmt.Errorf("%s at the base %s: %w", SeedPath, base.Commit, err)
		}
		headSeed, wasSeed := seed.counts(), parsed.counts()
		groups.follow(headSeed, wasSeed)
		headSums, wasSums := groups.sum(headSeed), groups.sum(wasSeed)
		named, first := groups.named(seed.numbers())
		for _, group := range byName(named) {
			if headSums[group] > wasSums[group] {
				findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s seeds %s with %d, and the seed at the base %s gives it %d: the seed only gets shorter", SeedPath, first[group], SeedPath, named[group], headSums[group], base.Commit, wasSums[group]))
			}
		}
	}
	return findings, note, nil
}

// firstExpansion judges the head's allowance against inherited, #6934's list at the base (each
// file's count, by its path relative to the repository root), which a run with no base gives empty:
// each file is allowed at most its count there, or else its count in seed.
func firstExpansion(head tally, inherited map[string]int, seed Seed, commit string, groups *Groups) []string {
	seeded := seed.counts()
	groups.follow(head.total, seeded, inherited)
	headTotal, inheritedSums, seedSums := groups.sum(head.total), groups.sum(inherited), groups.sum(seeded)
	named, first := groups.named(head.first)
	var findings []string
	for _, group := range byName(named) {
		bound, from := inheritedSums[group], "#6934's list at the base "+commit
		if _, listed := inheritedSums[group]; !listed {
			bound, from = seedSums[group], SeedPath
		}
		if headTotal[group] > bound {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s is allowed %d real-clock sleeps, and %s gives it %d: the first expanded list holds the seed less its conversions, and #6934's files without growth", ListPath, first[group], named[group], headTotal[group], from, bound))
		}
	}
	return findings
}

// SeedBound judges the head's allowance against seed alone, for a run with no base: each file is
// allowed at most its seed count. It proves no shrink-only result.
func SeedBound(list []Line, seed Seed, groups *Groups) []string {
	return firstExpansion(tallied(list), map[string]int{}, seed, "", groups)
}

// counts answers each file of the seed with its count.
func (seed Seed) counts() map[string]int {
	out := map[string]int{}
	for file, row := range seed {
		out[file] = row.Count
	}
	return out
}

// numbers answers each file of the seed with its line's number.
func (seed Seed) numbers() map[string]int {
	out := map[string]int{}
	for file, row := range seed {
		out[file] = row.Number
	}
	return out
}

// byName answers the groups of named in the order of their names.
func byName(named map[string]string) []string {
	return slices.SortedFunc(maps.Keys(named), func(a, b string) int { return strings.Compare(named[a], named[b]) })
}
