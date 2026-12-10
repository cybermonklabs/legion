package envoyload

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

var (
	// checksTokenPattern is one backticked token of a checks table's cell.
	checksTokenPattern = regexp.MustCompile("`([^`]+)`")
	// checksFilePattern is a committed file of this package that a checks table names.
	checksFilePattern = regexp.MustCompile(`^(runs/[-a-z0-9/]+\.yaml|controls/[-a-z0-9]+\.patch|testdata/[-a-z0-9]+\.(json|yaml))$`)
	// checksClausePattern is a clause id of the manifest.
	checksClausePattern = regexp.MustCompile(`^[a-z0-9-]+\.[a-z0-9-]+$`)
)

// unknownEventControl is the control whose event the catalogues lack: the render refuses it.
const unknownEventControl = "runs/controls/h-v-drive-events-unknown.yaml"

// checksTable is one table between the checks markers of a file: its header's cells and each
// row's cells.
type checksTable struct {
	header []string
	rows   [][]string
}

// readChecksTables is each table between file's checks markers.
func readChecksTables(t *testing.T, file string) []checksTable {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	text := string(data)
	begin, end := strings.Index(text, "<!-- envoyload:checks:begin -->"), strings.Index(text, "<!-- envoyload:checks:end -->")
	if begin < 0 || end < begin {
		t.Fatalf("%s has no checks between its two markers", file)
	}
	var tables []checksTable
	inTable := false
	for line := range strings.Lines(text[begin:end]) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "|") {
			inTable = false
			continue
		}
		cells := strings.Split(strings.Trim(line, "|"), "|")
		for i := range cells {
			cells[i] = strings.TrimSpace(cells[i])
		}
		switch {
		case !inTable:
			tables = append(tables, checksTable{header: cells})
			inTable = true
		case strings.HasPrefix(cells[0], "---"):
		default:
			last := &tables[len(tables)-1]
			last.rows = append(last.rows, cells)
		}
	}
	return tables
}

// cellTokens is each backticked token of a cell, in order.
func cellTokens(cell string) []string {
	var out []string
	for _, m := range checksTokenPattern.FindAllStringSubmatch(cell, -1) {
		out = append(out, m[1])
	}
	return out
}

// runEntry is what README's checks tables say of one run file: its check, the other tokens of its
// entry (its harness and build patches, knobs, events, faults, commits and settings), and its
// expected failure.
type runEntry struct {
	check      string
	tokens     []string
	expectFail []string
	mustPass   bool
}

// planCommittedRun is a committed run file as the render plans it: each build's head commit made
// testHarnessCommit and each baseline commit a fixed full commit.
func planCommittedRun(data []byte) (*EffectiveRun, error) {
	staged, err := resolveBuildCommits(data, testHarnessCommit, func(string) (string, error) { return strings.Repeat("b", 40), nil })
	if err != nil {
		return nil, err
	}
	return planJob(staged, testHarnessCommit, nil)
}

// runEventNames is each event and fault a run file's phases name.
func runEventNames(rf *RunFile) []string {
	var names []string
	for _, p := range rf.Phases {
		for _, e := range p.Events {
			names = append(names, e.Event)
		}
		if p.Fault != nil {
			names = append(names, p.Fault.Fault)
		}
	}
	return names
}

// runHasParam is whether an event or the fault of a run file's phases has param name with value.
func runHasParam(rf *RunFile, name, value string) bool {
	for _, p := range rf.Phases {
		params := make([]map[string]any, 0, len(p.Events)+1)
		for _, e := range p.Events {
			params = append(params, e.Params)
		}
		if p.Fault != nil {
			params = append(params, p.Fault.Params)
		}
		for _, m := range params {
			if v, ok := m[name]; ok && fmt.Sprint(v) == value {
				return true
			}
		}
	}
	return false
}

// checkRunEntry checks a run file against its entry of the checks tables: its check, harness
// patches, build patches, knobs, variant, events and faults, commits, steps, expected failure and
// must_pass. A patch token is a build's control where a build of the run file names it, and a
// harness control otherwise.
func checkRunEntry(t *testing.T, rf *RunFile, e *runEntry) {
	t.Helper()
	if !slices.Contains(rf.Checks, e.check) {
		t.Errorf("checks %v, want %s, the check whose row names the file", rf.Checks, e.check)
	}
	const anyValue = "\x00"
	makers := RegisteredEventMakers()
	var patches, buildPatches []string
	knobs := map[string]string{}
	for _, tok := range e.tokens {
		if name, value, ok := strings.Cut(tok, ": "); ok {
			switch _, knob := sideAKnobs[name]; {
			case knob:
				knobs[name] = value
			case name == "variant":
				if rf.Variant != value {
					t.Errorf("variant %q, want %q", rf.Variant, value)
				}
			case name == "before_counters":
				for _, b := range rf.Builds {
					if fmt.Sprint(b.BeforeCounters) != value {
						t.Errorf("build %s has before_counters: %v, want %s", b.Program, b.BeforeCounters, value)
					}
				}
			default:
				if !runHasParam(rf, name, value) {
					t.Errorf("no event or fault has %s", tok)
				}
			}
			continue
		}
		_, knob := sideAKnobs[tok]
		_, maker := makers[tok]
		switch {
		case strings.HasPrefix(tok, "controls/"):
			if slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return slices.Contains(b.Controls, tok) }) {
				buildPatches = append(buildPatches, tok)
			} else {
				patches = append(patches, tok)
			}
		case knob:
			knobs[tok] = anyValue
		case maker:
			if !slices.Contains(runEventNames(rf), tok) {
				t.Errorf("no phase names %s", tok)
			}
		case commitPattern.MatchString(tok):
			if !slices.ContainsFunc(rf.Builds, func(b RunBuild) bool { return b.Commit == tok }) {
				t.Errorf("no build is built from %s", tok)
			}
		case strings.HasPrefix(tok, "["):
			var steps []float64
			if err := yaml.Unmarshal([]byte(tok), &steps); err != nil {
				t.Errorf("the entry's steps %s: %v", tok, err)
			}
			for _, p := range rf.Phases {
				if !slices.Equal(p.Steps, steps) {
					t.Errorf("phase %s has steps %v, want %v", p.Name, p.Steps, steps)
				}
			}
		}
	}
	if !slices.Equal(rf.Harness.Controls, patches) {
		t.Errorf("harness.controls %v, want %v", rf.Harness.Controls, patches)
	}
	var built []string
	for _, b := range rf.Builds {
		built = append(built, b.Controls...)
	}
	if got, want := slices.Sorted(slices.Values(built)), slices.Sorted(slices.Values(buildPatches)); !slices.Equal(got, want) {
		t.Errorf("the builds' controls %v, want %v", got, want)
	}
	if got, want := slices.Sorted(maps.Keys(rf.Knobs)), slices.Sorted(maps.Keys(knobs)); !slices.Equal(got, want) {
		t.Errorf("knobs %v, want %v", got, want)
	}
	for name, value := range knobs {
		if got, ok := rf.Knobs[name]; ok && value != anyValue && fmt.Sprint(got) != value {
			t.Errorf("knobs.%s is %v, want %s", name, got, value)
		}
	}
	if got, want := slices.Sorted(slices.Values(rf.ExpectFail)), slices.Sorted(slices.Values(e.expectFail)); !slices.Equal(got, want) {
		t.Errorf("expect_fail %v, want %v", got, want)
	}
	if rf.MustPass != e.mustPass {
		t.Errorf("must_pass %v, want %v", rf.MustPass, e.mustPass)
	}
	// expect_fail holds the exact set each leaf expands to through the manifest's aggregates.
	claimed := 0
	for _, check := range rf.Checks {
		m, ok := CheckClauseManifest(check)
		if !ok {
			t.Errorf("check %s is not in the clause manifest", check)
			continue
		}
		var ids []string
		for _, id := range rf.ExpectFail {
			if _, ok := m.Clause(id); ok {
				ids = append(ids, id)
			}
		}
		claimed += len(ids)
		expanded, err := ExpandExpectedFailures(check, ids)
		if err != nil || !slices.Equal(slices.Sorted(slices.Values(expanded)), slices.Sorted(slices.Values(ids))) {
			t.Errorf("expect_fail's clauses of %s are %v; they expand to %v (%v)", check, ids, expanded, err)
		}
	}
	if claimed != len(rf.ExpectFail) {
		t.Errorf("expect_fail %v names a clause of no check of the run %v", rf.ExpectFail, rf.Checks)
	}
}

// sameScheduleIssues names each way the audit run's schedule differs from the memory run's (H17):
// the seed, builds, programs, sessions, and each phase's profile version, steps, ramp and step
// duration.
func sameScheduleIssues(memory, audit *RunFile) []string {
	var issues []string
	differ := func(what string, m, a any) {
		if !reflect.DeepEqual(m, a) {
			issues = append(issues, fmt.Sprintf("%s: %v in the memory run, %v in the audit run", what, m, a))
		}
	}
	differ("seed", memory.Seed, audit.Seed)
	differ("builds", memory.Builds, audit.Builds)
	differ("programs", memory.Programs, audit.Programs)
	differ("session_assignment", memory.Sessions, audit.Sessions)
	if len(memory.Phases) != len(audit.Phases) {
		return append(issues, fmt.Sprintf("%d phases in the memory run, %d in the audit run", len(memory.Phases), len(audit.Phases)))
	}
	for i, m := range memory.Phases {
		a, where := audit.Phases[i], fmt.Sprintf("phases[%d]", i)
		differ(where+" profile", m.Profile, a.Profile)
		differ(where+" steps", m.Steps, a.Steps)
		differ(where+" ramp", m.Ramp, a.Ramp)
		differ(where+" step_duration", m.StepDuration, a.StepDuration)
	}
	return issues
}

// readCommittedRun parses a committed run file.
func readCommittedRun(t *testing.T, file string) *RunFile {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	rf, err := ParseRunFile(data)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return rf
}

func TestEveryCheckHasItsRunFilesAndControls(t *testing.T) {
	t.Parallel()
	entries := map[string]*runEntry{}
	listed := map[string][]string{} // "Side A/<check>" or "Side B/<check>" → required clause ids
	var named, sideBNamed []string
	var expectations [][]string
	tableFiles := []string{"README.md"}
	switch _, err := os.Stat("COUNTERS.md"); {
	case err == nil:
		tableFiles = append(tableFiles, "COUNTERS.md")
	case !errors.Is(err, fs.ErrNotExist):
		t.Fatal(err)
	}
	for _, file := range tableFiles {
		for _, table := range readChecksTables(t, file) {
			for _, row := range table.rows {
				for _, cell := range row {
					for _, tok := range cellTokens(cell) {
						if checksFilePattern.MatchString(tok) && !slices.Contains(named, tok) {
							named = append(named, tok)
						}
						if file != "README.md" && strings.HasPrefix(tok, "runs/") {
							sideBNamed = append(sideBNamed, tok)
						}
					}
				}
			}
			switch {
			case len(table.header) == 2 && strings.HasSuffix(table.header[1], "required clause ids"):
				side, _, _ := strings.Cut(table.header[1], "'s ")
				for _, row := range table.rows {
					listed[side+"/"+strings.Trim(row[0], "`")] = cellTokens(row[1])
				}
			case file != "README.md":
				// Side B's run files are side B's to check.
			case len(table.header) == 4 && table.header[0] == "Check":
				for _, row := range table.rows {
					check := strings.Trim(strings.Fields(row[0])[0], "`")
					for _, cell := range row[1:3] {
						for entry := range strings.SplitSeq(cell, ";") {
							toks := cellTokens(entry)
							if len(toks) == 0 || !strings.HasPrefix(toks[0], "runs/") {
								continue
							}
							if entries[toks[0]] != nil {
								t.Errorf("README.md names %s in two entries", toks[0])
							}
							entries[toks[0]] = &runEntry{check: check, tokens: toks[1:]}
						}
					}
				}
			case strings.HasPrefix(table.header[0], "Control run"):
				expectations = append(expectations, table.rows...)
			}
		}
	}

	for _, row := range expectations {
		for _, run := range cellTokens(row[0]) {
			if !strings.HasPrefix(run, "runs/") {
				continue
			}
			e := entries[run]
			if e == nil {
				t.Errorf("the expected failures name %s, which no row of the run files and controls names", run)
				continue
			}
			for _, tok := range cellTokens(row[1]) {
				switch {
				case tok == "must_pass":
					e.mustPass = true
				case checksClausePattern.MatchString(tok):
					e.expectFail = append(e.expectFail, tok)
				}
			}
		}
	}

	// Every file a table names is committed, and every committed run file has its entry.
	for _, file := range named {
		if _, err := os.Stat(file); err != nil {
			t.Errorf("the checks tables name %s: %v", file, err)
		}
	}
	for _, pattern := range []string{"runs/*.yaml", "runs/controls/*.yaml"} {
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if entries[file] == nil && !slices.Contains(sideBNamed, file) {
				t.Errorf("%s is committed, and no entry of the checks tables names it", file)
			}
		}
	}
	if !slices.Contains(named, "testdata/api-audit-control-record.json") ||
		!slices.Contains(named, "testdata/api-audit-control-record-last-20-out.json") ||
		!slices.Contains(named, "testdata/api-audit-control-record-timestamps-moved.json") {
		t.Errorf("the checks tables do not name the API audit control record and both its copies: %v", named)
	}

	// The tables' required clause ids are the manifest's: side A's in README, side B's in COUNTERS.md
	// once it exists.
	sides := []string{SideA}
	if len(tableFiles) > 1 {
		sides = append(sides, SideB)
	}
	for _, side := range sides {
		label := "Side " + side
		for _, m := range AllCheckManifests() {
			var want []string
			for _, c := range m.Clauses {
				if c.Side == side {
					want = append(want, c.ID)
				}
			}
			got, ok := listed[label+"/"+m.Check]
			if (ok || len(want) > 0) && !slices.Equal(got, want) {
				t.Errorf("%s's required clause ids of %s are %v, the manifest's %v", label, m.Check, got, want)
			}
		}
	}
	for key := range listed {
		if _, check, _ := strings.Cut(key, "/"); !slices.ContainsFunc(AllCheckManifests(), func(m CheckManifest) bool { return m.Check == check }) {
			t.Errorf("the checks tables list clauses of %s, which the manifest lacks", check)
		}
	}

	for _, file := range slices.Sorted(maps.Keys(entries)) {
		e := entries[file]
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			rf, err := ParseRunFile(data)
			if err != nil {
				t.Fatal(err)
			}
			checkRunEntry(t, rf, e)
			makers := RegisteredEventMakers()
			var unknown []string
			for _, name := range runEventNames(rf) {
				if _, ok := makers[name]; !ok {
					unknown = append(unknown, name)
				}
			}
			_, err = planCommittedRun(data)
			switch {
			case file == unknownEventControl && len(unknown) == 0:
				t.Error("the control names no event the catalogues lack")
			case len(unknown) > 0:
				for _, name := range unknown {
					if err == nil || !strings.Contains(err.Error(), name) {
						t.Errorf("the render planned a run with the unknown event %s: %v, want a refusal naming it", name, err)
					}
				}
			case err != nil:
				t.Errorf("the render refuses the run: %v", err)
			}
		})
	}

	t.Run("the memory and audit runs state the same schedule", func(t *testing.T) {
		t.Parallel()
		memory, audit := readCommittedRun(t, "runs/h-v-memory.yaml"), readCommittedRun(t, "runs/h-v-api-audit.yaml")
		if memory.Audit != nil || audit.Audit == nil {
			t.Errorf("audit in the memory run %v, in the audit run %v: want only the audit run's", memory.Audit, audit.Audit)
		}
		if len(memory.Phases) == 0 || slices.ContainsFunc(memory.Phases, func(p RunPhase) bool { return len(p.Steps) == 0 }) {
			t.Errorf("the memory run's phases %+v are not each a stepped schedule", memory.Phases)
		}
		for _, issue := range sameScheduleIssues(memory, audit) {
			t.Error(issue)
		}
		for name, change := range map[string]func(*RunFile){
			"seed":          func(rf *RunFile) { rf.Seed++ },
			"profile":       func(rf *RunFile) { rf.Phases[0].Profile = "r1-2026-12-14" },
			"step_duration": func(rf *RunFile) { rf.Phases[0].StepDuration = "7m" },
		} {
			changed := *audit
			changed.Phases = slices.Clone(audit.Phases)
			change(&changed)
			if issues := sameScheduleIssues(memory, &changed); len(issues) == 0 {
				t.Errorf("an audit run with another %s passes the same-schedule check", name)
			}
		}
	})

	t.Run("each profile axis has a phase that doubles it alone", func(t *testing.T) {
		t.Parallel()
		for _, file := range []string{"runs/h-v-profiles-axes.yaml", "runs/controls/h-v-profiles-coupled.yaml"} {
			var doubled []string
			for _, p := range readCommittedRun(t, file).Phases {
				if len(p.Axes) != 1 || p.Duration != "20m" {
					t.Errorf("%s: phase %s multiplies %v for %s, want one axis for 20m", file, p.Name, p.Axes, p.Duration)
				}
				for axis, m := range p.Axes {
					if m != 2 {
						t.Errorf("%s: phase %s multiplies %s by %v, not 2", file, p.Name, axis, m)
					}
					doubled = append(doubled, axis)
				}
			}
			if got, want := slices.Sorted(slices.Values(doubled)), slices.Sorted(slices.Values(profileAxisNames[:])); !slices.Equal(got, want) {
				t.Errorf("%s doubles %v, want each axis once: %v", file, got, want)
			}
		}
	})

	t.Run("each drive event runs once", func(t *testing.T) {
		t.Parallel()
		var drives []string
		for name, kind := range RegisteredEventMakers() {
			if kind == "drive" {
				drives = append(drives, name)
			}
		}
		for _, file := range []string{"runs/h-v-drive-events.yaml", "runs/controls/h-v-drive-events-reading-proxy.yaml"} {
			if got, want := slices.Sorted(slices.Values(runEventNames(readCommittedRun(t, file)))), slices.Sorted(slices.Values(drives)); !slices.Equal(got, want) {
				t.Errorf("%s names %v, want each drive once: %v", file, got, want)
			}
		}
	})

	t.Run("the replay names the fixture corpus", func(t *testing.T) {
		t.Parallel()
		rf := readCommittedRun(t, "runs/h-v-replay.yaml")
		github, slack := replayFixtureDirs()
		dir := t.TempDir()
		manifest, err := BuildFixtureCorpus(github, slack, dir, "")
		if err != nil {
			t.Fatal(err)
		}
		raw, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		if rf.Corpus == nil || rf.Corpus.Name != manifest.Name || rf.Corpus.ManifestSHA256 != sha256Hex(raw) {
			t.Errorf("the run names corpus %+v; envoy-corpus builds %s with manifest SHA-256 %s", rf.Corpus, manifest.Name, sha256Hex(raw))
		}
	})
}

// baselineRepo is a git repository of its own, with an identity and none of the machine's git
// configuration.
type baselineRepo struct {
	t   *testing.T
	dir string
}

func newBaselineRepo(t *testing.T) *baselineRepo {
	r := &baselineRepo{t: t, dir: t.TempDir()}
	r.git("init", "--quiet")
	r.git("symbolic-ref", "HEAD", "refs/heads/main")
	return r
}

// git is git's standard output for args in the repository, trimmed.
func (r *baselineRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	cmd.Env = append(gitFixtureEnv(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=harness", "GIT_AUTHOR_EMAIL=harness@example.com",
		"GIT_COMMITTER_NAME=harness", "GIT_COMMITTER_EMAIL=harness@example.com")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.Bytes())
	}
	return strings.TrimSpace(string(out))
}

// commit writes message into each of files and commits them on the current branch.
func (r *baselineRepo) commit(message string, files ...string) string {
	r.t.Helper()
	for _, f := range files {
		path := filepath.Join(r.dir, filepath.FromSlash(f))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(message+"\n"), 0o644); err != nil {
			r.t.Fatal(err)
		}
	}
	r.git("add", "--all")
	r.git("commit", "--quiet", "-m", message)
	return r.git("rev-parse", "HEAD")
}

func TestBaselineBuildIsResolvedBeforeSubmission(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Fatalf("git resolves the baseline: %v", err)
	}
	// main, the delivery change (which adds served-series.txt and a new program, probe) and the
	// stack on it (the counters and the harness, which changes served-series.txt again).
	r := newBaselineRepo(t)
	r.commit("root", "packages/envoy/cmd/listener/main.go", "packages/envoy/cmd/dispatch/main.go")
	forked := r.commit("main before the stack", "packages/envoy/README.md")
	r.git("checkout", "--quiet", "-b", "delivery")
	r.commit("the delivery change", servedSeriesPath, "packages/envoy/cmd/probe/main.go")
	r.git("checkout", "--quiet", "-b", "stack")
	head := r.commit("the counters and the harness", servedSeriesPath, "packages/envoy/loadtest/envoyload/run.go")
	r.git("checkout", "--quiet", "main")
	open := r.commit("main moves on", "packages/envoy/docs/notes.md")
	r.git("merge", "--quiet", "--no-ff", "-m", "merge the delivery change", "delivery")
	deliveryMerged := r.git("rev-parse", "HEAD")
	r.commit("main moves on again", "packages/envoy/docs/more.md")
	r.git("merge", "--quiet", "--no-ff", "-m", "merge the stack", "stack")
	bothMerged := r.git("rev-parse", "HEAD")

	for _, row := range []struct {
		name, main, program, want string
		refused                   []string
	}{
		{name: "before the delivery change merges: the merge-base", main: open, program: "listener", want: forked},
		{name: "after the delivery change merges, the stack open: its merge's first parent", main: deliveryMerged, program: "listener", want: open},
		{name: "after both merges: the delivery change's merge's first parent", main: bothMerged, program: "dispatch", want: open},
		{name: "an absent program", main: deliveryMerged, program: "no-such-binary", refused: []string{"no-such-binary", "absent", open}},
		{name: "a program the delivery change adds", main: bothMerged, program: "probe", refused: []string{"probe", "absent", open}},
		{name: "a path for a program", main: deliveryMerged, program: "../listener", refused: []string{"../listener"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := ResolveBaselineCommit(t.Context(), r.dir, row.main, head, row.program)
			if row.refused != nil {
				if err == nil {
					t.Fatalf("resolved %s to %s, want a refusal", row.program, got)
				}
				for _, word := range row.refused {
					if !strings.Contains(err.Error(), word) {
						t.Errorf("the refusal %q does not name %s", err, word)
					}
				}
				return
			}
			if err != nil || got != row.want {
				t.Errorf("resolved %s to %s (%v), want %s", row.program, got, err, row.want)
			}
		})
	}

	t.Run("the render stages the resolved commits", func(t *testing.T) {
		t.Parallel()
		const old = "commit: 0123456789abcdef0123456789abcdef01234567"
		run := strings.Replace(strings.Replace(jobTestLoadRun, old, "commit: "+BaselineCommit, 1), old, "commit: "+headCommit, 1)
		opts := jobTestOptions(run)
		opts.HarnessCommit = head
		opts.BaselineResolver = func(program string) (string, error) {
			return ResolveBaselineCommit(t.Context(), r.dir, deliveryMerged, head, program)
		}
		env := driverEnv(t, renderJobForTest(t, opts))
		staged, err := base64.StdEncoding.DecodeString(env["RUN_FILE_B64"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if env["RUN_FILE_SHA256"] != sha256Hex(staged) {
			t.Errorf("RUN_FILE_SHA256 %v is not the staged run file's %s", env["RUN_FILE_SHA256"], sha256Hex(staged))
		}
		rf, err := ParseRunFile(staged)
		if err != nil {
			t.Fatalf("the staged run file: %v\n%s", err, staged)
		}
		if b := rf.Builds[0]; b.Program != programListener || b.Commit != open || !b.Baseline {
			t.Errorf("the staged listener build %+v, want commit %s with baseline: true", b, open)
		}
		if b := rf.Builds[1]; b.Program != programDispatch || b.Commit != head || b.Baseline {
			t.Errorf("the staged dispatch build %+v, want the harness commit %s", b, head)
		}
		eff, err := planJob(staged, head, nil)
		if err != nil {
			t.Fatal(err)
		}
		if s := eff.Builds[0]; !s.Baseline || s.Commit != open {
			t.Errorf("the worker's listener build %+v, want the baseline %s", s, open)
		}

		opts.BaselineResolver = nil
		if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), "baseline") {
			t.Errorf("a render with no resolver: %v, want a refusal naming baseline", err)
		}
		opts.BaselineResolver = func(string) (string, error) { return "", errors.New("no origin/main") }
		if _, err := RenderJobManifest(opts); err == nil || !strings.Contains(err.Error(), "no origin/main") {
			t.Errorf("a render whose resolver fails: %v, want its error", err)
		}
	})
}
