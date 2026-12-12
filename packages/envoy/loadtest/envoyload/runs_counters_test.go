package envoyload

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// countersEntry is what COUNTERS.md's checks table says of one run file of side B: its check, the
// text of its entry, and the backticked tokens after the file's own (its patches, knobs, variant,
// events, faults, build tags and settings).
type countersEntry struct {
	check  string
	text   string
	tokens []string
}

// countersExpectation is one row of COUNTERS.md's control table that names a run file: the leaf
// clauses the run must fail and their expanded set, or must_pass.
type countersExpectation struct {
	leaves   []string
	expanded []string
	mustPass bool
}

// pendingRefusals are the refusals of ValidateRunFile that name an interface a run file of side B
// needs and this head lacks, each with what the run waits for. A run file refused for these alone
// is checked in every other way, its run rules among them, and then skipped, naming each; any
// other refusal fails it.
var pendingRefusals = []struct{ refusal, waitsFor string }{
	{`observer "counters" is not registered`, "side B's counters observer, registered through RegisterObserverImpl"},
	{`variant "` + VariantUnrelayedPlant + `" is not normal`, "side A's run.go accepting clauses.go's variant " + VariantUnrelayedPlant},
	{`program "` + scrapeProbe + `" is not one the driver starts`, "side A's driver starting the program " + scrapeProbe},
}

// runFileRefusals is each refusal of ValidateRunFile's error.
func runFileRefusals(err error) []string {
	if err == nil {
		return nil
	}
	if joined, ok := errors.Unwrap(err).(interface{ Unwrap() []error }); ok {
		var out []string
		for _, e := range joined.Unwrap() {
			out = append(out, e.Error())
		}
		return out
	}
	return []string{err.Error()}
}

// sideBChecks is each check of the manifest that holds a clause of side B's, and the production
// check of this branch, which side B judges.
func sideBChecks() []string {
	checks := []string{productionCheck}
	for _, m := range AllCheckManifests() {
		if m.Check != productionCheck && slices.ContainsFunc(m.Clauses, func(c ManifestClause) bool { return c.Side == SideB }) {
			checks = append(checks, m.Check)
		}
	}
	return checks
}

// countersKnobs are the knobs a run file's entry may name: side A's and side B's.
func countersKnobs() []string {
	return append(slices.Collect(maps.Keys(sideAKnobs)), censusCaseKnob, gaugeCaseKnob, probeStopsKnob)
}

// readCountersTables is what COUNTERS.md's checks tables say of side B's run files: each entry of
// its checks table by file, the checks the table has a row of, each control row's expectation by
// file, and the capture runs.
func readCountersTables(t *testing.T) (entries map[string]*countersEntry, rows []string, expectations map[string]countersExpectation, captures []string) {
	t.Helper()
	entries, expectations = map[string]*countersEntry{}, map[string]countersExpectation{}
	tables := readChecksTables(t, "COUNTERS.md")
	for _, table := range tables {
		if table.header[0] == "Capture run" {
			for _, row := range table.rows {
				captures = append(captures, cellTokens(row[0])...)
			}
		}
	}
	for _, table := range tables {
		switch {
		case len(table.header) == 4 && table.header[0] == "Check":
			for _, row := range table.rows {
				check := strings.Trim(strings.Fields(row[0])[0], "`")
				rows = append(rows, check)
				for _, cell := range row[1:3] {
					for entry := range strings.SplitSeq(cell, ";") {
						toks := cellTokens(entry)
						if len(toks) == 0 || !strings.HasPrefix(toks[0], "runs/") || slices.Contains(captures, toks[0]) {
							continue
						}
						if entries[toks[0]] != nil {
							t.Errorf("COUNTERS.md names %s in two entries", toks[0])
						}
						entries[toks[0]] = &countersEntry{check: check, text: entry, tokens: toks[1:]}
					}
				}
			}
		case strings.HasPrefix(table.header[0], "Control run"):
			for _, row := range table.rows {
				toks := cellTokens(row[0])
				if len(toks) == 0 || !strings.HasPrefix(toks[0], "runs/") {
					continue
				}
				e := countersExpectation{expanded: clauseIDsIn(row[2]), mustPass: strings.Contains(row[1], "must_pass")}
				if !e.mustPass {
					e.leaves = clauseIDsIn(row[1])
				}
				if _, twice := expectations[toks[0]]; twice {
					t.Errorf("COUNTERS.md's control table has two rows of %s: each entry of a source list is a run file of its own", toks[0])
				}
				expectations[toks[0]] = e
			}
		}
	}
	return entries, rows, expectations, captures
}

// checkCountersEntry checks a run file against its entry: its check and observers, the controls it
// applies, its knobs, variant, events and faults, build tags and commits, and its expected failures
// or must_pass, against COUNTERS.md's control table and the judge's clause manifest. A control is a
// patch of the harness or of a build, or a patch or input a knob of the run names, which the run
// rule of that knob's executor checks; knobs COUNTERS.md does not name belong to that rule too.
func checkCountersEntry(t *testing.T, file string, rf *RunFile, e *countersEntry, exp countersExpectation, hasExp bool) (override []string) {
	t.Helper()
	sideA := strings.Contains(e.text, "side A's file")
	var harnessPatches, otherControls []string
	knobs := map[string]string{}
	makers := RegisteredEventMakers()
	for _, tok := range e.tokens {
		name, value, pair := strings.Cut(tok, ": ")
		switch {
		case strings.HasPrefix(tok, "-observers "):
			override = strings.Split(strings.TrimPrefix(tok, "-observers "), ",")
		case strings.HasPrefix(tok, "controls/") && (strings.HasSuffix(tok, ".patch") || strings.HasSuffix(tok, ".json")):
			if strings.Contains(e.text, "on the harness") {
				harnessPatches = append(harnessPatches, tok)
			} else {
				otherControls = append(otherControls, tok)
			}
		case slices.Contains(countersKnobs(), name):
			knobs[name] = value
		case pair && name == "variant":
			if rf.Variant != value {
				t.Errorf("variant %q, want %q", rf.Variant, value)
			}
		case pair && name == "before_counters":
			for _, b := range rf.Builds {
				if fmt.Sprint(b.BeforeCounters) != value {
					t.Errorf("build %s has before_counters: %v, want %s", b.Program, b.BeforeCounters, value)
				}
			}
		case pair && name == "commit":
			if !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Commit == value }) {
				t.Errorf("no build is built from commit %s", value)
			}
		case pair && name == "executor":
			if rf.Executor != value {
				t.Errorf("executor %q, want %q", rf.Executor, value)
			}
		case pair:
			if !runHasParam(rf, name, value) {
				t.Errorf("no event or fault has %s", tok)
			}
		case tok == "must_pass":
			if !rf.MustPass {
				t.Error("the entry says must_pass, the run file does not")
			}
		case tok == observationBuildTag || tok == faultBuildTag:
			if !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return slices.Contains(b.Tags, tok) }) {
				t.Errorf("no build has the tag %s", tok)
			}
		case makers[tok] != "":
			if !slices.Contains(runEventNames(rf), tok) {
				t.Errorf("no phase names %s", tok)
			}
		}
	}

	if !sideA {
		if !slices.Contains(rf.Checks, e.check) {
			t.Errorf("checks %v, want %s, the check whose row names the file", rf.Checks, e.check)
		}
		if (rf.Executor == "" || rf.Executor == ExecutorLoad) && !slices.Contains(rf.Observers, "counters") {
			t.Errorf("observers %v: a load run of side B selects the counters observer itself", rf.Observers)
		}
		var named []string
		for name := range rf.Knobs {
			if slices.Contains(countersKnobs(), name) {
				named = append(named, name)
			}
		}
		if got, want := slices.Sorted(slices.Values(named)), slices.Sorted(maps.Keys(knobs)); !slices.Equal(got, want) {
			t.Errorf("knobs %v, want those its entry names: %v", got, want)
		}
		for name, value := range knobs {
			if got, ok := rf.Knobs[name]; ok && value != "" && fmt.Sprint(got) != value {
				t.Errorf("knobs.%s is %v, want %s", name, got, value)
			}
		}
		if got, want := slices.Sorted(slices.Values(rf.Harness.Controls)), slices.Sorted(slices.Values(harnessPatches)); !slices.Equal(got, want) {
			t.Errorf("harness.controls %v, want %v", got, want)
		}
		var applied []string
		for _, b := range rf.Builds {
			for _, p := range b.Controls {
				if !slices.Contains(applied, p) {
					applied = append(applied, p)
				}
			}
		}
		for _, v := range rf.Knobs {
			if p, ok := v.(string); ok && strings.HasPrefix(p, "controls/") && !slices.Contains(applied, p) {
				applied = append(applied, p)
			}
		}
		if got, want := slices.Sorted(slices.Values(applied)), slices.Sorted(slices.Values(otherControls)); !slices.Equal(got, want) {
			t.Errorf("the controls of its builds and knobs %v, want %v", got, want)
		}
	} else if override == nil {
		t.Error("the entry of a side A file names no -observers override to rerun it with")
	}

	// The expected failures: COUNTERS.md's expanded set, through the manifest's aggregates, each a
	// clause of side B's that the run's variant requires and a judge of side B's gives.
	m, ok := CheckClauseManifest(e.check)
	switch {
	case !ok && e.check == productionCheck:
		// The production check is judged once clauses.go lists it (judge_counters.go).
	case !ok:
		t.Errorf("check %s is not in the clause manifest", e.check)
	case hasExp && !exp.mustPass:
		expanded, err := ExpandExpectedFailures(e.check, exp.leaves)
		if err != nil || !slices.Equal(expanded, exp.expanded) {
			t.Errorf("%v expand to %v (%v), COUNTERS.md says %v", exp.leaves, expanded, err, exp.expanded)
		}
		required, err := m.RequiredClauses(rf.Variant)
		if err != nil {
			t.Error(err)
		}
		for _, id := range exp.expanded {
			if c, _ := m.Clause(id); c.Side != SideB || !slices.Contains(required, id) {
				t.Errorf("%s is no clause of side B's that a run of %s of the variant %q requires", id, e.check, rf.Variant)
			}
		}
		if !slices.ContainsFunc(defaultJudges.contributors(e.check), func(c checkContributor) bool { return c.owner == SideB }) {
			t.Errorf("no judge of side B's clauses of %s is registered: the run's verdicts would be missing", e.check)
		}
		if !sideA && (!slices.Equal(rf.ExpectFail, exp.expanded) || rf.MustPass) {
			t.Errorf("expect_fail %v, must_pass %v; COUNTERS.md's control table says %v", rf.ExpectFail, rf.MustPass, exp.expanded)
		}
	case hasExp:
		if !rf.MustPass || len(rf.ExpectFail) > 0 || len(exp.expanded) > 0 {
			t.Errorf("must_pass %v, expect_fail %v; COUNTERS.md's control table says must_pass, none expanded (%v)", rf.MustPass, rf.ExpectFail, exp.expanded)
		}
	case strings.HasPrefix(file, "runs/controls/"):
		t.Error("the control has no row in COUNTERS.md's control table: its expected verdict is missing")
	case !sideA && (len(rf.ExpectFail) > 0 || rf.MustPass):
		t.Errorf("an ordinary run expects %v, must_pass %v: only a control expects", rf.ExpectFail, rf.MustPass)
	}
	return override
}

// Every check of side B has the run files and controls COUNTERS.md's checks tables name: each
// exists, parses with the real run parser, meets every rule of ValidateRunFile but those that wait
// for an interface this head lacks, and every registered run rule; it applies the patches, knobs,
// variant, events and faults its entry names; and its expect_fail is COUNTERS.md's expanded set, a
// set of side B's clauses the judge's manifest requires, or it must pass. Every committed run file
// of a check of side B has its entry, and every control its row in the control table.
func TestEveryCountersCheckHasItsRunFilesAndControls(t *testing.T) {
	t.Parallel()
	entries, rows, expectations, captures := readCountersTables(t)
	checks := sideBChecks()
	for _, check := range checks {
		if !slices.Contains(rows, check) || !slices.ContainsFunc(slices.Collect(maps.Values(entries)), func(e *countersEntry) bool { return e.check == check }) {
			t.Errorf("COUNTERS.md's checks table names no run file of %s", check)
		}
	}
	for file := range expectations {
		if entries[file] == nil {
			t.Errorf("the control table names %s, which no entry of the checks table names", file)
		}
	}
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if entries[file] != nil || slices.Contains(captures, file) {
				continue
			}
			if rf := readCommittedRun(t, file); slices.ContainsFunc(rf.Checks, func(c string) bool { return slices.Contains(checks, c) }) {
				t.Errorf("%s is a committed run of side B that COUNTERS.md's checks table does not name", file)
			}
		}
	}

	for _, file := range slices.Sorted(maps.Keys(entries)) {
		e := entries[file]
		exp, hasExp := expectations[file]
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatalf("the run file of %s that COUNTERS.md names: %v", e.check, err)
			}
			rf, err := ParseRunFile(data)
			if err != nil {
				t.Fatal(err)
			}
			override := checkCountersEntry(t, file, rf, e, exp, hasExp)

			// The run as the render plans it: each build's head commit made the harness commit
			// and each baseline commit a fixed full commit, with the entry's -observers override.
			staged, err := resolveBuildCommits(data, testHarnessCommit, func(string) (string, error) { return strings.Repeat("b", 40), nil })
			if err != nil {
				t.Fatal(err)
			}
			planned, err := ParseRunFile(staged)
			if err != nil {
				t.Fatal(err)
			}
			planned.Harness.Commit = testHarnessCommit

			// Each registered run rule, applied as ValidateRunFile applies it, also where side A's
			// own checks refuse the run first.
			run := planned.withDefaults()
			if override != nil {
				run.Observers = override
			}
			for _, r := range registeredRunRules() {
				if r.applies(&run) {
					if err := r.validate(&run); err != nil {
						t.Errorf("run rule %s: %v", r.name, err)
					}
				}
			}

			var waits []string
			_, err = planJob(staged, testHarnessCommit, override)
			for _, refusal := range runFileRefusals(err) {
				i := slices.IndexFunc(pendingRefusals, func(p struct{ refusal, waitsFor string }) bool { return strings.Contains(refusal, p.refusal) })
				switch {
				case i < 0:
					t.Errorf("the run is refused: %s", refusal)
				case !slices.Contains(waits, pendingRefusals[i].waitsFor):
					waits = append(waits, pendingRefusals[i].waitsFor)
				}
			}
			if len(waits) > 0 {
				t.Skipf("checked; the render refuses it until it has %s", strings.Join(waits, "; and "))
			}
		})
	}
}
