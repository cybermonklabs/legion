// receipts compares historical Go test failures and skips with current named test events.
package main

import (
	"bufio"
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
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
	}
	return ""
}

type packageRun struct {
	file                               string
	firstLine                          int
	started, failedBuild, namedFailure bool
	startTime, endTime, terminal       string
	tests                              map[string]*observation
}

func (r *packageRun) complete() bool {
	return r.started && r.terminal != "" && !r.failedBuild
}

func (r *packageRun) record(e testEvent, line int) {
	if e.name == "" {
		if terminal(e.action) {
			r.terminal, r.endTime, r.failedBuild = e.action, e.time, e.failedBuild
		}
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
	case terminal(e.action) || e.action == "bench":
		r.namedFailure = r.namedFailure || e.action == "fail" && o.start != 0
		o.ambiguous = o.ambiguous || o.end != 0
		o.end, o.terminal = line, e.action
	}
}

func terminal(action string) bool {
	return action == "pass" || action == "fail" || action == "skip"
}

func sameReceipt(baseline, current *packageRun) bool {
	if baseline.startTime == "" || baseline.endTime == "" || baseline.startTime != current.startTime ||
		baseline.endTime != current.endTime || baseline.terminal != current.terminal {
		return false
	}
	ends := 0
	for name, seen := range current.tests {
		if seen.end == 0 {
			continue
		}
		original := baseline.tests[name]
		if original == nil || original.terminal != seen.terminal {
			return false
		}
		ends++
	}
	return ends == len(baseline.tests)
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
	action, time string
	failedBuild  bool
}

func readEvent(raw []byte) (testEvent, error) {
	fields, err := readObject(raw)
	if err != nil {
		return testEvent{}, err
	}
	invalid := errors.New("expected a valid unbatched Go test event")
	action, _ := fields["Action"].(string)
	_, hasOutput := fields["Output"].(string)
	if action == "build-output" && hasOutput {
		return testEvent{action: action}, nil
	}
	if action == "build-fail" {
		return testEvent{}, errors.New("Go reported a build failure")
	}
	pkg, _ := fields["Package"].(string)
	name, _ := fields["Test"].(string)
	time, hasTime := fields["Time"].(string)
	_, hasTestField := fields["Test"]
	_, hasTimeField := fields["Time"]
	if !validName(pkg) || hasTestField && !validName(name) || hasTimeField && !hasTime {
		return testEvent{}, invalid
	}
	switch action {
	case "start":
		if hasTestField {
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
	return testEvent{testID: testID{pkg, name}, action: action, time: time, failedBuild: failedBuild}, nil
}

type log struct {
	packages map[string][]*packageRun
	digest   [sha256.Size]byte
}

func readLog(path string) (log, error) {
	f, err := os.Open(path)
	if err != nil {
		return log{}, err
	}
	defer f.Close()
	hash := sha256.New()
	r := bufio.NewReader(io.TeeReader(f, hash))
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
		runs := result.packages[e.pkg]
		if e.action == "start" || len(runs) == 0 || runs[len(runs)-1].terminal != "" {
			run := &packageRun{file: path, firstLine: line, started: e.action == "start", tests: make(map[string]*observation)}
			if run.started {
				run.startTime = e.time
			}
			runs = append(runs, run)
			result.packages[e.pkg] = runs
		}
		runs[len(runs)-1].record(e, line)
	}
	if len(result.packages) == 0 {
		return log{}, fmt.Errorf("%s: no Go test package events", path)
	}
	copy(result.digest[:], hash.Sum(nil))
	return result, nil
}

type baselineCase struct {
	testID
	line    int
	verdict string
}

func baselineCases(historical log, expectedFail, expectedSkip int) ([]baselineCase, error) {
	seen := make(map[testID]bool)
	var selected []baselineCase
	count := make(map[string]int)
	for pkg, runs := range historical.packages {
		for _, r := range runs {
			if !r.complete() {
				return nil, fmt.Errorf("%s:%d: baseline package %s requires start and package terminal events from a built test", r.file, r.firstLine, pkg)
			}
			for name, o := range r.tests {
				id := testID{pkg, name}
				problem := o.problem()
				if seen[id] {
					problem = "duplicate observation"
				}
				if problem != "" {
					return nil, fmt.Errorf("%s:%d: baseline %s %s: %s", r.file, r.firstLine, pkg, name, problem)
				}
				seen[id] = true
				if !strings.Contains(name, "/") && (o.terminal == "fail" || o.terminal == "skip") {
					selected = append(selected, baselineCase{id, o.end, o.terminal})
					count[o.terminal]++
				}
			}
		}
	}
	if count["fail"] != expectedFail || count["skip"] != expectedSkip {
		return nil, fmt.Errorf("baseline: expected %d fail and %d skip roots, found %d fail and %d skip", expectedFail, expectedSkip, count["fail"], count["skip"])
	}
	if len(selected) == 0 {
		return nil, errors.New("baseline: expected a nonzero fail and skip population")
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

func readReplacementEvidence(path, mapPath, baselineRevision, currentRevision string) (map[testPair]string, error) {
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
	approved := make(map[testPair]string)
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
		approved[pair] = ref
	}
	return approved, nil
}

func currentLogs(paths []string, baseline log) (map[string][]*packageRun, error) {
	current := make(map[string][]*packageRun)
	for _, path := range paths {
		loaded, err := readLog(path)
		if err != nil {
			return nil, err
		}
		if loaded.digest == baseline.digest {
			return nil, fmt.Errorf("%s: current log has the same content as the baseline", path)
		}
		for pkg, runs := range loaded.packages {
			for _, r := range runs {
				for _, original := range baseline.packages[pkg] {
					if sameReceipt(original, r) {
						return nil, fmt.Errorf("%s:%d: current log includes the baseline package receipt for %s", path, r.firstLine, pkg)
					}
				}
			}
			current[pkg] = append(current[pkg], runs...)
		}
	}
	return current, nil
}

func currentOutcome(packages map[string][]*packageRun, target testID) (verdict, status string, files []string) {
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
			return "UNKNOWN", "incomplete-package", files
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
			return "UNKNOWN", "wrong-package", slices.Compact(files)
		}
		return "UNKNOWN", "missing-observation", files
	}
	if len(found) != 1 {
		return "UNKNOWN", "ambiguous-observation", files
	}
	return packageOutcome(found[0], target.name, incomplete, files)
}

func packageOutcome(r *packageRun, name string, incomplete bool, files []string) (verdict, status string, logFiles []string) {
	exact := r.tests[name]
	if exact == nil {
		return "UNKNOWN", "missing-start", files
	}
	if problem := exact.problem(); problem != "" {
		return "UNKNOWN", problem, files
	}
	switch {
	case exact.terminal == "fail":
		return "FAIL", "failed", files
	case exact.terminal == "skip":
		return "SKIP", "skipped", files
	case incomplete:
		return "UNKNOWN", "incomplete-package", files
	case r.terminal == "skip":
		return "UNKNOWN", "inconsistent-package", files
	}
	var failed, skipped bool
	prefix := name + "/"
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
			return "UNKNOWN", "descendant-" + problem, files
		}
		if o.start <= exact.start || o.end >= exact.end {
			return "UNKNOWN", "descendant-outside-test", files
		}
		failed = failed || o.terminal == "fail"
		skipped = skipped || o.terminal == "skip"
	}
	if failed {
		return "FAIL", "descendant-failed", files
	}
	if skipped {
		return "SKIP", "descendant-skipped", files
	}
	if r.terminal == "fail" && !r.namedFailure {
		return "UNKNOWN", "unexplained-package-failure", files
	}
	return "PASS", "passed", files
}

type row struct {
	BaselineFile    string   `json:"baseline_file"`
	BaselinePackage string   `json:"baseline_package"`
	BaselineTest    string   `json:"baseline_test"`
	BaselineLine    int      `json:"baseline_line"`
	BaselineVerdict string   `json:"baseline_verdict"`
	CurrentPackage  *string  `json:"current_package"`
	CurrentTest     *string  `json:"current_test"`
	CurrentFiles    []string `json:"current_files"`
	CurrentStatus   string   `json:"current_status"`
	Verdict         string   `json:"verdict"`
	Equivalence     string   `json:"equivalence,omitempty"`
}

type options struct {
	baseline, mapPath          string
	replacementEvidence        string
	baselineRevision           string
	currentRevision            string
	expectedFail, expectedSkip int
	inventory                  bool
	current                    []string
}

func compare(opts options, out io.Writer) (int, error) {
	history, err := readLog(opts.baseline)
	if err != nil {
		return 2, err
	}
	baseline, err := baselineCases(history, opts.expectedFail, opts.expectedSkip)
	if err != nil {
		return 2, err
	}
	var mapped map[testID]testID
	var approved map[testPair]string
	var ambiguous map[testID]bool
	var current map[string][]*packageRun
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
		current, err = currentLogs(opts.current, history)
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
		if exists {
			result.CurrentPackage, result.CurrentTest = &target.pkg, &target.name
			if target.name != c.name {
				result.Equivalence = approved[testPair{c.testID, target}]
			}
		}
		switch {
		case opts.inventory:
			result.CurrentStatus = "inventory-only"
		case !exists:
			result.CurrentStatus = "absent-mapping"
		case ambiguous[target]:
			result.CurrentStatus = "ambiguous-mapping"
		case target.name != c.name && result.Equivalence == "":
			result.CurrentStatus = "unsupported-replacement"
		default:
			result.Verdict, result.CurrentStatus, result.CurrentFiles = currentOutcome(current, target)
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
	return code, nil
}

const help = `Compare named historical Go test failures and skips with current Go test events.

  receipts --baseline old.jsonl --expected-fail 178 --expected-skip 29 --inventory-only
  receipts --baseline old.jsonl --expected-fail 178 --expected-skip 29 \
      --map reviewed.json --current new.jsonl --current more.jsonl

The map is a JSON array of rows with baseline_package, baseline_test,
current_package and current_test. Name both packages on every row.

For a changed test name, pass --replacement-evidence FILE with
--baseline-revision and --current-revision. The separate, independently
reviewed evidence file is a JSON array. Each row names both test identities,
baseline_revision, current_revision and an equivalence reference. The pair
and both full Git revisions must match. The comparison map cannot supply
this evidence.

Use complete, unbatched stdout from go test -json -count=1. The command
writes one JSON object per historical fail or skip root in terminal line
order. Use independent run records to identify the source of each log.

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
	flags.IntVar(&opts.expectedFail, "expected-fail", -1, "independently counted failing roots")
	flags.IntVar(&opts.expectedSkip, "expected-skip", -1, "independently counted skipped roots")
	flags.BoolVar(&opts.inventory, "inventory-only", false, "list the historical cases without current evidence")
	flags.StringVar(&opts.mapPath, "map", "", "per-case comparison mapping JSON file")
	flags.StringVar(&opts.replacementEvidence, "replacement-evidence", "", "independently reviewed replacement evidence JSON file")
	flags.StringVar(&opts.baselineRevision, "baseline-revision", "", "full Git revision of the historical log")
	flags.StringVar(&opts.currentRevision, "current-revision", "", "full Git revision of the current logs")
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
	if flags.NArg() != 0 || opts.baseline == "" || opts.expectedFail < 0 || opts.expectedSkip < 0 {
		fmt.Fprintln(stderr, "supply --baseline, --expected-fail and --expected-skip with nonnegative counts; see --help")
		return 2
	}
	if opts.inventory == (opts.mapPath != "") || opts.inventory == (len(opts.current) != 0) {
		fmt.Fprintln(stderr, "use --current with --map, or use --inventory-only alone")
		return 2
	}
	if opts.replacementEvidence != "" || opts.baselineRevision != "" || opts.currentRevision != "" {
		if opts.inventory || opts.replacementEvidence == "" || !validRevision(opts.baselineRevision) || !validRevision(opts.currentRevision) {
			fmt.Fprintln(stderr, "use --replacement-evidence with both full Git revisions in comparison mode")
			return 2
		}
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
