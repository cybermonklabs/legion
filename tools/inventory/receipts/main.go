// receipts compares historical Go test failures and skips with current named test events.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"flag"
	"fmt"
	"go/version"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type testID struct {
	pkg, name string
}

type observation struct {
	start, end int
	terminal   string
	ambiguous  bool
	framePart  string
	frameEnds  uint8
}

func (o *observation) problem() string {
	switch {
	case o.ambiguous:
		return "ambiguous-observation"
	case o.start == 0:
		return "missing-start"
	case o.end == 0:
		return "missing-terminal"
	case o.terminal == "bench":
		return "unsupported-terminal"
	case o.frameEnds&frameKind(o.terminal) == 0:
		return "missing-result-frame"
	}
	return ""
}

func frameKind(action string) uint8 {
	switch action {
	case "pass", "PASS":
		return 1
	case "fail", "FAIL":
		return 2
	case "skip", "SKIP":
		return 4
	}
	return 0
}

// Match the same named end frame as Dispatch's Go test collector, including
// the frames of subtests that the collector's top-level report leaves out.
func (o *observation) recordFrame(name, output string) {
	if o.framePart == "" {
		output = strings.TrimLeft(output, " \t")
	}
	text, end := strings.CutSuffix(output, "\n")
	limit := len("--- PASS: ") + len(name) + len(" (")
	o.framePart = strings.Clone(o.framePart + text[:min(len(text), limit-len(o.framePart))])
	if !end {
		return
	}
	detail, framed := strings.CutPrefix(o.framePart, "--- ")
	o.framePart = ""
	kind, reported, _ := strings.Cut(detail, ": ")
	if framed && reported == name+" (" {
		o.frameEnds |= frameKind(kind)
	}
}

type packageRun struct {
	file                     string
	firstLine                int
	startTime                time.Time
	failedBuild, beforeStart bool
	namedFailure             bool
	terminal                 string
	selected                 map[testID]bool
	invocation               recordedRun
	tests                    map[string]*observation
}

func (r *packageRun) complete() bool {
	return !r.startTime.IsZero() && !r.beforeStart && !r.failedBuild && r.terminal != ""
}

func (r *packageRun) record(e testEvent, line int) {
	r.beforeStart = r.beforeStart || !r.startTime.IsZero() && !e.at.IsZero() && e.at.Before(r.startTime)
	if e.name == "" && terminal(e.action) {
		r.terminal, r.failedBuild = e.action, e.failedBuild
	}
	if e.name == "" {
		return
	}
	o := r.tests[e.name]
	if o == nil {
		o = &observation{}
		r.tests[e.name] = o
	}
	switch {
	case e.action == "run":
		o.ambiguous = o.ambiguous || o.start != 0 || o.end != 0
		o.start = line
	case e.action == "output" && e.frame && o.start != 0 && o.end == 0:
		o.recordFrame(e.name, e.output)
	case terminal(e.action) || e.action == "bench":
		r.namedFailure = r.namedFailure || e.action == "fail" && o.start != 0 && o.frameEnds&frameKind(e.action) != 0
		o.ambiguous = o.ambiguous || o.end != 0
		o.end, o.terminal = line, e.action
	default:
		o.framePart = ""
	}
}

func terminal(action string) bool {
	return action == "pass" || action == "fail" || action == "skip"
}

func readObject(raw []byte) (map[string]any, error) {
	if !utf8.Valid(raw) {
		return nil, errors.New("invalid UTF-8 in JSON")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	open, err := d.Token()
	if err != nil {
		return nil, err
	}
	if open != json.Delim('{') {
		return nil, errors.New("expected a JSON object")
	}
	fields := make(map[string]any)
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		key := token.(string)
		if _, exists := fields[key]; exists {
			return nil, fmt.Errorf("duplicate JSON field %q", key)
		}
		var value any
		if err := d.Decode(&value); err != nil {
			return nil, err
		}
		fields[key] = value
	}
	if _, err := d.Token(); err != nil {
		return nil, err
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after JSON object")
	}
	return fields, nil
}

func validName(name string) bool {
	return name != "" && !strings.ContainsFunc(name, unicode.IsSpace)
}

type testEvent struct {
	testID
	action, output     string
	at                 time.Time
	failedBuild, frame bool
}

func readEvent(raw []byte) (testEvent, error) {
	fields, err := readObject(raw)
	if err != nil {
		return testEvent{}, err
	}
	invalid := errors.New("expected a valid unbatched Go test event")
	action, _ := fields["Action"].(string)
	output, hasOutput := fields["Output"].(string)
	if action == "build-output" && hasOutput {
		return testEvent{action: action}, nil
	}
	if action == "build-fail" {
		return testEvent{}, errors.New("Go reported a build failure")
	}
	pkg, _ := fields["Package"].(string)
	name, _ := fields["Test"].(string)
	timestamp, _ := fields["Time"].(string)
	_, hasTestField := fields["Test"]
	_, hasTimeField := fields["Time"]
	if !validName(pkg) || hasTestField && !validName(name) {
		return testEvent{}, invalid
	}
	var at time.Time
	if hasTimeField {
		at, err = time.Parse(time.RFC3339Nano, timestamp)
		if err != nil {
			return testEvent{}, invalid
		}
	}
	switch action {
	case "start":
		if hasTestField || at.IsZero() {
			return testEvent{}, invalid
		}
	case "run", "pause", "cont", "bench":
		if !hasTestField {
			return testEvent{}, invalid
		}
	case "output":
		if !hasOutput {
			return testEvent{}, invalid
		}
	case "pass", "fail", "skip", "attr", "artifacts":
	default:
		return testEvent{}, invalid
	}
	_, failedBuild := fields["FailedBuild"]
	outputType, _ := fields["OutputType"].(string)
	return testEvent{testID: testID{pkg, name}, action: action, at: at, output: output, failedBuild: failedBuild, frame: outputType == "frame"}, nil
}

type log struct {
	packages map[string][]*packageRun
	digest   string
	failed   bool
}

func readLog(path string) (log, error) {
	f, err := os.Open(path)
	if err != nil {
		return log{}, err
	}
	defer f.Close()
	return readLogFrom(path, f)
}

func readLogFrom(path string, source io.Reader) (log, error) {
	digest := sha256.New()
	r := bufio.NewReader(io.TeeReader(source, digest))
	result := log{packages: make(map[string][]*packageRun)}
	for line := 1; ; line++ {
		raw, err := r.ReadBytes('\n')
		if errors.Is(err, io.EOF) && len(raw) == 0 {
			break
		}
		if errors.Is(err, io.EOF) {
			return log{}, fmt.Errorf("%s:%d: unterminated JSON line", path, line)
		}
		if err != nil {
			return log{}, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		e, err := readEvent(raw)
		if err != nil {
			return log{}, fmt.Errorf("%s:%d: %w", path, line, err)
		}
		if e.action == "build-output" {
			continue
		}
		result.failed = result.failed || e.name == "" && e.action == "fail"
		runs := result.packages[e.pkg]
		if e.action == "start" || len(runs) == 0 || runs[len(runs)-1].terminal != "" {
			run := &packageRun{file: path, firstLine: line, tests: make(map[string]*observation)}
			if e.action == "start" {
				run.startTime = e.at
			}
			runs = append(runs, run)
			result.packages[e.pkg] = runs
		}
		runs[len(runs)-1].record(e, line)
	}
	result.digest = hex.EncodeToString(digest.Sum(nil))
	return result, nil
}

type baselineCase struct {
	testID
	line            int
	verdict         string
	failedOrSkipped []string
}

func baselineCases(historical log) ([]baselineCase, error) {
	seen := make(map[testID]bool)
	var selected []baselineCase
	subtests := make(map[testID][]string)
	for pkg, runs := range historical.packages {
		for _, r := range runs {
			if !r.complete() {
				return nil, fmt.Errorf("%s:%d: baseline package %s requires a start and a package terminal from a built test", r.file, r.firstLine, pkg)
			}
			for name, o := range r.tests {
				id := testID{pkg, name}
				problem := o.problem()
				if seen[id] {
					problem = "duplicate observation"
				}
				if problem != "" {
					return nil, fmt.Errorf("%s:%d: baseline %s %s: %s", r.file, max(r.firstLine, o.start, o.end), pkg, name, problem)
				}
				seen[id] = true
				if o.terminal == "fail" || o.terminal == "skip" {
					if root, _, nested := strings.Cut(name, "/"); nested {
						parent := testID{pkg, root}
						subtests[parent] = append(subtests[parent], name)
					} else {
						selected = append(selected, baselineCase{testID: id, line: o.end, verdict: o.terminal})
					}
				}
			}
		}
	}
	for i := range selected {
		selected[i].failedOrSkipped = subtests[selected[i].testID]
		slices.Sort(selected[i].failedOrSkipped)
	}
	slices.SortFunc(selected, func(a, b baselineCase) int { return cmp.Compare(a.line, b.line) })
	return selected, nil
}

type testPair struct {
	baseline, current testID
}

func testPairOf(fields map[string]any) (testPair, bool) {
	oldPkg, _ := fields["baseline_package"].(string)
	oldName, _ := fields["baseline_test"].(string)
	pkg, _ := fields["current_package"].(string)
	name, _ := fields["current_test"].(string)
	return testPair{testID{oldPkg, oldName}, testID{pkg, name}},
		validName(oldPkg) && validName(oldName) && validName(pkg) && validName(name)
}

func readRows(path string) ([]json.RawMessage, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(data, &entries); err != nil || entries == nil {
		return nil, fmt.Errorf("%s: expected a JSON array", path)
	}
	return entries, nil
}

func validateBaseline(path string, baseline []baselineCase) error {
	rows, err := readRows(path)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return fmt.Errorf("%s: empty expected baseline", path)
	}
	expected := make(map[testID]string, len(rows))
	for i, raw := range rows {
		fields, err := readObject(raw)
		if err != nil {
			return fmt.Errorf("%s: expected baseline row %d: %w", path, i+1, err)
		}
		pkg, _ := fields["baseline_package"].(string)
		name, _ := fields["baseline_test"].(string)
		verdict, _ := fields["baseline_verdict"].(string)
		if !validName(pkg) || !validName(name) || strings.Contains(name, "/") || verdict != "fail" && verdict != "skip" {
			return fmt.Errorf("%s: expected baseline row %d requires a package, root test and fail or skip verdict", path, i+1)
		}
		id := testID{pkg, name}
		if _, duplicate := expected[id]; duplicate {
			return fmt.Errorf("%s: expected baseline row %d repeats %s %s", path, i+1, pkg, name)
		}
		expected[id] = verdict
	}
	var differences []string
	for _, c := range baseline {
		switch want := expected[c.testID]; {
		case want == "":
			differences = append(differences, fmt.Sprintf("unexpected %s %s (%s)", c.pkg, c.name, c.verdict))
		case want != c.verdict:
			differences = append(differences, fmt.Sprintf("%s %s: want %s, found %s", c.pkg, c.name, want, c.verdict))
		}
		delete(expected, c.testID)
	}
	for id, verdict := range expected {
		differences = append(differences, fmt.Sprintf("missing %s %s (%s)", id.pkg, id.name, verdict))
	}
	if len(differences) != 0 {
		slices.Sort(differences)
		return fmt.Errorf("baseline differs from %s:\n%s", path, strings.Join(differences, "\n"))
	}
	return nil
}

func readMap(path string, baseline []baselineCase) (map[testID]testID, map[testID]bool, error) {
	entries, err := readRows(path)
	if err != nil {
		return nil, nil, err
	}
	selected := make(map[testID]bool)
	for _, c := range baseline {
		selected[c.testID] = true
	}
	mapped, targets := make(map[testID]testID), make(map[testID]int)
	for i, raw := range entries {
		fields, err := readObject(raw)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: map row %d: %w", path, i+1, err)
		}
		pair, ok := testPairOf(fields)
		if !ok {
			return nil, nil, fmt.Errorf("%s: map row %d requires baseline and current package and test names", path, i+1)
		}
		original, target := pair.baseline, pair.current
		if !selected[original] {
			return nil, nil, fmt.Errorf("%s: map row %d names a test outside the selected baseline: %s %s", path, i+1, original.pkg, original.name)
		}
		if _, exists := mapped[original]; exists {
			return nil, nil, fmt.Errorf("%s: map row %d repeats the same baseline case: %s %s", path, i+1, original.pkg, original.name)
		}
		mapped[original] = target
		targets[target]++
	}
	ambiguous := make(map[testID]bool)
	for target, count := range targets {
		if count > 1 {
			ambiguous[target] = true
		}
		for parent := target.name; ; {
			end := strings.LastIndexByte(parent, '/')
			if end < 0 {
				break
			}
			parent = parent[:end]
			ancestor := testID{target.pkg, parent}
			if targets[ancestor] > 0 {
				ambiguous[target], ambiguous[ancestor] = true, true
			}
		}
	}
	return mapped, ambiguous, nil
}

func validRevision(revision string) bool {
	return (len(revision) == 40 || len(revision) == 64) &&
		!strings.ContainsFunc(revision, func(r rune) bool {
			return (r < '0' || r > '9') && (r < 'a' || r > 'f')
		})
}

type replacement struct {
	reference        string
	requiredTests    []string
	replacesSubtests map[string]string
}

func readReplacementEvidence(path, mapPath, baselineRevision, currentRevision string) (map[testPair]replacement, error) {
	evidenceFile, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	mapFile, err := os.Stat(mapPath)
	if err != nil {
		return nil, err
	}
	if os.SameFile(evidenceFile, mapFile) {
		return nil, errors.New("replacement evidence and comparison map must be separate files")
	}
	entries, err := readRows(path)
	if err != nil {
		return nil, err
	}
	approved := make(map[testPair]replacement)
	for i, raw := range entries {
		if _, err := jsontext.NewDecoder(bytes.NewReader(raw)).ReadValue(); err != nil {
			return nil, fmt.Errorf("%s: replacement evidence row %d: %w", path, i+1, err)
		}
		fields, err := readObject(raw)
		if err != nil {
			return nil, fmt.Errorf("%s: replacement evidence row %d: %w", path, i+1, err)
		}
		pair, ok := testPairOf(fields)
		from, _ := fields["baseline_revision"].(string)
		to, _ := fields["current_revision"].(string)
		ref, _ := fields["equivalence"].(string)
		if !ok || !validRevision(from) || !validRevision(to) || strings.TrimSpace(ref) == "" {
			return nil, fmt.Errorf("%s: replacement evidence row %d requires both test identities, full revisions and an equivalence reference", path, i+1)
		}
		if from != baselineRevision || to != currentRevision {
			continue
		}
		if _, exists := approved[pair]; exists {
			return nil, fmt.Errorf("%s: replacement evidence row %d repeats the same test pair and revisions", path, i+1)
		}
		approval := replacement{reference: ref}
		isCurrent := func(name string) bool {
			return validName(name) && (name == pair.current.name || strings.HasPrefix(name, pair.current.name+"/"))
		}
		if names, supplied := fields["required_current_tests"]; supplied {
			list, ok := names.([]any)
			if !ok || len(list) == 0 {
				return nil, fmt.Errorf("%s: replacement evidence row %d: required_current_tests must be a nonempty array", path, i+1)
			}
			for _, item := range list {
				name, _ := item.(string)
				if !isCurrent(name) || slices.Contains(approval.requiredTests, name) {
					return nil, fmt.Errorf("%s: replacement evidence row %d: invalid or repeated current test %q", path, i+1, name)
				}
				approval.requiredTests = append(approval.requiredTests, name)
			}
		}
		if pairs, supplied := fields["subtest_replacements"]; supplied {
			list, ok := pairs.([]any)
			if !ok {
				return nil, fmt.Errorf("%s: replacement evidence row %d: subtest_replacements must be an array", path, i+1)
			}
			approval.replacesSubtests = make(map[string]string, len(list))
			for _, item := range list {
				ids, _ := item.(map[string]any)
				from, _ := ids["historical_test"].(string)
				to, _ := ids["current_test"].(string)
				if !validName(from) || !strings.HasPrefix(from, pair.baseline.name+"/") ||
					!isCurrent(to) || len(to) <= len(pair.current.name)+1 || approval.replacesSubtests[from] != "" {
					return nil, fmt.Errorf("%s: replacement evidence row %d: invalid or repeated subtest pair %q, %q", path, i+1, from, to)
				}
				approval.replacesSubtests[from] = to
			}
		}
		approved[pair] = approval
	}
	return approved, nil
}

type currentInputs struct {
	packages    map[string][]*packageRun
	missing     []string
	unavailable bool
}

func (c currentInputs) missingStatus() string {
	if c.unavailable {
		return "unavailable-current-log"
	}
	return "empty-current-log"
}

func currentLogs(paths []string, baseline log, evidence map[string]archivedRun) (currentInputs, error) {
	current := currentInputs{packages: make(map[string][]*packageRun)}
	supplied := make(map[string]bool)
	add := func(loaded log, path string, invocation recordedRun) error {
		if len(loaded.packages) == 0 {
			current.missing = append(current.missing, path)
		}
		trusted := invocation.matches(loaded)
		for pkg, runs := range loaded.packages {
			for _, r := range runs {
				for _, original := range baseline.packages[pkg] {
					if !original.startTime.IsZero() && original.startTime.Equal(r.startTime) {
						return fmt.Errorf("%s:%d: current log includes the baseline package receipt for %s", path, r.firstLine, pkg)
					}
				}
				if trusted {
					r.selected = invocation.selected
					r.invocation = invocation
				}
			}
			current.packages[pkg] = append(current.packages[pkg], runs...)
		}
		return nil
	}
	for _, path := range paths {
		loaded, err := readLog(path)
		if err != nil {
			var fileError *os.PathError
			if errors.As(err, &fileError) {
				current.missing = append(current.missing, path)
				current.unavailable = true
				continue
			}
			return currentInputs{}, err
		}
		supplied[loaded.digest] = true
		if err := add(loaded, path, evidence[loaded.digest].invocation); err != nil {
			return currentInputs{}, err
		}
	}
	for _, archived := range evidence {
		if !supplied[archived.stdout.digest] {
			if err := add(archived.stdout, archived.name, archived.invocation); err != nil {
				return currentInputs{}, err
			}
		}
	}
	slices.Sort(current.missing)
	current.missing = slices.Compact(current.missing)
	return current, nil
}

type observedTerminal struct {
	Test    string `json:"test"`
	File    string `json:"file"`
	Line    int    `json:"line"`
	Verdict string `json:"verdict,omitempty"`
}

func (r *packageRun) selectedAncestorProblem(target testID) (observedTerminal, bool) {
	if !r.complete() || !r.invocation.selectsTest(target.name) {
		return observedTerminal{}, false
	}
	leaf := r.tests[target.name]
	started := leaf != nil && leaf.start != 0
	ancestorProblem := false
	for name := target.name; ; {
		slash := strings.LastIndexByte(name, '/')
		if slash < 0 {
			return observedTerminal{}, ancestorProblem
		}
		name = name[:slash]
		topLevel := !strings.Contains(name, "/")
		o := r.tests[name]
		if o == nil || !r.selected[testID{target.pkg, name}] {
			ancestorProblem = ancestorProblem || started && topLevel
			continue
		}
		if started && o.ambiguous {
			ancestorProblem = true
			continue
		}
		if started && (o.start >= leaf.start || o.end != 0 && o.end <= leaf.start) {
			if !topLevel {
				continue
			}
			ancestorProblem = true
		}
		if o.problem() != "" {
			ancestorProblem = ancestorProblem || started
			continue
		}
		if o.terminal == "fail" || o.terminal == "skip" {
			return observedTerminal{name, r.file, o.end, strings.ToUpper(o.terminal)}, true
		}
		if started && leaf.end != 0 && o.end <= leaf.end {
			ancestorProblem = true
		}
	}
}

func observedTerminals(runs []*packageRun, target testID) []observedTerminal {
	var events []observedTerminal
	for _, r := range runs {
		if ancestor, _ := r.selectedAncestorProblem(target); ancestor.Verdict != "" {
			events = append(events, ancestor)
		}
		root := r.tests[target.name]
		if !r.complete() || root == nil || !r.selected[target] {
			continue
		}
		for name, o := range r.tests {
			if name != target.name && (!strings.HasPrefix(name, target.name+"/") || o.start <= root.start || root.end > 0 && o.end >= root.end) {
				continue
			}
			if o.problem() == "" && r.selected[testID{target.pkg, name}] {
				events = append(events, observedTerminal{name, r.file, o.end, strings.ToUpper(o.terminal)})
			}
		}
	}
	slices.SortFunc(events, func(a, b observedTerminal) int {
		if n := strings.Compare(a.File, b.File); n != 0 {
			return n
		}
		if n := strings.Compare(a.Test, b.Test); n != 0 {
			return n
		}
		return a.Line - b.Line
	})
	return slices.Compact(events)
}

func observedFailures(events []observedTerminal) []observedTerminal {
	var failures []observedTerminal
	for _, event := range events {
		if event.Verdict == "FAIL" {
			event.Verdict = ""
			failures = append(failures, event)
		}
	}
	return failures
}

func (r *packageRun) passedTree(pkg, name string) bool {
	o := r.tests[name]
	return o != nil && o.terminal == "pass" && o.problem() == "" && r.selected[testID{pkg, name}] &&
		r.invocation.coversTree(name)
}

func missingSelectedTests(runs []*packageRun, target testID, terminals []observedTerminal) ([]string, []string) {
	known := map[string]bool{target.name: true}
	for _, terminal := range terminals {
		if strings.HasPrefix(terminal.Test, target.name+"/") {
			known[terminal.Test] = true
		}
	}
	missing := make(map[string]bool)
	var files []string
	for _, run := range runs {
		if !run.complete() || !run.invocation.packages[target.pkg] {
			continue
		}
		omitted := false
		for name := range known {
			if o := run.tests[name]; (o == nil || o.start == 0) && run.invocation.selectsTest(name) {
				missing[name] = true
				omitted = true
			}
		}
		if omitted {
			files = append(files, run.file)
		}
	}
	return slices.Sorted(maps.Keys(missing)), files
}

func currentOutcome(packages map[string][]*packageRun, target testID, historical []string, approval replacement, renamed bool, result *row) {
	var files []string
	prefix := target.name + "/"
	var found []*packageRun
	incomplete := false
	runs := packages[target.pkg]
	for _, r := range runs {
		if !r.complete() {
			incomplete = true
			files = append(files, r.file)
		}
		_, observed := r.selectedAncestorProblem(target)
		for name := range r.tests {
			if name == target.name || strings.HasPrefix(name, prefix) {
				observed = true
				break
			}
		}
		if observed {
			found = append(found, r)
			files = append(files, r.file)
		}
	}
	if len(found) == 0 && !incomplete {
		for pkg, runs := range packages {
			if pkg == target.pkg {
				continue
			}
			for _, r := range runs {
				if r.tests[target.name] != nil {
					files = append(files, r.file)
				}
			}
		}
	}
	if len(found) == 0 {
		switch {
		case incomplete:
			result.CurrentStatus = "incomplete-package"
		case len(files) > 0:
			result.CurrentStatus = "wrong-package"
		default:
			result.CurrentStatus = "missing-observation"
		}
	}
	terminals := observedTerminals(runs, target)
	missing, omittedFiles := missingSelectedTests(runs, target, terminals)
	files = append(files, omittedFiles...)
	if len(files) > 0 {
		slices.Sort(files)
		result.CurrentFiles = slices.Compact(files)
	}
	switch {
	case len(found) == 0:
		result.MissingCurrentTests = missing
		return
	case len(found) == 1:
		currentRunOutcome(found[0], target, historical, approval, renamed, incomplete, result)
		if len(missing) == 0 || result.Verdict == "UNKNOWN" {
			result.MissingCurrentTests = append(result.MissingCurrentTests, missing...)
			slices.Sort(result.MissingCurrentTests)
			result.MissingCurrentTests = slices.Compact(result.MissingCurrentTests)
			if result.Verdict == "UNKNOWN" {
				result.ObservedCurrentFailures = observedFailures(terminals)
				ancestor, ancestorProblem := found[0].selectedAncestorProblem(target)
				if result.ObservedCurrentVerdict == "" && ancestor.Verdict != "" {
					result.ObservedCurrentVerdict = ancestor.Verdict
				}
				if result.ObservedCurrentVerdict != "" || ancestorProblem {
					result.ObservedCurrentTerminals = terminals
				}
			}
			return
		}
	case !incomplete && len(missing) == 0:
		var agreed *row
		var negative []observedTerminal
		partial := false
		consistent := true
		for _, run := range found {
			observation := row{Verdict: "UNKNOWN", Equivalence: result.Equivalence}
			currentRunOutcome(run, target, historical, approval, renamed, false, &observation)
			switch {
			case observation.Verdict != "UNKNOWN":
				if agreed != nil && agreed.Verdict != observation.Verdict {
					consistent = false
				}
				if observation.Verdict != "PASS" {
					evidence := observedTerminals([]*packageRun{run}, target)
					if len(evidence) == 0 || negative != nil && !slices.EqualFunc(negative, evidence, func(a, b observedTerminal) bool {
						return a.Test == b.Test && a.Verdict == b.Verdict
					}) {
						consistent = false
					}
					negative = evidence
				}
				agreed = &observation
			case observation.ObservedCurrentVerdict == "" && (observation.CurrentStatus == "missing-replacement-observation" ||
				observation.CurrentStatus == "missing-historical-subtest" || observation.CurrentStatus == "filtered-current-test"):
				partial = true
			default:
				consistent = false
			}
		}
		if agreed != nil && consistent && (!partial || agreed.Verdict == "PASS") {
			result.Verdict, result.CurrentStatus, result.Equivalence = agreed.Verdict, agreed.CurrentStatus, agreed.Equivalence
			if agreed.Verdict != "PASS" {
				result.ObservedCurrentTerminals = terminals
				result.ObservedCurrentFailures = observedFailures(terminals)
			}
			return
		}
	}
	result.Verdict = "UNKNOWN"
	result.CurrentStatus = "ambiguous-observation"
	result.MissingCurrentTests = missing
	result.ObservedCurrentTerminals = terminals
	result.ObservedCurrentFailures = observedFailures(terminals)
}

func currentRunOutcome(r *packageRun, target testID, historical []string, approval replacement, renamed, incomplete bool, result *row) {
	required := make([]string, 0, len(historical))
	for _, name := range historical {
		replaced := approval.replacesSubtests[name]
		if replaced != "" && r.passedTree(target.pkg, replaced) {
			result.Equivalence = approval.reference
			continue
		}
		if replaced != "" {
			result.MissingCurrentTests = append(result.MissingCurrentTests, replaced)
		}
		required = append(required, name)
	}
	for _, name := range approval.requiredTests {
		if !r.passedTree(target.pkg, name) {
			result.MissingCurrentTests = append(result.MissingCurrentTests, name)
		}
	}
	slices.Sort(result.MissingCurrentTests)
	result.MissingCurrentTests = slices.Compact(result.MissingCurrentTests)
	result.Verdict, result.CurrentStatus, result.MissingSubtests = packageOutcome(r, target, incomplete, required)
	if result.Verdict == "PASS" || result.CurrentStatus == "missing-historical-subtest" {
		if _, ancestorProblem := r.selectedAncestorProblem(target); ancestorProblem {
			result.Verdict, result.CurrentStatus = "UNKNOWN", "ambiguous-observation"
		}
	}
	if result.Verdict != "UNKNOWN" && (len(result.MissingSubtests) > 0 || len(result.MissingCurrentTests) > 0) {
		if result.Verdict != "PASS" {
			result.ObservedCurrentVerdict = result.Verdict
		}
		result.Verdict = "UNKNOWN"
		result.CurrentStatus = "missing-replacement-observation"
		if len(result.MissingSubtests) > 0 {
			result.CurrentStatus = "missing-historical-subtest"
		}
	}
	if result.Verdict != "UNKNOWN" && (!renamed || result.Verdict != "PASS") && !r.invocation.coversTree(target.name) {
		if result.Verdict != "PASS" {
			result.ObservedCurrentVerdict = result.Verdict
		}
		result.Verdict, result.CurrentStatus = "UNKNOWN", "filtered-current-test"
	}
}

func packageOutcome(r *packageRun, target testID, incomplete bool, required []string) (verdict, status string, missing []string) {
	exact := r.tests[target.name]
	if exact == nil {
		return "UNKNOWN", "missing-start", nil
	}
	if problem := exact.problem(); problem != "" {
		return "UNKNOWN", problem, nil
	}
	if !r.complete() || incomplete && exact.terminal == "pass" {
		return "UNKNOWN", "incomplete-package", nil
	}
	if r.terminal == "skip" {
		return "UNKNOWN", "inconsistent-package", nil
	}
	if !r.selected[target] {
		return "UNKNOWN", "unproven-current-run", nil
	}
	var failed, skipped bool
	prefix := target.name + "/"
	for _, historical := range required {
		_, suffix, _ := strings.Cut(historical, "/")
		if name := prefix + suffix; r.tests[name] == nil || !r.invocation.coversTree(name) {
			missing = append(missing, historical)
		}
	}
	var descendants []string
	for child := range r.tests {
		if strings.HasPrefix(child, prefix) {
			descendants = append(descendants, child)
		}
	}
	slices.Sort(descendants)
	for _, child := range descendants {
		o := r.tests[child]
		if problem := o.problem(); problem != "" {
			return "UNKNOWN", "descendant-" + problem, missing
		}
		if o.start <= exact.start || o.end >= exact.end {
			return "UNKNOWN", "descendant-outside-test", missing
		}
		failed = failed || o.terminal == "fail"
		skipped = skipped || o.terminal == "skip"
	}
	switch {
	case exact.terminal == "fail":
		return "FAIL", "failed", missing
	case exact.terminal == "skip":
		return "SKIP", "skipped", missing
	case failed:
		return "FAIL", "descendant-failed", missing
	case skipped:
		return "SKIP", "descendant-skipped", missing
	}
	if r.terminal == "fail" && !r.namedFailure {
		return "UNKNOWN", "unexplained-package-failure", missing
	}
	if len(missing) > 0 {
		return "UNKNOWN", "missing-historical-subtest", missing
	}
	return "PASS", "passed", nil
}

type row struct {
	BaselineFile             string             `json:"baseline_file"`
	BaselinePackage          string             `json:"baseline_package"`
	BaselineTest             string             `json:"baseline_test"`
	BaselineLine             int                `json:"baseline_line"`
	BaselineVerdict          string             `json:"baseline_verdict"`
	CurrentPackage           *string            `json:"current_package"`
	CurrentTest              *string            `json:"current_test"`
	CurrentFiles             []string           `json:"current_files"`
	CurrentStatus            string             `json:"current_status"`
	Verdict                  string             `json:"verdict"`
	Equivalence              string             `json:"equivalence,omitempty"`
	MissingSubtests          []string           `json:"missing_historical_subtests,omitempty"`
	ObservedCurrentVerdict   string             `json:"observed_current_verdict,omitempty"`
	MissingCurrentTests      []string           `json:"missing_current_tests,omitempty"`
	ObservedCurrentFailures  []observedTerminal `json:"observed_current_failures,omitempty"`
	ObservedCurrentTerminals []observedTerminal `json:"observed_current_terminals,omitempty"`
}

type options struct {
	baseline, expectedBaseline    string
	baselineSHA256                string
	mapPath                       string
	replacementEvidence           string
	baselineRevision              string
	currentRevision               string
	currentTree                   string
	currentToolchains             []string
	currentEvidence, evidencePins []string
	publicationPods               []string
	lookupPublication             publicationLookup
	inventory                     bool
	current                       []string
}

func compare(opts options, out io.Writer) (int, error) {
	history, err := readLog(opts.baseline)
	if err != nil {
		return 2, err
	}
	if len(history.packages) == 0 {
		return 2, fmt.Errorf("%s: no Go test package events", opts.baseline)
	}
	baseline, err := baselineCases(history)
	if err != nil {
		return 2, err
	}
	if err := validateBaseline(opts.expectedBaseline, baseline); err != nil {
		return 2, err
	}
	if history.digest != opts.baselineSHA256 {
		return 2, fmt.Errorf("%s: baseline stdout does not match the retained SHA-256", opts.baseline)
	}
	var mapped map[testID]testID
	var approved map[testPair]replacement
	var ambiguous map[testID]bool
	var current currentInputs
	if !opts.inventory {
		mapped, ambiguous, err = readMap(opts.mapPath, baseline)
		if err != nil {
			return 2, err
		}
		if opts.replacementEvidence != "" {
			approved, err = readReplacementEvidence(opts.replacementEvidence, opts.mapPath, opts.baselineRevision, opts.currentRevision)
			if err != nil {
				return 2, err
			}
		}
		pins := make([]string, 0, len(opts.publicationPods))
		for i, pod := range opts.publicationPods {
			digest, err := opts.lookupPublication(pod, opts.currentRevision, opts.currentTree)
			if err != nil {
				return 2, fmt.Errorf("publication for pod %s: %w", pod, err)
			}
			if len(opts.evidencePins) != 0 && opts.evidencePins[i] != digest {
				return 2, fmt.Errorf("archive SHA-256 disagrees with the authenticated publication for pod %s", pod)
			}
			pins = append(pins, digest)
		}
		evidence, err := readRunEvidence(opts.currentEvidence, pins, opts.currentRevision, opts.currentTree, opts.currentToolchains)
		if err != nil {
			return 2, err
		}
		current, err = currentLogs(opts.current, history, evidence)
		if err != nil {
			return 2, err
		}
	}
	e := json.NewEncoder(out)
	code := 0
	for _, c := range baseline {
		result := row{BaselineFile: opts.baseline, BaselinePackage: c.pkg, BaselineTest: c.name,
			BaselineLine: c.line, BaselineVerdict: c.verdict, CurrentFiles: []string{}, Verdict: "UNKNOWN"}
		target, exists := mapped[c.testID]
		approval := approved[testPair{c.testID, target}]
		if exists {
			result.CurrentPackage, result.CurrentTest = &target.pkg, &target.name
			if target != c.testID {
				result.Equivalence = approval.reference
			}
		}
		switch {
		case opts.inventory:
			result.CurrentStatus = "inventory-only"
		case len(current.packages) == 0 && len(current.missing) != 0:
			result.CurrentStatus, result.CurrentFiles = current.missingStatus(), current.missing
		case !exists:
			result.CurrentStatus = "absent-mapping"
		case ambiguous[target]:
			result.CurrentStatus = "ambiguous-mapping"
		case target != c.testID && len(approval.requiredTests) == 0:
			result.CurrentStatus = "unsupported-replacement"
		default:
			currentOutcome(current.packages, target, c.failedOrSkipped, approval, target != c.testID, &result)
			if result.CurrentStatus == "missing-observation" && len(current.missing) != 0 {
				result.CurrentStatus = current.missingStatus()
				result.CurrentFiles = append(result.CurrentFiles, current.missing...)
				slices.Sort(result.CurrentFiles)
				result.CurrentFiles = slices.Compact(result.CurrentFiles)
			}
		}
		if !opts.inventory {
			switch result.Verdict {
			case "UNKNOWN":
				code = 2
			case "FAIL", "SKIP":
				code = max(code, 1)
			}
		}
		if err := e.Encode(result); err != nil {
			return 2, err
		}
	}
	if len(current.missing) != 0 {
		return 2, fmt.Errorf("%s: %s", current.missingStatus(), strings.Join(current.missing, ", "))
	}
	return code, nil
}

const help = `Compare named historical Go test failures and skips with current Go test events.

  receipts --baseline old.jsonl --baseline-sha256 SHA256 \
      --expected-baseline original-roots.json --inventory-only
  receipts --baseline old.jsonl --baseline-sha256 SHA256 \
      --expected-baseline original-roots.json --map reviewed.json \
      --current-evidence receipts.tar.gz --current-evidence-publication POD \
      --current-revision COMMIT --current-tree TREE --current-toolchain go1.27.3
  receipts --capture-command invocations.json --current-revision COMMIT --current-tree TREE

The expected baseline is a separate, independently enumerated JSON array of
rows with baseline_package, baseline_test and baseline_verdict (fail or skip).
Obtain the baseline SHA-256 from the independently retained original
runner capture. It binds the historical subtests as well as the roots.

The map is a JSON array of rows with baseline_package, baseline_test,
current_package and current_test. Name both packages on every row.

For a changed package or test name, pass --replacement-evidence FILE with
--baseline-revision and --current-revision. Each row in the independently
reviewed evidence array names both test identities, both full Git revisions,
an equivalence reference and required_current_tests, the full names of the
current tests and subtests that exercise the reviewed assertions. To substitute
an assertion for a historical failed or skipped subtest, add an entry with
historical_test and current_test to subtest_replacements. Each credited
replacement must pass with its full subtree selected in the same run.
The comparison map cannot supply this evidence.

Use --capture-command to print the command for a managed remote test with
--artifacts /work/out, --one-shot and --submit-once. The invocation array
contains name, package (a relative Dispatch API test package) and run (a Go
test selector). Extract out/receipts.tar.gz from the managed output.

For each current archive, supply the managed pod name in
--current-evidence-publication. The operator sets LEGION_RECEIPT_AUDIT_PROJECT,
LEGION_RECEIPT_AUDIT_WORKER and LEGION_RECEIPT_AUDIT_NAMESPACE for the
deployment's authenticated audit API. The command reads the admitted
capture program and source, then takes the archive digest from the
terminated container's message. A supplied digest can double-check that
record. Each archived Go invocation contributes its own stdout, including
failed runs, even without a local --current copy. Raw --current events alone
can identify unresolved observations.
Every credited case needs the selected package start, an untagged package
terminal, and matching named result frames. The output lists each
historical fail or skip root once in terminal line order.
When complete invocations disagree, the row stays UNKNOWN. Agreeing failures
or skips require full selection and matching named terminals. If an invocation
selects a known current test that never starts, the receipt names that test in
missing_current_tests and includes the invocation's source file.
When a required historical child is missing, the row stays UNKNOWN and
names the child. An observed current failure or skip remains visible in
observed_current_verdict.

Exit 0 for a complete inventory in inventory-only mode or all cases passing
in comparison mode. Exit 1 for failures or skips when every case has an
outcome. Exit 2 for any UNKNOWN comparison row or invalid input.
`

func run(args []string, stdout, stderr io.Writer) int {
	return runWithPublication(args, stdout, stderr, readPublication)
}

func runWithPublication(args []string, stdout, stderr io.Writer, lookup publicationLookup) int {
	opts := options{lookupPublication: lookup}
	var capture string
	flags := flag.NewFlagSet("receipts", flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.Usage = func() {}
	flags.StringVar(&opts.baseline, "baseline", "", "historical Go JSONL log")
	flags.StringVar(&opts.baselineSHA256, "baseline-sha256", "", "retained historical stdout SHA-256")
	flags.StringVar(&opts.expectedBaseline, "expected-baseline", "", "independently enumerated baseline roots JSON file")
	flags.BoolVar(&opts.inventory, "inventory-only", false, "list the historical cases without current evidence")
	flags.StringVar(&opts.mapPath, "map", "", "per-case comparison mapping JSON file")
	flags.StringVar(&opts.replacementEvidence, "replacement-evidence", "", "independently reviewed replacement evidence JSON file")
	flags.StringVar(&opts.baselineRevision, "baseline-revision", "", "full Git revision of the historical log")
	flags.StringVar(&opts.currentRevision, "current-revision", "", "full Git revision of the current logs")
	flags.StringVar(&opts.currentTree, "current-tree", "", "expected tested Git tree")
	flags.StringVar(&capture, "capture-command", "", "print the reviewed managed capture command for an invocation JSON file")
	flags.Func("current-toolchain", "expected Go release version (repeatable)", func(toolchain string) error {
		if !version.IsValid(toolchain) {
			return errors.New("expected a Go release version such as go1.27.3")
		}
		opts.currentToolchains = append(opts.currentToolchains, toolchain)
		return nil
	})
	flags.Func("current-evidence", "managed runner output archive (repeatable)", func(path string) error {
		if path == "" {
			return errors.New("expected an archive path")
		}
		opts.currentEvidence = append(opts.currentEvidence, path)
		return nil
	})
	flags.Func("current-evidence-publication", "managed runner pod name from the authenticated audit API (repeatable)", func(pod string) error {
		if !dnsName.MatchString(pod) {
			return errors.New("expected a managed pod name")
		}
		opts.publicationPods = append(opts.publicationPods, pod)
		return nil
	})
	flags.Func("current-evidence-sha256", "independently retained runner archive SHA-256 (repeatable)", func(pin string) error {
		if len(pin) != 2*sha256.Size || !validRevision(pin) {
			return errors.New("expected an archive SHA-256")
		}
		opts.evidencePins = append(opts.evidencePins, pin)
		return nil
	})
	flags.Func("current", "current Go JSONL log (repeatable)", func(path string) error {
		if path == "" {
			return errors.New("expected a log path")
		}
		opts.current = append(opts.current, path)
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(stdout, help)
			flags.SetOutput(stdout)
			flags.PrintDefaults()
			return 0
		}
		return 2
	}
	if capture != "" {
		if flags.NArg() != 0 || flags.NFlag() != 3 || !validRevision(opts.currentRevision) || !validRevision(opts.currentTree) {
			fmt.Fprintln(stderr, "use --capture-command with the full Git revision and tree")
			return 2
		}
		request, err := os.ReadFile(capture)
		if err == nil {
			_, err = decodeRequests(request)
		}
		if err != nil {
			fmt.Fprintln(stderr, "UNKNOWN:", err)
			return 2
		}
		fmt.Fprintln(stdout, captureCommand(opts.currentRevision, opts.currentTree, encodeCaptureRequests(request)))
		return 0
	}
	if flags.NArg() != 0 || opts.baseline == "" || opts.expectedBaseline == "" ||
		len(opts.baselineSHA256) != 2*sha256.Size || !validRevision(opts.baselineSHA256) {
		fmt.Fprintln(stderr, "supply --baseline, --baseline-sha256 and --expected-baseline; see --help")
		return 2
	}
	if opts.inventory == (opts.mapPath != "") || opts.inventory == (len(opts.current)+len(opts.publicationPods) != 0) {
		fmt.Fprintln(stderr, "use current logs or a managed archive with --map, or use --inventory-only alone")
		return 2
	}
	if opts.replacementEvidence != "" || opts.baselineRevision != "" {
		if opts.inventory || opts.replacementEvidence == "" || !validRevision(opts.baselineRevision) || !validRevision(opts.currentRevision) {
			fmt.Fprintln(stderr, "use --replacement-evidence with both full Git revisions in comparison mode")
			return 2
		}
	}
	if len(opts.evidencePins) != 0 && len(opts.evidencePins) != len(opts.publicationPods) {
		fmt.Fprintln(stderr, "a caller-supplied archive SHA-256 needs a matching authenticated publication")
		return 2
	}
	if len(opts.currentEvidence) != len(opts.publicationPods) ||
		len(opts.publicationPods) != 0 && (opts.inventory || !validRevision(opts.currentRevision) ||
			!validRevision(opts.currentTree) || len(opts.currentToolchains) == 0) {
		fmt.Fprintln(stderr, "supply one --current-evidence archive per --current-evidence-publication, with the current Git revision, tree and Go toolchain")
		return 2
	}
	code, err := compare(opts, stdout)
	if err != nil {
		fmt.Fprintln(stderr, "UNKNOWN:", err)
	}
	return code
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}
