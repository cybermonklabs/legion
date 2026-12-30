// receipts compares historical Go test failures and skips with current named test events.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"go/version"
	"io"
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
	digest := sha256.New()
	r := bufio.NewReader(io.TeeReader(f, digest))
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
	replacesSubtests map[string]bool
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
		if names, supplied := fields["replaces_subtests"]; supplied {
			list, ok := names.([]any)
			if !ok {
				return nil, fmt.Errorf("%s: replacement evidence row %d: replaces_subtests must be an array", path, i+1)
			}
			approval.replacesSubtests = make(map[string]bool, len(list))
			for _, item := range list {
				name, _ := item.(string)
				if !validName(name) || !strings.HasPrefix(name, pair.baseline.name+"/") || approval.replacesSubtests[name] {
					return nil, fmt.Errorf("%s: replacement evidence row %d: invalid or repeated historical subtest %q", path, i+1, name)
				}
				approval.replacesSubtests[name] = true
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

func currentLogs(paths []string, baseline log, evidence map[string]recordedRun) (currentInputs, error) {
	current := currentInputs{packages: make(map[string][]*packageRun)}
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
		if len(loaded.packages) == 0 {
			current.missing = append(current.missing, path)
		}
		run := evidence[loaded.digest]
		for pkg, runs := range loaded.packages {
			for _, r := range runs {
				for _, original := range baseline.packages[pkg] {
					if !original.startTime.IsZero() && original.startTime.Equal(r.startTime) {
						return currentInputs{}, fmt.Errorf("%s:%d: current log includes the baseline package receipt for %s", path, r.firstLine, pkg)
					}
				}
				if len(runs) == 1 && loaded.failed == (run.exit == 1) {
					r.selected = run.selected
				}
			}
			current.packages[pkg] = append(current.packages[pkg], runs...)
		}
	}
	slices.Sort(current.missing)
	current.missing = slices.Compact(current.missing)
	return current, nil
}

func currentOutcome(packages map[string][]*packageRun, target testID, required []string) (verdict, status string, files, missing []string) {
	files = []string{}
	prefix := target.name + "/"
	var found []*packageRun
	incomplete := false
	for _, r := range packages[target.pkg] {
		if !r.complete() {
			incomplete = true
			files = append(files, r.file)
		}
		for name := range r.tests {
			if name == target.name || strings.HasPrefix(name, prefix) {
				found = append(found, r)
				files = append(files, r.file)
				break
			}
		}
	}
	slices.Sort(files)
	files = slices.Compact(files)
	if len(found) == 0 {
		if incomplete {
			return "UNKNOWN", "incomplete-package", files, nil
		}
		for pkg, runs := range packages {
			if pkg != target.pkg {
				for _, r := range runs {
					if r.tests[target.name] != nil {
						files = append(files, r.file)
					}
				}
			}
		}
		if len(files) > 0 {
			slices.Sort(files)
			return "UNKNOWN", "wrong-package", slices.Compact(files), nil
		}
		return "UNKNOWN", "missing-observation", files, nil
	}
	if len(found) != 1 {
		return "UNKNOWN", "ambiguous-observation", files, nil
	}
	verdict, status, missing = packageOutcome(found[0], target, incomplete, required)
	return verdict, status, files, missing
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
		if r.tests[prefix+suffix] == nil {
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
	if len(missing) > 0 {
		return "UNKNOWN", "missing-historical-subtest", missing
	}
	if r.terminal == "fail" && !r.namedFailure {
		return "UNKNOWN", "unexplained-package-failure", nil
	}
	return "PASS", "passed", nil
}

type row struct {
	BaselineFile           string   `json:"baseline_file"`
	BaselinePackage        string   `json:"baseline_package"`
	BaselineTest           string   `json:"baseline_test"`
	BaselineLine           int      `json:"baseline_line"`
	BaselineVerdict        string   `json:"baseline_verdict"`
	CurrentPackage         *string  `json:"current_package"`
	CurrentTest            *string  `json:"current_test"`
	CurrentFiles           []string `json:"current_files"`
	CurrentStatus          string   `json:"current_status"`
	Verdict                string   `json:"verdict"`
	Equivalence            string   `json:"equivalence,omitempty"`
	MissingSubtests        []string `json:"missing_historical_subtests,omitempty"`
	ObservedCurrentVerdict string   `json:"observed_current_verdict,omitempty"`
}

type options struct {
	baseline, expectedBaseline string
	baselineSHA256             string
	mapPath                    string
	replacementEvidence        string
	baselineRevision           string
	currentRevision            string
	currentTree                string
	currentToolchains          []string
	currentEvidence            string
	inventory                  bool
	current                    []string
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
		evidence, err := readRunEvidence(opts.currentEvidence, opts.currentRevision, opts.currentTree, opts.currentToolchains)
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
		case target != c.testID && approval.reference == "":
			result.CurrentStatus = "unsupported-replacement"
		default:
			required := c.failedOrSkipped
			if len(approval.replacesSubtests) > 0 {
				required = nil
				for _, historical := range c.failedOrSkipped {
					if approval.replacesSubtests[historical] {
						result.Equivalence = approval.reference
					} else {
						required = append(required, historical)
					}
				}
			}
			result.Verdict, result.CurrentStatus, result.CurrentFiles, result.MissingSubtests = currentOutcome(current.packages, target, required)
			if result.CurrentStatus == "missing-observation" && len(current.missing) != 0 {
				result.CurrentStatus, result.CurrentFiles = current.missingStatus(), current.missing
			}
			if len(result.MissingSubtests) > 0 && result.Verdict != "UNKNOWN" {
				result.ObservedCurrentVerdict = result.Verdict
				result.Verdict, result.CurrentStatus = "UNKNOWN", "missing-historical-subtest"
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
      --current new.jsonl --current-evidence runner-records.json \
      --current-revision COMMIT --current-tree TREE --current-toolchain go1.27.3

The expected baseline is a separate, independently enumerated JSON array of
rows with baseline_package, baseline_test and baseline_verdict (fail or skip).
Obtain the baseline SHA-256 from the independently retained original
runner capture. It binds the historical subtests as well as the roots.

The map is a JSON array of rows with baseline_package, baseline_test,
current_package and current_test. Name both packages on every row.

For a changed package or test name, pass --replacement-evidence FILE with
--baseline-revision and --current-revision. Each row in the independently
reviewed evidence array names both test identities, both full Git revisions
and an equivalence reference. When the reviewed replacement covers a failed
or skipped subtest absent from the current test, list its full historical
name in replaces_subtests. The comparison map cannot supply this evidence.

Use complete, unbatched stdout from go test -json -count=1. Supply a JSON
array under --current-evidence with stdout_sha256, revision, tree, toolchain,
runner_record, args, go_flags, exit, and selected_tests. Each selected test
names its package and test. Record the effective GOFLAGS, which must be
empty. Pass Go flags before the package arguments. Project these fields
from independently retained runner records and their immutable artifacts.
Raw events without a matching record can identify unresolved observations.
Every credited case needs the selected package start, an untagged package
terminal, and matching named result frames. The output lists each
historical fail or skip root once in terminal line order.
When a required historical child is missing, the row stays UNKNOWN and
names the child. An observed current failure or skip remains visible in
observed_current_verdict.

Exit 0 for a complete inventory in inventory-only mode or all cases passing
in comparison mode. Exit 1 for failures or skips when every case has an
outcome. Exit 2 for any UNKNOWN comparison row or invalid input.
`

func run(args []string, stdout, stderr io.Writer) int {
	var opts options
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
	flags.Func("current-toolchain", "expected Go release version (repeatable)", func(toolchain string) error {
		if !version.IsValid(toolchain) {
			return errors.New("expected a Go release version such as go1.27.3")
		}
		opts.currentToolchains = append(opts.currentToolchains, toolchain)
		return nil
	})
	flags.StringVar(&opts.currentEvidence, "current-evidence", "", "completed uncached Go runner records")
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
	if flags.NArg() != 0 || opts.baseline == "" || opts.expectedBaseline == "" ||
		len(opts.baselineSHA256) != 2*sha256.Size || !validRevision(opts.baselineSHA256) {
		fmt.Fprintln(stderr, "supply --baseline, --baseline-sha256 and --expected-baseline; see --help")
		return 2
	}
	if opts.inventory == (opts.mapPath != "") || opts.inventory == (len(opts.current) != 0) {
		fmt.Fprintln(stderr, "use --current with --map, or use --inventory-only alone")
		return 2
	}
	if opts.replacementEvidence != "" || opts.baselineRevision != "" {
		if opts.inventory || opts.replacementEvidence == "" || !validRevision(opts.baselineRevision) || !validRevision(opts.currentRevision) {
			fmt.Fprintln(stderr, "use --replacement-evidence with both full Git revisions in comparison mode")
			return 2
		}
	}
	if opts.currentEvidence != "" && (opts.inventory || !validRevision(opts.currentRevision) ||
		!validRevision(opts.currentTree) || len(opts.currentToolchains) == 0) {
		fmt.Fprintln(stderr, "use --current-evidence with the current Git revision, tree and Go toolchain in comparison mode")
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
