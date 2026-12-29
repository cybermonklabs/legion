package specgraph

import (
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/specgraph/specgraphtest"
)

func sweepBases(t *testing.T) map[string]fstest.MapFS {
	t.Helper()
	built := heldSweepBases(t)
	bases := make(map[string]fstest.MapFS, len(built))
	for name, base := range built {
		bases[name] = cloneFiles(base)
	}
	return bases
}

var sweepBasesHeld struct {
	sync.Mutex
	bases map[string]fstest.MapFS
}

func heldSweepBases(t *testing.T) map[string]fstest.MapFS {
	t.Helper()
	sweepBasesHeld.Lock()
	defer sweepBasesHeld.Unlock()
	if sweepBasesHeld.bases != nil {
		return sweepBasesHeld.bases
	}
	bases := map[string]fstest.MapFS{}
	for _, name := range sweepBaseNames(t) {
		bases[name] = sweepBase(t, name)
	}
	if !t.Failed() {
		sweepBasesHeld.bases = bases
	}
	return bases
}

func sweepBaseNames(t *testing.T) []string {
	t.Helper()
	dirs, err := filepath.Glob(filepath.Join("testdata", "scenarios", "*"))
	if err != nil || len(dirs) < 7 {
		t.Fatalf("the scenarios: %q, %v", dirs, err)
	}
	var names []string
	for _, dir := range dirs {
		names = append(names, filepath.Base(dir))
	}
	for name := range builtBases() {
		if slices.Contains(names, name) {
			t.Fatalf("the built base %s has the name of a scenario", name)
		}
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func sweepBase(t *testing.T, name string) fstest.MapFS {
	t.Helper()
	b, built := builtBases()[name]
	if !built {
		dir := filepath.Join("testdata", "scenarios", name)
		if info, err := os.Stat(dir); err != nil || !info.IsDir() {
			t.Fatalf("%s: no base of that name (%v)", name, err)
		}
		return scenarioFS(t, dir)
	}
	fsys, from := b.build(t, scenarioFS(t, filepath.Join("testdata", "scenarios", b.scenario)))
	b.check(t, name, fsys)
	got, err := ReadScenario(fsys)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if want, err := ReadScenario(from); err != nil || reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the reader reads it as the base that it came from (%v)", name, err)
	}
	return fsys
}

type builtBase struct {
	scenario string
	build    func(t *testing.T, fsys fstest.MapFS) (base, from fstest.MapFS)
	check    func(t *testing.T, name string, fsys fstest.MapFS)
}

func builtBases() map[string]builtBase {
	const code, faultPath, secondPath = "a-restart-loses-no-message", "packages/envoy/cmd/listener/main.go", "packages/envoy/cmd/listener/store.go"
	const graph, program = "the-graph-holds-a-delivery-of-each-message", "a-production-restart-loses-no-message"
	disagree := CheckState{State: checkUnknown, Reason: reasonDisagree, Disagree: true}
	passedAtM1 := CheckState{State: CheckTrue, Reason: reasonPassed, From: "m1"}
	failedAtM1 := CheckState{State: CheckFalse, Reason: reasonFailed, From: "m1"}
	table := map[string]builtBase{
		"silent-leg with its matrix dropped at m2": {"silent-leg", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
			from := cloneFiles(fsys)
			fsys["jobs.json"] = &fstest.MapFile{Data: []byte(`[{"job":"go-checks","leg":"","commit":"m2","ended":true}]`)}
			return fsys, from
		}, func(t *testing.T, name string, fsys fstest.MapFS) {
			readsAt(t, name, fsys, code, CheckState{State: checkUnknown, Reason: reasonCIFault}, "m2")
		}},
		"wait-cycle with the outcomes of its two first runs swapped": {"wait-cycle", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
			from := cloneFiles(fsys)
			fsys = editTree(t, fsys, "results.json", firstOutcomesSwapped())
			return fsys, from
		}, func(t *testing.T, name string, fsys fstest.MapFS) {
			readsAt(t, name, fsys, "a-sent-message-reaches-a-listener", failedAtM1, "m1")
			readsAt(t, name, fsys, "a-restart-keeps-the-message", passedAtM1, "m1")
		}},
		"wait-cycle with a second, passing check of a-message-survives-a-restart": {"wait-cycle", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
			from := cloneFiles(fsys)
			return withSecondCheck(t, fsys), from
		}, func(t *testing.T, name string, fsys fstest.MapFS) {
			readsAt(t, name, fsys, "a-restart-keeps-the-message", failedAtM1, "m1")
			readsAt(t, name, fsys, "a-restart-keeps-the-order", passedAtM1, "m1")
		}},
	}
	has := func(s Scenario, kind ResultKind, outcome Outcome, commit, plantedOn string, seq int64) bool {
		return slices.ContainsFunc(s.Results, func(r Result) bool {
			return r.Check == code && r.Kind == kind && r.Outcome == outcome && r.Commit == commit && r.PlantedOn == plantedOn && r.Seq == seq
		})
	}
	for _, row := range []struct {
		name, facts string
		adds        []addedResult
		then        []fileEdit
		want        CheckState
		at          []string
		holds       func(Scenario) bool
	}{
		{"carry with c2's failure between c1's pass and c1's failing example",
			"a failure of c2, a later pass of c2 and a caught failing example planted on c2 at the commit f-c2",
			[]addedResult{
				{0, map[string]any{"commit": "c2", "outcome": "fail", "at": "2026-11-12T10:03:00Z", "seq": 7}},
				{0, map[string]any{"commit": "c2", "at": "2026-11-12T12:00:00Z", "seq": 8}},
				{1, map[string]any{"commit": "f-c2", "planted_on": "c2", "at": "2026-11-12T12:05:00Z", "seq": 9}}}, nil, disagree, []string{"c2"},
			func(s Scenario) bool {
				return has(s, ResultRun, OutcomeFail, "c2", "", 7) && has(s, ResultRun, OutcomePass, "c2", "", 8) && has(s, ResultFailingExample, OutcomeFail, "f-c2", "c2", 9)
			}},
		{"carry with m2's failure and a later pass of m2",
			"a failure of m2, a later pass of m2 and a caught failing example planted on m2 at the commit f-m2",
			[]addedResult{
				{0, map[string]any{"commit": "m2", "outcome": "fail", "at": "2026-11-13T09:15:00Z", "seq": 7}},
				{0, map[string]any{"commit": "m2", "at": "2026-11-13T12:00:00Z", "seq": 8}},
				{1, map[string]any{"commit": "f-m2", "planted_on": "m2", "at": "2026-11-13T12:05:00Z", "seq": 9}}}, nil, disagree, []string{"m2"},
			func(s Scenario) bool {
				return has(s, ResultRun, OutcomeFail, "m2", "", 7) && has(s, ResultRun, OutcomePass, "m2", "", 8) && has(s, ResultFailingExample, OutcomeFail, "f-m2", "m2", 9)
			}},
		{"carry with a later failing example planted by no step",
			"a failing example after carry's caught one, at the commit f2, with no planted_on and with carry's fault path and a second source file of the tie, on which the test missed its fault",
			[]addedResult{{1, map[string]any{"commit": "f2", "outcome": "pass", "seq": 7, "fault_paths": []any{faultPath, secondPath}}}},
			[]fileEdit{{"results.json", lastPlantedOnLeftOut}}, CheckState{State: CheckTrue, Reason: reasonPassed, From: "c2"}, []string{"c2"},
			func(s Scenario) bool {
				return slices.ContainsFunc(s.Results, func(r Result) bool {
					return r.Check == code && r.Kind == ResultFailingExample && r.Outcome == OutcomePass && r.Commit == "f2" && r.PlantedOn == "" &&
						slices.Equal(r.FaultPaths, []string{faultPath, secondPath}) && r.Seq == 7
				})
			}},
		{"carry with a later failing example planted on c9, no commit of the history",
			"a failing example after carry's caught one, at the commit f2, planted on c9, which the history does not hold, with carry's fault path and a second source file of the tie, on which the test missed its fault",
			[]addedResult{{1, map[string]any{"commit": "f2", "outcome": "pass", "seq": 7, "planted_on": "c9", "fault_paths": []any{faultPath, secondPath}}}}, nil,
			CheckState{State: CheckTrue, Reason: reasonPassed, From: "c2"}, []string{"c2"},
			func(s Scenario) bool {
				_, held, err := s.History.Changed("c9", "c9")
				return err == nil && !held && slices.ContainsFunc(s.Results, func(r Result) bool {
					return r.Check == code && r.Kind == ResultFailingExample && r.Outcome == OutcomePass && r.Commit == "f2" && r.PlantedOn == "c9" &&
						slices.Equal(r.FaultPaths, []string{faultPath, secondPath}) && r.Seq == 7
				})
			}},
		{"carry with a later failing example planted by no step at the subject's own commit",
			"a failing example after carry's caught one, at the commit c2, the subject's own, with no planted_on and with carry's fault path and a second source file of the tie, on which the test missed its fault",
			[]addedResult{{1, map[string]any{"commit": "c2", "outcome": "pass", "seq": 7, "fault_paths": []any{faultPath, secondPath}}}},
			[]fileEdit{{"results.json", lastPlantedOnLeftOut}}, CheckState{State: checkUnknown, Reason: reasonNoPlantedOn}, []string{"c2"},
			func(s Scenario) bool {
				return slices.ContainsFunc(s.Results, func(r Result) bool {
					return r.Check == code && r.Kind == ResultFailingExample && r.Outcome == OutcomePass && r.Commit == "c2" && r.PlantedOn == "" &&
						slices.Equal(r.FaultPaths, []string{faultPath, secondPath}) && r.Seq == 7
				})
			}},
		{"carry with its failing example planted by no step",
			"a caught failing example at the commit c1 with no planted_on and no fault path",
			nil, []fileEdit{{"results.json", caughtFailingExampleUnplanted}}, CheckState{State: checkUnknown, Reason: reasonNoPlantedOn}, []string{"c2", "m2"},
			func(s Scenario) bool {
				return has(s, ResultFailingExample, OutcomeFail, "c1", "", 2) && !slices.ContainsFunc(s.Results, func(r Result) bool { return len(r.FaultPaths) > 0 })
			}},
	} {
		table[row.name] = builtBase{"carry", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
			from := cloneFiles(fsys)
			fsys = editTree(t, fsys, "results.json", resultsAdded(row.adds))
			for _, e := range row.then {
				fsys = editTree(t, fsys, e.file, e.writer())
			}
			return fsys, from
		}, func(t *testing.T, name string, fsys fstest.MapFS) {
			if s, err := ReadScenario(fsys); err != nil || !row.holds(s) {
				t.Fatalf("%s: the reader does not read the facts that its builder adds, %s (%v)", name, row.facts, err)
			}
			readsAt(t, name, fsys, code, row.want, row.at...)
		}}
	}
	written := func(id string, procedure Procedure, subject Subject) func(*testing.T, fstest.MapFS) fstest.MapFS {
		return func(t *testing.T, fsys fstest.MapFS) fstest.MapFS {
			out, err := specgraphtest.As(fsys, id, string(procedure), string(subject))
			if err != nil {
				t.Fatalf("production-and-graph with %s written with procedure %q and subject %q: %v", id, procedure, subject, err)
			}
			readsAs(t, fmt.Sprintf("production-and-graph with %s written with procedure %q and subject %q", id, procedure, subject), out, id, procedure, subject)
			return out
		}
	}
	failed := CheckState{State: CheckFalse, Reason: reasonFailed, From: "d1"}
	type converted struct {
		convert func(*testing.T, fstest.MapFS) fstest.MapFS
		want    CheckState
	}
	addsTo := []struct {
		how   string
		build func(t *testing.T, fsys fstest.MapFS) fstest.MapFS
		holds func(Scenario) bool
	}{
		{"with test_commit c1 on the failing run of ", func(t *testing.T, fsys fstest.MapFS) fstest.MapFS {
			return editTree(t, fsys, "results.json", testCommitOnFailingRuns(graph))
		}, func(s Scenario) bool {
			return slices.ContainsFunc(s.Results, func(r Result) bool {
				return r.Check == graph && r.Kind == ResultRun && r.Outcome == OutcomeFail && r.TestCommit == "c1"
			})
		}},
		{"with CI's refusal at c1 of ", func(t *testing.T, fsys fstest.MapFS) fstest.MapFS {
			fsys["uncited.json"] = &fstest.MapFile{Data: []byte(`{"c1": {"` + graph + `": "test-not-in-code"}}`)}
			return fsys
		}, func(s Scenario) bool { return s.Uncited["c1"][graph] == "test-not-in-code" }},
	}
	for what, kind := range map[string]converted{
		"its query of the graph":                           {nil, disagree},
		"its check of the graph as an agent":               {written(graph, ProcedureAgent, SubjectGraph), disagree},
		"its check of the graph as a query of production":  {written(graph, ProcedureQuery, SubjectProduction), failed},
		"its check of the graph as an agent of production": {written(graph, ProcedureAgent, SubjectProduction), failed},
	} {
		for _, row := range addsTo {
			table["production-and-graph "+row.how+what] = builtBase{"production-and-graph", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
				if kind.convert != nil {
					fsys = kind.convert(t, fsys)
				}
				from := cloneFiles(fsys)
				fsys = row.build(t, fsys)
				return fsys, from
			}, func(t *testing.T, name string, fsys fstest.MapFS) {
				readsAt(t, name, fsys, graph, kind.want, "m2")
				if s, err := ReadScenario(fsys); err != nil || !row.holds(s) {
					t.Fatalf("%s: the reader does not read the fact that the base is built to hold (%v)", name, err)
				}
			}}
		}
	}
	for what, kind := range map[string]converted{
		"as a program check of the graph": {written(program, ProcedureProgram, SubjectGraph), disagree},
		"as an agent of production":       {written(program, ProcedureAgent, SubjectProduction), failed},
	} {
		table["production-and-graph with its program check of production "+what] = builtBase{"production-and-graph", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
			from := cloneFiles(fsys)
			return kind.convert(t, fsys), from
		}, func(t *testing.T, name string, fsys fstest.MapFS) {
			readsAt(t, name, fsys, program, kind.want, "m2")
		}}
	}
	table["production-and-graph with a pass and a caught failing example of the test of c1 after the records of the test of m2"] = builtBase{"production-and-graph", func(t *testing.T, fsys fstest.MapFS) (fstest.MapFS, fstest.MapFS) {
		from := cloneFiles(fsys)
		return editTree(t, fsys, "results.json", resultsAdded([]addedResult{
			{0, map[string]any{"test_commit": "c1", "at": "2026-11-12T10:30:00Z", "seq": 7}},
			{1, map[string]any{"test_commit": "c1", "at": "2026-11-12T10:35:00Z", "seq": 8}}})), from
	}, func(t *testing.T, name string, fsys fstest.MapFS) {
		of := func(s Scenario, kind ResultKind, outcome Outcome, deploy string, seq int64) bool {
			return slices.ContainsFunc(s.Results, func(r Result) bool {
				return r.Check == program && r.Kind == kind && r.Outcome == outcome && r.Deploy == deploy && r.TestCommit == "c1" && r.Seq == seq
			})
		}
		if s, err := ReadScenario(fsys); err != nil || !of(s, ResultRun, OutcomePass, "d1", 7) || !of(s, ResultFailingExample, OutcomeFail, "", 8) {
			t.Fatalf("%s: the reader does not read the pass of the test of c1 under d1 of seq 7 and its caught failing example of seq 8 (%v)", name, err)
		}
		readsAt(t, name, fsys, program, failed, "m2")
	}}
	return table
}

type fileEdit struct {
	file   string
	writer func() treeEdit
}

type addedResult struct {
	from int
	set  map[string]any
}

func resultsAdded(adds []addedResult) treeEdit {
	return func(v any) any {
		results := v.([]any)
		for _, a := range adds {
			r := maps.Clone(results[a.from].(map[string]any))
			maps.Copy(r, a.set)
			results = append(results, r)
		}
		return results
	}
}

func lastPlantedOnLeftOut() treeEdit {
	return func(v any) any {
		results := v.([]any)
		delete(results[len(results)-1].(map[string]any), "planted_on")
		return results
	}
}

func caughtFailingExampleUnplanted() treeEdit {
	return func(v any) any {
		for _, r := range v.([]any) {
			fault := r.(map[string]any)
			if fault["kind"] != "failing_example" {
				continue
			}
			fault["commit"] = fault["planted_on"]
			delete(fault, "planted_on")
			delete(fault, "fault_paths")
		}
		return v
	}
}

func firstOutcomesSwapped() treeEdit {
	return func(v any) any {
		for _, r := range v.([]any) {
			switch r := r.(map[string]any); r["seq"] {
			case 1.0:
				r["outcome"] = "fail"
			case 5.0:
				r["outcome"] = "pass"
			}
		}
		return v
	}
}

func testCommitOnFailingRuns(id string) treeEdit {
	return func(v any) any {
		for _, r := range v.([]any) {
			if r := r.(map[string]any); r["check"] == id && r["kind"] == "run" && r["outcome"] == "fail" {
				r["test_commit"] = "c1"
			}
		}
		return v
	}
}

func withSecondCheck(t *testing.T, base fstest.MapFS) fstest.MapFS {
	t.Helper()
	const old, added = "a-late-session-gets-the-message", "a-restart-keeps-the-order"
	fsys := maps.Clone(base)
	rename := strings.NewReplacer("id: "+old, "id: "+added, "serves: a-message-reaches-a-late-session", "serves: a-message-survives-a-restart")
	var document string
	for _, n := range fileTree(t, base, "approved.json").(map[string]any)["nodes"].([]any) {
		if n := n.(map[string]any); n["id"] == old {
			document = rename.Replace(n["versions"].([]any)[0].(map[string]any)["document"].(string))
			break
		}
	}
	if document == "" {
		t.Fatalf("wait-cycle's approved.json holds no document of %s", old)
	}
	fsys = editTree(t, fsys, "approved.json", nodeCopied(old, added, document))
	fsys["files/m1/spec.yaml"] = &fstest.MapFile{Data: append(slices.Clone(fsys["files/m1/spec.yaml"].Data), document...)}
	fsys = editTree(t, fsys, "results.json", resultsCopied(old, added))
	fsys = editTree(t, fsys, "ties.json", tiesCopied(old, added))
	return fsys
}

func nodeCopied(old, added, document string) treeEdit {
	return func(v any) any {
		nodes := v.(map[string]any)["nodes"].([]any)
		for _, n := range nodes {
			if n := n.(map[string]any); n["id"] == old {
				version := maps.Clone(n["versions"].([]any)[0].(map[string]any))
				version["document"] = document
				c := maps.Clone(n)
				c["id"], c["versions"] = added, []any{version}
				nodes = append(nodes, c)
				break
			}
		}
		v.(map[string]any)["nodes"] = nodes
		return v
	}
}

func resultsCopied(old, added string) treeEdit {
	return func(v any) any {
		results := v.([]any)
		for _, r := range slices.Clone(results) {
			if r := r.(map[string]any); r["check"] == old {
				c := maps.Clone(r)
				c["check"], c["seq"] = added, float64(len(results)+1)
				results = append(results, c)
			}
		}
		return results
	}
}

func tiesCopied(old, added string) treeEdit {
	return func(v any) any {
		for _, ties := range v.(map[string]any) {
			ties := ties.(map[string]any)
			ties[added] = ties[old]
		}
		return v
	}
}

func readsAt(t *testing.T, name string, base fs.FS, id string, want CheckState, commits ...string) {
	t.Helper()
	s, err := ReadScenario(base)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if len(commits) == 0 {
		t.Fatalf("%s: readsAt names no commit of a subject", name)
	}
	for _, commit := range commits {
		if !slices.ContainsFunc(s.Subjects, func(subject ScenarioSubject) bool { return subject.Commit == commit }) {
			t.Fatalf("%s: no subject of it is at the commit %s", name, commit)
		}
	}
	want.ID = id
	for i, subject := range s.Subjects {
		if !slices.Contains(commits, subject.Commit) {
			continue
		}
		state, err := Derive(s.Input(i))
		if err != nil {
			t.Fatalf("%s: subject %d: %v", name, i+1, err)
		}
		if j := slices.IndexFunc(state.Checks, func(c CheckState) bool { return c.ID == id }); j < 0 || state.Checks[j] != want {
			t.Fatalf("%s: at subject %d the check %s reads %+v, want %+v", name, i+1, id, state.Checks[max(j, 0):max(j+1, 0)], want)
		}
	}
}

func readsAs(t *testing.T, name string, fsys fs.FS, id string, procedure Procedure, subject Subject) Scenario {
	t.Helper()
	s, err := ReadScenario(fsys)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	current, _ := s.Approved.Current()
	trees := map[string]Tree{"the approved spec": current}
	for commit, tree := range s.Files {
		trees["the files at "+commit] = tree
	}
	for _, where := range slices.Sorted(maps.Keys(trees)) {
		if c, held := trees[where].CheckByID(id); !held || c.Procedure != procedure || c.Subject != subject {
			t.Fatalf("%s: %s reads %s as a check of procedure %q and subject %q (held %t); want procedure %q and subject %q",
				name, where, id, c.Procedure, c.Subject, held, procedure, subject)
		}
	}
	return s
}
