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

const (
	ListName    = "go_sleeps.txt"
	SeedPath    = "packages/envoy/internal/lint/testsleep/seed.txt"
	CentralList = "packages/envoy/internal/lint/testsleep/sleeps.txt"
)

const defsPath = "packages/envoy/internal/lint/testsleep/defs.bzl"

func ListOf(dir string) string {
	if dir == "." || dir == "" {
		return ListName
	}
	return dir + "/" + ListName
}

const (
	OutsideProcess = "outside-process-or-server"
	TimingSubject  = "timing-as-subject"
	Convertible    = "convertible"
	Pending        = "pending"
)

var categories = []string{Pending, Convertible, TimingSubject, OutsideProcess}

const minReasonWords = 8

type Line struct {
	File     string
	Number   int
	Path     string
	Count    int
	Category string
	Reason   string
}

func (line Line) at() string {
	return fmt.Sprintf("%s:%d", line.File, line.Number)
}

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

func inPackage(file string) error {
	elements := strings.Split(file, "/")
	if path.Clean(file) != file || path.IsAbs(file) || !strings.HasSuffix(file, ".go") || slices.Contains(elements, "..") || slices.Contains(elements, "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file, relative to the list's directory, with no .. element and below no testdata directory", file)
	}
	return nil
}

func fromPackage(dir, file string) string {
	if dir == "." || dir == "" {
		return file
	}
	return dir + "/" + file
}

func inScope(file string) error {
	if path.Clean(file) != file || !strings.HasSuffix(file, ".go") || slices.Contains(strings.Split(file, "/"), "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file, relative to the repository root, below no testdata directory", file)
	}
	return nil
}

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

var issueKey = regexp.MustCompile(`^[A-Z][A-Z0-9]*-[0-9]+$`)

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

func rowError(number int, format string, args ...any) error {
	return &lineError{line: number, reason: fmt.Errorf(format, args...)}
}

func rowFinding(file string, err error) string {
	if row := (*lineError)(nil); errors.As(err, &row) {
		return fmt.Sprintf("%s:%d: testsleep: %v", file, row.line, row.reason)
	}
	return fmt.Sprintf("%s: testsleep: %v", file, err)
}

type Seed map[string]struct{ Count, Number int }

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

func (classes Classes) String() string {
	var each []string
	for _, category := range categories {
		each = append(each, fmt.Sprintf("%s %d lines %d sleeps", category, classes[category].Lines, classes[category].Sleeps))
	}
	return strings.Join(each, ", ")
}

const remedy = "wait for the fact the test needs (testwait.Until, Receive), advance a fake clock (clocktest.Fake) or run the test in a synctest bubble; a sleep that stays needs a line of its package's " + ListName + " with its reason, which only a file of the seed may get"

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

type Base struct {
	Commit     string
	Lists      map[string]string
	Central    string
	HasCentral bool
	Seed       string
	HasSeed    bool
}

const CentralBase = "the base holds " + CentralList + ", the one list of the repository before each package held its own, and the packages' lists are compared with its lines"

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

func (seed Seed) counts() map[string]int {
	out := map[string]int{}
	for file, row := range seed {
		out[file] = row.Count
	}
	return out
}

func (seed Seed) lines() map[string]Line {
	out := map[string]Line{}
	for file, row := range seed {
		out[file] = Line{File: SeedPath, Number: row.Number, Path: file, Count: row.Count}
	}
	return out
}

func byPath(firsts map[string]Line) []string {
	return slices.SortedFunc(maps.Keys(firsts), func(a, b string) int { return strings.Compare(firsts[a].Path, firsts[b].Path) })
}
