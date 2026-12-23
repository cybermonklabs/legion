package testsleep

import (
	"errors"
	"fmt"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// ListName is the name of a Bazel package's list, beside its BUILD file. SeedPath is the seed and
// CentralList the one list the repository held before each package held its own, each relative to
// the repository root; a comparison reads CentralList where the base holds it.
const (
	ListName    = "go_sleeps.txt"
	SeedPath    = "packages/envoy/internal/lint/testsleep/seed.txt"
	CentralList = "packages/envoy/internal/lint/testsleep/sleeps.txt"
)

// defsPath is the macro that declares each package's go_sleep_test, which findings about it name.
const defsPath = "packages/envoy/internal/lint/testsleep/defs.bzl"

// ListOf answers the list of the Bazel package whose directory is dir ("." for the root package),
// relative to the repository root.
func ListOf(dir string) string {
	if dir == "." || dir == "" {
		return ListName
	}
	return dir + "/" + ListName
}

// The categories of a list line: R2's two reasons a real-clock sleep may stay for, and two that
// last only until the lists' reasons are written and the sleeps that other issues carry are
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
	// wait for. Each such line leaves its list only as its sleeps are converted, and the category
	// goes with the last of them.
	Convertible = "convertible"
	// Pending is a sleep of the seed whose reason is not yet written. It takes no reason. Its
	// lines and the category leave the lists once every reason is written.
	Pending = "pending"
)

// categories are the categories in the order findings, totals and Prune take them: the two
// temporary ones first.
var categories = []string{Pending, Convertible, TimingSubject, OutsideProcess}

// minReasonWords is the fewest words a reason holds.
const minReasonWords = 8

// Line is one line of a list.
type Line struct {
	// File is the list the line is in, relative to the repository root, and Number its number
	// there, counted from 1, by which findings name the line.
	File   string
	Number int
	// Path is the line's file, relative to the repository root.
	Path     string
	Count    int
	Category string
	Reason   string
}

// at names the line in a finding: "<list>:<number>".
func (line Line) at() string {
	return fmt.Sprintf("%s:%d", line.File, line.Number)
}

// ParseList reads file, the list of the Bazel package whose directory is dir ("." for the root
// package), in go_sleeps.txt's form: a line "<path> <count> <category> <reason>" for each file and
// category, sorted by path and then by category, each pair once; a line that starts with # is a
// comment, and an empty line is skipped. The path is a clean slash-separated path of a .go file,
// relative to dir, with no .. element and below no testdata directory; the count is 1 or more,
// written in decimal; the category is OutsideProcess, TimingSubject, Convertible or Pending. A
// Pending line ends at its category. Every other line has a reason of at least 8 words. An
// OutsideProcess reason in packages/daemon is
// "<what it waits on>: <why>", at most 6 words before the colon and at least 8 after it; a
// Convertible reason is "<carrier>: <what it waits on>: <what to wait for>", where the carrier is
// the key of the issue that carries the conversion (INFRA-7828), and the rest is in the same form.
// Each line's Path is relative to the repository root, and a file's allowance is the sum of its
// lines' counts. The error names the first line it cannot read, by its number.
func ParseList(dir, file, text string) ([]Line, error) {
	var list []Line
	for index, raw := range strings.Split(text, "\n") {
		if raw == "" || strings.HasPrefix(raw, "#") {
			continue
		}
		number := index + 1
		fields := strings.SplitN(raw, " ", 4)
		if len(fields) < 3 {
			return nil, rowError(number, `%q is no "<path> <count> <category> <reason>" line`, raw)
		}
		if err := inPackage(fields[0]); err != nil {
			return nil, rowError(number, "%w", err)
		}
		line := Line{File: file, Number: number, Path: fromPackage(dir, fields[0]), Category: fields[2]}
		if len(fields) == 4 {
			line.Reason = fields[3]
		}
		count, err := strconv.Atoi(fields[1])
		if err != nil || count < 1 || strconv.Itoa(count) != fields[1] {
			return nil, rowError(number, "%q is no count of 1 or more, written in decimal", fields[1])
		}
		line.Count = count
		if err := line.reasonHolds(strings.HasPrefix(line.Path, "packages/daemon/")); err != nil {
			return nil, rowError(number, "%s: %w", fields[0], err)
		}
		if len(list) > 0 {
			previous := list[len(list)-1]
			if line.Path < previous.Path || line.Path == previous.Path && line.Category <= previous.Category {
				return nil, rowError(number, "%s %s comes after %s %s: the list names each file and category once, sorted by path and then by category", line.Path, line.Category, previous.Path, previous.Category)
			}
		}
		list = append(list, line)
	}
	return list, nil
}

// inPackage is nil when file is a clean path of a .go file, relative to its list's directory, with
// no .. element and below no testdata directory.
func inPackage(file string) error {
	elements := strings.Split(file, "/")
	if path.Clean(file) != file || path.IsAbs(file) || !strings.HasSuffix(file, ".go") || slices.Contains(elements, "..") || slices.Contains(elements, "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file, relative to the list's directory, with no .. element and below no testdata directory", file)
	}
	return nil
}

// fromPackage answers file, relative to the package directory dir, relative to the repository root.
func fromPackage(dir, file string) string {
	if dir == "." || dir == "" {
		return file
	}
	return dir + "/" + file
}

// inScope is nil when file is a clean path of a .go file, relative to the repository root, below no
// testdata directory.
func inScope(file string) error {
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

// lineError is a list's or the seed's line that does not parse: its number, counted from 1, and
// why.
type lineError struct {
	line   int
	reason error
}

func (e *lineError) Error() string {
	return fmt.Sprintf("line %d: %v", e.line, e.reason)
}

func (e *lineError) Unwrap() error {
	return e.reason
}

// rowError is the lineError of line number, its reason format and args as fmt.Errorf takes them.
func rowError(number int, format string, args ...any) error {
	return &lineError{line: number, reason: fmt.Errorf(format, args...)}
}

// rowFinding is the finding of err, which reading or parsing file gave: "<file>:<line>: testsleep:
// <why>" where a line of it does not parse, and "<file>: testsleep: <why>" otherwise.
func rowFinding(file string, err error) string {
	if row := (*lineError)(nil); errors.As(err, &row) {
		return fmt.Sprintf("%s:%d: testsleep: %v", file, row.line, row.reason)
	}
	return fmt.Sprintf("%s: testsleep: %v", file, err)
}

// Seed is the seed: each file seed.txt names, with its count and its line's number.
type Seed map[string]struct{ Count, Number int }

// ParseSeed reads a seed in seed.txt's form: a line "<path> <count>" for each file, sorted by path,
// each path once, a clean path of a .go file relative to the repository root, below no testdata
// directory, and a count of 1 or more written in decimal; a line that starts with # is a comment,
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
			return nil, rowError(index+1, `%q is no "<path> <count>" line, a path, one space and a count of 1 or more`, raw)
		}
		if err := inScope(file); err != nil {
			return nil, rowError(index+1, "%w", err)
		}
		if file <= previous {
			return nil, rowError(index+1, "%s comes after %s: the seed names each file once, sorted by path", file, previous)
		}
		seed[file] = struct{ Count, Number int }{count, index + 1}
		previous = file
	}
	return seed, nil
}

// tally is a list's allowance: each file's total and its count in each category, and the line of
// each file that findings name, its first, and its first in each category.
type tally struct {
	total   map[string]int
	count   map[string]map[string]int
	first   map[string]Line
	inClass map[string]map[string]Line
}

func tallied(list []Line) tally {
	t := tally{total: map[string]int{}, count: map[string]map[string]int{}, first: map[string]Line{}, inClass: map[string]map[string]Line{}}
	for _, category := range categories {
		t.count[category], t.inClass[category] = map[string]int{}, map[string]Line{}
	}
	for _, line := range list {
		t.total[line.Path] += line.Count
		t.count[line.Category][line.Path] += line.Count
		if _, seen := t.first[line.Path]; !seen {
			t.first[line.Path] = line
		}
		if _, seen := t.inClass[line.Category][line.Path]; !seen {
			t.inClass[line.Category][line.Path] = line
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
	for _, category := range categories {
		each = append(each, fmt.Sprintf("%s %d lines %d sleeps", category, classes[category].Lines, classes[category].Sleeps))
	}
	return strings.Join(each, ", ")
}

// remedy is what a refused sleep is asked to do instead.
const remedy = "wait for the fact the test needs (testwait.Until, Receive), advance a fake clock (clocktest.Fake) or run the test in a synctest bubble; a sleep that stays needs a line of its package's " + ListName + " with its reason, which only a file of the seed may get"

// Check judges the files of census against list, their lines, a file and the paths the moves
// carried it to as one (groups): each real-clock sleep of census past its file's allowance (each
// sleep of a file no line names, whose list listOf answers), and each file whose allowance is above
// its sleeps, which lowers its lines, or that the tree no longer holds, which deletes them. Each
// finding is one line, "<file>[:<line>[:<column>]]: testsleep: <detail>", and a finding about a line
// names its list and its number there.
func Check(census map[string][]Sleep, list []Line, groups *Groups, listOf func(file string) string) []string {
	var findings []string
	t := tallied(list)
	groups.follow(t.total)
	allowed := groups.sum(t.total)
	firsts := groups.firstLines(t.first)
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
			first := firsts[group]
			switch {
			case index <= allowed[group]:
			case allowed[group] == 0:
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: a real-clock sleep (%s), and %s does not list the file: %s", file, each.Line, each.Column, each.Form, listOf(file), remedy))
			case first.Path == file && held[group] == len(census[file]):
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: real-clock sleep %d of the file's %d (%s), and %s allows it %d: %s", file, each.Line, each.Column, index, held[group], each.Form, first.at(), allowed[group], remedy))
			default:
				findings = append(findings, fmt.Sprintf("%s:%d:%d: testsleep: real-clock sleep %d of the %d that %s holds where the moves put it (%s), and %s allows it %d: %s", file, each.Line, each.Column, index, held[group], first.Path, each.Form, first.at(), allowed[group], remedy))
			}
		}
	}
	for _, group := range byPath(firsts) {
		first := firsts[group]
		switch {
		case allowed[group] <= held[group]:
		case held[group] == 0 && !groups.holds(group) && groups.tree.Reads(first.Path):
			findings = append(findings, fmt.Sprintf("%s: testsleep: %s is gone: delete its line", first.at(), first.Path))
		case held[group] == 0 && !groups.holds(group):
			findings = append(findings, fmt.Sprintf("%s: testsleep: %s is no file the rule reads, and its lines allow it %d real-clock sleeps: delete them", first.at(), first.Path, allowed[group]))
		default:
			findings = append(findings, fmt.Sprintf("%s: testsleep: the list allows %s %d real-clock sleeps and it holds %d: lower its lines to %d, or delete them at 0", first.at(), first.Path, allowed[group], held[group], held[group]))
		}
	}
	return findings
}

// SeedLines judges each Pending or Convertible line of list against seed, the seed at the head (nil
// for none), a file and the paths the moves carried it to as one (groups): such a line is allowed
// only for a file the seed names, at most its seed count.
func SeedLines(list []Line, seed Seed, groups *Groups) []string {
	counts := seed.counts()
	groups.follow(tallied(list).total, counts)
	seeded := groups.sum(counts)
	var findings []string
	for _, line := range list {
		if line.Category != Pending && line.Category != Convertible {
			continue
		}
		if bound, ok := seeded[groups.Find(line.Path)]; !ok || line.Count > bound {
			findings = append(findings, fmt.Sprintf("%s: testsleep: a %s line is allowed only for a file %s names, at most its seed count, and %s gives %s %d", line.at(), line.Category, SeedPath, SeedPath, line.Path, bound))
		}
	}
	return findings
}

// Base is the lists and the seed at the change's base, each as its text: each package's list by
// its path, CentralList where the base holds it, and the seed where it holds one.
type Base struct {
	// Commit names the base in findings.
	Commit     string
	Lists      map[string]string
	Central    string
	HasCentral bool
	Seed       string
	HasSeed    bool
}

// CentralBase is the note of a comparison with a base that holds CentralList.
const CentralBase = "the base holds " + CentralList + ", the one list of the repository before each package held its own, and the packages' lists are compared with its lines"

// lines parses the base's lists into one: CentralList's lines where the base holds it, or else each
// package's list's. A base that holds both, one whose two lists name one file, and a list it cannot
// read are errors.
func (base Base) lines() ([]Line, error) {
	if base.HasCentral {
		if len(base.Lists) > 0 {
			return nil, fmt.Errorf("the base %s holds %s and %d packages' %s: a base holds one form", base.Commit, CentralList, len(base.Lists), ListName)
		}
		lines, err := ParseList(".", CentralList, base.Central)
		if err != nil {
			return nil, fmt.Errorf("%s at the base %s: %w", CentralList, base.Commit, err)
		}
		return lines, nil
	}
	var all []Line
	for _, file := range slices.Sorted(maps.Keys(base.Lists)) {
		lines, err := ParseList(path.Dir(file), file, base.Lists[file])
		if err != nil {
			return nil, fmt.Errorf("%s at the base %s: %w", file, base.Commit, err)
		}
		all = append(all, lines...)
	}
	if twice := namedTwice(all); len(twice) > 0 {
		return nil, fmt.Errorf("at the base %s, %s and %s both name %s: a file's lines are in one list", base.Commit, twice[0].at(), twice[1].at(), twice[0].Path)
	}
	return all, nil
}

// namedTwice answers the first two lines of different lists that name one file, none where each
// file's lines are in one list.
func namedTwice(list []Line) []Line {
	first := map[string]Line{}
	for _, line := range list {
		if was, seen := first[line.Path]; seen && was.File != line.File {
			return []Line{was, line}
		}
		if _, seen := first[line.Path]; !seen {
			first[line.Path] = line
		}
	}
	return nil
}

// Compare judges list, the lines of every package's list at the head, and seed against base. A file
// and the paths it stands for are one (groups): a path a list or seed names, at the head or at the
// base, and each path the tree's maps take it to, so a file's lines follow it across a move a map
// records, into another package's list too, and a file that only takes a listed file's name
// elsewhere, or that git alone renamed, is a new file. Each file's allowance is at most the base's,
// and a file no line of the base names has none; its Pending count is at most the base's; what its
// Pending count gave up may move to Convertible or to a reason, and nothing else does, so a
// Convertible sleep leaves the lists only as it is converted, and no reasoned sleep becomes a
// temporary one; and where the base holds a seed, the head's seed adds no file and raises no count.
// A finding names the line that grew: the line of the category whose count rose. The base's lines
// are CentralList's where it holds that list, and note is then CentralBase. A base list or seed that
// cannot be read, and a base that holds both forms of the list, are errors, which say why.
func Compare(list []Line, seed Seed, base Base, groups *Groups) (findings []string, note string, err error) {
	was, err := base.lines()
	if err != nil {
		return nil, "", err
	}
	if base.HasCentral {
		note = CentralBase
	}
	head, past := tallied(list), tallied(was)
	groups.follow(head.total, past.total)
	headTotal, wasTotal := groups.sum(head.total), groups.sum(past.total)
	headCount, wasCount, inClass := map[string]map[string]int{}, map[string]map[string]int{}, map[string]map[string]Line{}
	for _, category := range categories {
		headCount[category], wasCount[category] = groups.sum(head.count[category]), groups.sum(past.count[category])
		inClass[category] = groups.firstLines(head.inClass[category])
	}
	firsts := groups.firstLines(head.first)
	for _, group := range byPath(firsts) {
		first := firsts[group]
		at := func(line Line) string { return fmt.Sprintf("%s: testsleep: %s", line.at(), first.Path) }
		raised := func(among ...string) Line {
			for _, category := range among {
				if headCount[category][group] > wasCount[category][group] {
					return inClass[category][group]
				}
			}
			return first
		}
		switch {
		case wasTotal[group] == 0:
			findings = append(findings, fmt.Sprintf("%s is not on the list at the base %s, and no change adds a file to the lists: they only get shorter; where git renamed a listed file, add a move map for the rename (tools/moves, tools/moves/README.md), which carries its lines to the new path", at(first), base.Commit))
		case headTotal[group] > wasTotal[group]:
			findings = append(findings, fmt.Sprintf("%s is allowed %d real-clock sleeps, and the list at the base %s allows it %d: the lists only get shorter", at(raised(categories...)), headTotal[group], base.Commit, wasTotal[group]))
		}
		headPending, wasPending := headCount[Pending][group], wasCount[Pending][group]
		gaveUp := wasPending - headPending
		if gaveUp < 0 {
			findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d: no change adds a %s sleep", at(raised(Pending)), headPending, Pending, base.Commit, wasPending, Pending))
			gaveUp = 0
		}
		headConvertible, wasConvertible := headCount[Convertible][group], wasCount[Convertible][group]
		if headConvertible > wasConvertible+gaveUp {
			findings = append(findings, fmt.Sprintf("%s has %d %s sleeps, and the list at the base %s gives it %d and %d %s: a %s sleep comes only from a %s one", at(raised(Convertible)), headConvertible, Convertible, base.Commit, wasConvertible, wasPending, Pending, Convertible, Pending))
		}
		reasoned := headTotal[group] - headPending - headConvertible
		wasReasoned := wasTotal[group] - wasPending - wasConvertible
		if reasoned > wasReasoned+gaveUp {
			findings = append(findings, fmt.Sprintf("%s has %d sleeps with a reason, and the list at the base %s gives it %d and %d %s: a %s sleep leaves the lists only as it is converted", at(raised(TimingSubject, OutsideProcess)), reasoned, base.Commit, wasReasoned, wasPending, Pending, Convertible))
		}
	}
	if base.HasSeed {
		parsed, err := ParseSeed(base.Seed)
		if err != nil {
			return nil, "", fmt.Errorf("%s at the base %s: %w", SeedPath, base.Commit, err)
		}
		headSeed, wasSeed := seed.counts(), parsed.counts()
		groups.follow(headSeed, wasSeed)
		headSums, wasSums := groups.sum(headSeed), groups.sum(wasSeed)
		seedFirsts := groups.firstLines(seed.lines())
		for _, group := range byPath(seedFirsts) {
			if first := seedFirsts[group]; headSums[group] > wasSums[group] {
				findings = append(findings, fmt.Sprintf("%s: testsleep: %s seeds %s with %d, and the seed at the base %s gives it %d: the seed only gets shorter", first.at(), SeedPath, first.Path, headSums[group], base.Commit, wasSums[group]))
			}
		}
	}
	return findings, note, nil
}

// SeedBound judges the head's allowance against seed alone, for a run with no base: each file is
// allowed at most its seed count. It proves no shrink-only result.
func SeedBound(list []Line, seed Seed, groups *Groups) []string {
	head, counts := tallied(list), seed.counts()
	groups.follow(head.total, counts)
	headTotal, seeded := groups.sum(head.total), groups.sum(counts)
	firsts := groups.firstLines(head.first)
	var findings []string
	for _, group := range byPath(firsts) {
		if first := firsts[group]; headTotal[group] > seeded[group] {
			findings = append(findings, fmt.Sprintf("%s: testsleep: %s is allowed %d real-clock sleeps, and %s gives it %d: with no base, a file is allowed at most its seed count", first.at(), first.Path, headTotal[group], SeedPath, seeded[group]))
		}
	}
	return findings
}

// counts answers each file of the seed with its count.
func (seed Seed) counts() map[string]int {
	out := map[string]int{}
	for file, row := range seed {
		out[file] = row.Count
	}
	return out
}

// lines answers each file of the seed with its line, which findings name.
func (seed Seed) lines() map[string]Line {
	out := map[string]Line{}
	for file, row := range seed {
		out[file] = Line{File: SeedPath, Number: row.Number, Path: file, Count: row.Count}
	}
	return out
}

// byPath answers the groups of firsts in the order of their first lines' paths, by which findings
// name them.
func byPath(firsts map[string]Line) []string {
	return slices.SortedFunc(maps.Keys(firsts), func(a, b string) int { return strings.Compare(firsts[a].Path, firsts[b].Path) })
}
