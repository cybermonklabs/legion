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
// .go file of one of the scope's modules, relative to the repository root, below no testdata
// directory; the count is 1 or more, written in decimal; the category is OutsideProcess,
// TimingSubject, Convertible or Pending. A Pending line ends at its category. Every other line has
// a reason of at least 8 words. An OutsideProcess reason in packages/daemon is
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
		if err := line.reasonHolds(s.moduleOf(line.Path) == "packages/daemon"); err != nil {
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

// inScope is nil when file is a clean path of a .go file of one of the scope's modules, below no
// testdata directory.
func (s Scope) inScope(file string) error {
	if path.Clean(file) != file || !strings.HasSuffix(file, ".go") || s.moduleOf(file) == "" || slices.Contains(strings.Split(file, "/"), "testdata") {
		return fmt.Errorf("%s is no clean path of a .go file of %s, relative to the repository root, below no testdata directory", file, strings.Join(slices.Sorted(maps.Keys(s.modules)), ", "))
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

// remedy is what a refused sleep is asked to do instead.
const remedy = "wait for the fact the test needs (testwait.Until, Receive), advance a fake clock (clocktest.Fake) or run the test in a synctest bubble; a sleep that stays needs a line of sleeps.txt with its reason, which only a file of the seed may get"

// Check judges the tree against the list at the head, a file and the paths the moves carried it to
// as one (groups): each real-clock sleep of census past its file's allowance (each sleep of a file
// the list does not name), each file whose allowance is above its sleeps, which lowers its lines,
// and each Pending or Convertible line that seed, the seed at the head (nil for none), does not
// allow. Each finding is one line that names the file and the line:
// "<file>:<line>[:<column>]: testsleep: <detail>".
func Check(census map[string][]Sleep, list []Line, seed Seed, groups *Groups) []string {
	var findings []string
	t := tallied(list)
	groups.followHead(t.total)
	allowed := groups.sum(t.total)
	named, first := groups.named(t.first)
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
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: the list allows %s %d real-clock sleeps and it holds %d: lower its lines to %d, or delete them at 0", ListPath, first[group], named[group], allowed[group], held[group], held[group]))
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

// Base is the list and the seed at the change's base, each as its text, or absent; the census of
// the base's tree, which judges the list's first expansion; and the relation from the base to the
// head over the files the rule read at the base.
type Base struct {
	// Commit names the base in findings.
	Commit           string
	List, Seed       string
	HasList, HasSeed bool
	// Census is each file's count of real-clock sleeps in the base's tree (Census over it), by its
	// path relative to the repository root; nil where the run did not read it.
	Census map[string]int
	// Carry is the relation from the base to the head (Scope.CarryFrom).
	Carry Carry
}

// Compare judges the list and the seed at the head against base, which holds a list: one of this
// form, or #6934's. A file and the paths it stands for are one (groups): a path the base's list,
// seed or census names and each path the relation since the base takes it to, git's renames
// included, and a path the head's list or seed names and each path the head's maps take it to, so
// a file's lines follow it across a move, and a file that only takes a listed file's name
// elsewhere is a new file. Against a list of this form, each file's allowance is at most the
// base's, and a file the base's list does not name has none; its Pending count is at most the
// base's; what its Pending count gave up may move to Convertible or to a reason, and nothing else
// does, so a Convertible sleep leaves the list only as it is converted, and no reasoned sleep
// becomes a temporary one; and where the base holds a seed, the head's seed adds no file and
// raises no count. Against #6934's list (the list's first expansion), each file's allowance is at
// most its count in #6934's list or else in seed, the seed at the head, and the seed is bound by
// the census of the base's tree: it names only files that hold sleeps there, each at most at its
// count there, so the proposed seed is no authority of its own. And a change that both loses a
// file the rule read at the base whose line allowed sleeps, or a destination a map took such a file
// to, and adds a sleep that no file of the base traces to, where the rule does not read it, is
// refused at that sleep's file (unrecorded). A base with no list, a base that holds #6934's list
// and a seed, a first expansion whose base census the run did not read, and a base list or seed
// that cannot be read are errors, which say why.
func Compare(list []Line, seed Seed, base Base, groups *Groups) ([]string, error) {
	if !base.HasList {
		return nil, fmt.Errorf("the base %s holds no %s: a base holds the list, and the seed alone is judged only by a run with no base (CI_COMPARISON_KIND=none)", base.Commit, ListPath)
	}
	var findings []string
	head := tallied(list)
	var allowedAtBase map[string]int
	baseList, err := groups.head.ParseList(base.List)
	if err != nil {
		inherited, inheritedErr := groups.head.parseInherited(base.List)
		switch {
		case inheritedErr != nil:
			return nil, fmt.Errorf("%s at the base %s is neither this list (%v) nor #6934's (%v)", ListPath, base.Commit, err, inheritedErr)
		case base.HasSeed:
			return nil, fmt.Errorf("%s at the base %s is #6934's, and the base holds %s, which comes only with this list's form", ListPath, base.Commit, SeedPath)
		case base.Census == nil:
			return nil, fmt.Errorf("%s at the base %s is #6934's, and the first expansion is judged against the census of the base's tree, which this run did not read", ListPath, base.Commit)
		}
		allowedAtBase = inherited
		findings = append(firstExpansion(head, inherited, seed, base.Commit, groups), seedOverCensus(seed, base.Census, base.Commit, groups)...)
	} else {
		was := tallied(baseList)
		allowedAtBase = was.total
		groups.followHead(head.total)
		groups.followBase(was.total)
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
		parsed, err := groups.head.ParseSeed(base.Seed)
		if err != nil {
			return nil, fmt.Errorf("%s at the base %s: %w", SeedPath, base.Commit, err)
		}
		headSeed, wasSeed := seed.counts(), parsed.counts()
		groups.followHead(headSeed)
		groups.followBase(wasSeed)
		headSums, wasSums := groups.sum(headSeed), groups.sum(wasSeed)
		named, first := groups.named(seed.numbers())
		for _, group := range byName(named) {
			if headSums[group] > wasSums[group] {
				findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s seeds %s with %d, and the seed at the base %s gives it %d: the seed only gets shorter", SeedPath, first[group], SeedPath, named[group], headSums[group], base.Commit, wasSums[group]))
			}
		}
	}
	return append(findings, unrecorded(base.Carry, allowedAtBase)...), nil
}

// unrecorded answers a finding at each file of carry.Untraced, a new sleep where the rule does not
// read it that no file of the base traces to, when the change also loses a file the rule read at the
// base whose line there allowed sleeps (allowed, by the keys of the base's list, followed through
// the base's maps), or a destination of a map that took such a file, which reads as that file
// deleted there: the two together can be one move the relation does not record. A sleep-free new
// file under a moved directory, a new file whose sleep the rule reads, a sleep a change converts,
// and a lost file or destination with no sleep-holding untraced file beside it pass.
func unrecorded(carry Carry, allowed map[string]int) []string {
	var lost []string
	for _, file := range carry.Lost {
		if carry.baseAllows(allowed, file) {
			lost = append(lost, file)
		}
	}
	var losses, from []string
	if len(lost) > 0 {
		losses = append(losses, fmt.Sprintf("%s, which the rule read at the base and whose line allows sleeps, has no destination", strings.Join(lost, ", ")))
		from = append(from, lost...)
	}
	for index := 0; index < len(carry.Missing); {
		at := carry.Missing[index]
		var took []string
		for ; index < len(carry.Missing) && carry.Missing[index].Destination == at.Destination && carry.Missing[index].Manifest == at.Manifest; index++ {
			if carry.baseAllows(allowed, carry.Missing[index].File) {
				took = append(took, carry.Missing[index].File)
			}
		}
		if len(took) > 0 {
			losses = append(losses, fmt.Sprintf("%s, where the map %s took %s, which the rule read at the base and whose line allows sleeps, is missing at the head", at.Destination, at.Manifest, strings.Join(took, ", ")))
			from = append(from, at.Destination)
		}
	}
	if len(losses) == 0 {
		return nil
	}
	var findings []string
	for _, file := range slices.Sorted(maps.Keys(carry.Untraced)) {
		put := "the change adds " + file
		if via := carry.Untraced[file]; via != "" {
			put = fmt.Sprintf("the map %s puts %s", via, file)
		}
		findings = append(findings, fmt.Sprintf("%s:1: testsleep: %s, which no file of the base traces to and which the rule does not read, and it holds a real-clock sleep, while %s: record the move (a rename git detects, a file_rename from %s, or split the change)", file, put, strings.Join(losses, "; "), strings.Join(from, " or ")))
	}
	return findings
}

// ParseRenames reads the renames git prints with diff -M --diff-filter=R --name-status, one line a
// file, "R<score>\t<path at the base>\t<path at the head>", into a map from the path at the base to
// the path at the head.
func ParseRenames(text string) (map[string]string, error) {
	renames := map[string]string{}
	for index, raw := range strings.Split(text, "\n") {
		if raw == "" {
			continue
		}
		fields := strings.Split(raw, "\t")
		if len(fields) != 3 || !strings.HasPrefix(fields[0], "R") || fields[1] == "" || fields[2] == "" {
			return nil, fmt.Errorf("line %d, %q, is no rename that git diff -M --name-status prints", index+1, raw)
		}
		renames[fields[1]] = fields[2]
	}
	return renames, nil
}

// firstExpansion judges the head's allowance against inherited, #6934's list at the base (each
// file's count, by its path relative to the repository root), which a run with no base gives empty:
// each file is allowed at most its count there, or else its count in seed.
func firstExpansion(head tally, inherited map[string]int, seed Seed, commit string, groups *Groups) []string {
	seeded := seed.counts()
	groups.followHead(head.total, seeded)
	groups.followBase(inherited)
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

// seedOverCensus judges seed against census, the census of the base's tree: each file the seed
// names holds sleeps there, at least as many as its seed count.
func seedOverCensus(seed Seed, census map[string]int, commit string, groups *Groups) []string {
	seeded := seed.counts()
	groups.followHead(seeded)
	groups.followBase(census)
	seedSums, censusSums := groups.sum(seeded), groups.sum(census)
	named, first := groups.named(seed.numbers())
	var findings []string
	for _, group := range byName(named) {
		if seedSums[group] > censusSums[group] {
			findings = append(findings, fmt.Sprintf("%s:%d: testsleep: %s seeds %s with %d, and the census of the base %s gives it %d: the first seed is the census of the base, and no more", SeedPath, first[group], SeedPath, named[group], seedSums[group], commit, censusSums[group]))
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
