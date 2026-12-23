package specgraph

import (
	"bytes"
	"crypto/sha256"
	"encoding/json/v2"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
)

func sweepMaps() map[string][][]string {
	return map[string][][]string{
		"history.json": {{"commits", "*", "files"}},
		"ties.json":    {{}, {"*"}},
		"uncited.json": {{}, {"*"}},
	}
}

func sweepPaths() map[string]struct{ keysOf, values [][]string } {
	return map[string]struct{ keysOf, values [][]string }{
		"history.json": {keysOf: [][]string{{"commits", "*", "files"}}},
		"ties.json":    {values: [][]string{{"*", "*", "*"}}},
		"results.json": {values: [][]string{{"*", "fault_paths", "*"}}},
	}
}

func namesOfNothing() []string { return []string{"", " "} }

func notRepoPaths(path string) []string {
	forms := []string{"./" + path, "/" + path, path + "/"}
	if strings.Contains(path, "/") {
		forms = append(forms, strings.Replace(path, "/", "//", 1))
	}
	return forms
}

// An input that says nothing at one place reads as the zero value of that place, a real value, and
// a rule that read it as one would turn a state toward true. So the sweep reads each JSON file of each
// scenario of testdata/scenarios as a JSON tree, with no Go type, and derives the state of each input
// that says nothing at one place: each member of each object of the format left out, null at each
// place (a member, an entry of a map, an element of a list, the whole file), each file of the
// scenario taken out; each name that names nothing: "" and " " at each string place and as each
// key of each map of the format (sweepMaps), and each repository path of a tree, a tie or a fault
// written as "./<path>", "/<path>", "<path>/" and with a "/" doubled (sweepPaths). No such input
// may move a check toward true, a statement or its own state toward met, or a wait toward ends,
// against the state of the whole scenario: a member with a mark of zero is no exception, and a mark
// whose reading moves a state toward true is wrong. The reader may refuse the input. A record taken
// out whole, such as a result, is another input, not one that says nothing
// (TestTakingOutAWholeRecordMovesAStateOnlyByItsRight), and so is a named leg written where a
// record has "": it states that the job had legs there, which an older result of that leg there
// answers by right (R12: "Each leg of a matrix reports its own result"). The scenarios hold each
// shape that a rule reads: a check of the code with a matrix and a silent leg, its failing example
// planted on a commit (planted_on, fault_paths), a wait on
// its statement, a failure of production at the at of its pass, a refusal of CI, and, in
// production-and-graph, a program check of production whose runs name the commit of their test
// (test_commit), a query of the graph at the transaction of its subject (graph_tx), and a run of a
// job that has not ended. So each member that a rule reads is in a record of some scenario, and
// each place of it is swept. The sweep also reads the shapes that no scenario holds (sweepBases).
// Each sweep fails an input whose files are its base's (sweepAgainst), so that a writer that writes
// nothing fails by name, and each sweep reads back each write that it makes against the write that
// it means (filesRead): each file by its name, with each other file of the base unchanged and no
// file added; a JSON file as the tree of the base's file with the one change that the input names,
// compared whole (changedFile); a text file by its bytes (filesWritten); and a refusal of CI as the
// reader reads it (refusalRead). The sweep builds what it means before its writer runs, from a
// decode of the base of its own; a writer is a function of the package, which gets a tree or files
// of its own and copies of the place and the value (changedFile, filesWritten). So a writer that
// writes another value, writes it at another place, under another key or under another file name,
// or changes another place of the file too, fails by name. Each sweep derives each input in the
// test process (scenarioStates), judges it against its base (sweepAgainst) in parallel subtests of
// at most sweepChunk inputs each (sweepChunks), and reads and refuses at least its floors of inputs
// of each base (sweepFloors), so that a sweep that builds no input, or drops some, fails by name
// too. No input of this sweep has a right: a repository path of a tree written " " is a real path,
// since git holds a file of that name (git ls-tree of a tree that holds one lists the path " "),
// but no result counts at another commit (R8), so no tree carries one and that change moves no
// state. A path of a fault written " " is no path, as one of only white space is
// none, so its record does not say what its fault changed, and as the newest failing example it
// reads unknown, no_fault_paths where it was the one path and blank_fault_path beside a real one: it
// has no right, and the base with a later failing example planted on c9, newer than carry's caught
// one, and TestCheckState's rows of a blank fault path show that it needs none. A content label
// is no path, and one of " " names no content, so the reader refuses it and it has no right.
func TestNoInputThatSaysNothingMovesAStateTowardTrue(t *testing.T) {
	t.Parallel()
	bases := sweepBases(t)
	floorsCover(t, "tree", bases)
	for _, name := range slices.Sorted(maps.Keys(bases)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := bases[name]
			inputs, roundTrip := sweepInputs(t, base)
			if got, err := scenarioStates(roundTrip); err != nil || !maps.Equal(got, baseStates(t, base)) {
				t.Fatalf("each JSON file of the scenario written again by the sweep does not read as the scenario: %v", err)
			}
			n := sweepAgainst(t, "inputs", base, inputs)
			atFloor(t, "tree", name, n)
			legs := 0
			for _, in := range inputs {
				if strings.HasSuffix(in.what, `/leg as ""`) {
					legs++
				}
			}
			t.Logf(`%d inputs: %d refused, %d read, %d of them toward true by right; %d of them a leg written as ""`,
				n.inputs, n.refused, n.read, n.byRight, legs)
		})
	}
}

func baseStates(t *testing.T, base fstest.MapFS) map[string]string {
	t.Helper()
	key := filesKey(base)
	derive, held := baseStatesOf.Load(key)
	if !held {
		derive, _ = baseStatesOf.LoadOrStore(key, sync.OnceValues(func() (map[string]string, error) { return scenarioStates(cloneFiles(base)) }))
	}
	whole, err := derive.(func() (map[string]string, error))()
	if err != nil {
		t.Fatalf("the base: %v", err)
	}
	return maps.Clone(whole)
}

var baseStatesOf sync.Map

type sweepCount struct {
	inputs, refused, read, byRight int
	rights                         []string
}

func (n *sweepCount) judge(t *testing.T, whole map[string]string, in sweepInput, got map[string]string, err error) {
	t.Helper()
	if err != nil {
		n.refused++
		return
	}
	toward, beyond, err := judgeAnswer(whole, got, in.right != "", in.allowed)
	switch {
	case err != nil:
		t.Errorf("%s: %v", in.what, err)
	case len(beyond) > 0 && in.right != "":
		t.Errorf("%s, beyond its right (%s): %s", in.what, in.right, strings.Join(beyond, "; "))
	case len(beyond) > 0:
		t.Errorf("%s: %s", in.what, strings.Join(beyond, "; "))
	default:
		n.read++
		if len(toward) > 0 {
			n.byRight++
			n.rights = append(n.rights, in.what)
		}
	}
}

func (n *sweepCount) add(c sweepCount) {
	n.refused += c.refused
	n.read += c.read
	n.byRight += c.byRight
	n.rights = append(n.rights, c.rights...)
}

func sweepAgainst(t *testing.T, group string, base fstest.MapFS, inputs []sweepInput) sweepCount {
	t.Helper()
	whole := baseStates(t, base)
	distinct := distinctInputs(t, base, inputs)
	var judged []sweepInput
	for i, in := range inputs {
		if distinct[i] {
			judged = append(judged, in)
		}
	}
	n := sweepCount{inputs: len(inputs)}
	for _, c := range sweepChunks(t, group, judged, sweepWhat, func(t *testing.T, chunk []sweepInput) sweepCount {
		var c sweepCount
		for _, in := range chunk {
			got, err := scenarioStates(in.fsys)
			c.judge(t, whole, in, got, err)
		}
		return c
	}) {
		n.add(c)
	}
	return n
}

func sweepWhat(in sweepInput) string { return in.what }

func distinctInputs(t *testing.T, base fstest.MapFS, inputs []sweepInput) []bool {
	t.Helper()
	distinct := make([]bool, len(inputs))
	seen := map[[sha256.Size]byte]string{}
	for i, in := range inputs {
		if sameFiles(t, base, in.fsys) {
			t.Errorf("%s: the input's files are the base's, so the sweep wrote nothing", in.what)
			continue
		}
		key := filesKey(in.fsys)
		if first, held := seen[key]; held {
			t.Errorf("%s: the input's files are those of the input %s, byte for byte, so the sweep reads one case twice", in.what, first)
			continue
		}
		seen[key] = in.what
		distinct[i] = true
	}
	return distinct
}

const sweepChunk = 50

func sweepChunks[In, Count any](t *testing.T, group string, inputs []In, what func(In) string, judge func(t *testing.T, chunk []In) Count) []Count {
	t.Helper()
	chunks := slices.Collect(slices.Chunk(inputs, sweepChunk))
	counts := make([]Count, len(chunks))
	t.Run(group, func(t *testing.T) {
		for i, chunk := range chunks {
			name := what(chunk[0])
			if len(chunk) > 1 {
				name += " to " + what(chunk[len(chunk)-1])
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				counts[i] = judge(t, chunk)
			})
		}
	})
	return counts
}

func filesKey(fsys fstest.MapFS) [sha256.Size]byte {
	h := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(fsys)) {
		fmt.Fprintf(h, "%q %d\n", name, len(fsys[name].Data))
		h.Write(fsys[name].Data)
	}
	return [sha256.Size]byte(h.Sum(nil))
}

func sameFiles(t *testing.T, a, b fstest.MapFS) bool {
	t.Helper()
	if !slices.Equal(slices.Sorted(maps.Keys(a)), slices.Sorted(maps.Keys(b))) {
		return false
	}
	for name, file := range a {
		switch {
		case bytes.Equal(file.Data, b[name].Data):
			continue
		case path.Ext(name) != ".json":
			return false
		}
		var x, y any
		if json.Unmarshal(file.Data, &x) != nil || json.Unmarshal(b[name].Data, &y) != nil || !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

// A refusal of CI at a commit A makes its check read unknown at A, whatever else holds there (R48:
// "At that commit, such a check reads unknown, and no earlier result of it counts"), and of the
// results of A it takes out of the derivation only those that support true: a pass, and a failing
// example that caught its fault. Its failures, its runs that could not run and its failing examples
// that missed their fault stay wherever they count (R7: "a later failure cancels an earlier pass";
// R9: "never as true"). So adding one moves no check toward true, no statement or its own state
// toward met, and no wait toward ends, and the sweep gives a refusal no right. R48 bounds a
// refusal to its own commit ("At that commit, such a check reads unknown, and no result of it
// counts"), and no result counts at another commit in any case (R8), so a refusal takes nothing out at another subject:
// at each subject at another commit than A, such a refusal reads as the base itself. The
// comparison reads states, not reasons, so a refusal that reached another commit would fail by the
// subject whose state it moved. The sweep adds one refusal at a
// time to uncited.json of each base (sweepBases), at each commit that a record of the base names,
// for each check of its approved spec that the base does not refuse there, and reads each one back
// as the reader reads it, against the refusals that it means, built before its writer runs
// (refusalAdded, refusalRead). A base that is no base of the sweeps fails the test by name. The
// subtest of each base builds its refusals and runs the checks of distinctInputs on them;
// parallel subtests of at most sweepChunk refusals each (sweepChunks) then derive each refusal
// once, and read those states both against the base and in the judgment of the sweeps
// (sweepCount.judge), whose counts are summed once each subtest has ended.
func TestAddingARefusalOfCIMovesNoStateTowardTrue(t *testing.T) {
	t.Parallel()
	bases := sweepBases(t)
	floorsCover(t, "refusals", bases)
	type refusal struct {
		sweepInput
		commit string
		judged bool
	}
	for _, name := range slices.Sorted(maps.Keys(bases)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := bases[name]
			s, err := ReadScenario(base)
			if err != nil {
				t.Fatalf("the base: %v", err)
			}
			current, _ := s.Approved.Current()
			whole := baseStates(t, base)
			var refusals []refusal
			var inputs []sweepInput
			for _, commit := range namesOf(t, base)["commit"] {
				for _, c := range current.Checks {
					if _, refused := s.Uncited[commit][c.ID]; refused {
						continue
					}
					fsys := refusalAdded(t, base, commit, c.ID)
					in := sweepInput{what: fmt.Sprintf("uncited.json: a refusal of %s at %s", c.ID, commit), fsys: fsys}
					refusals = append(refusals, refusal{sweepInput: in, commit: commit})
					inputs = append(inputs, in)
				}
			}
			for i, judged := range distinctInputs(t, base, inputs) {
				refusals[i].judged = judged
			}
			n := sweepCount{inputs: len(inputs)}
			for _, c := range sweepChunks(t, "inputs", refusals, func(r refusal) string { return r.what }, func(t *testing.T, chunk []refusal) sweepCount {
				var c sweepCount
				for _, r := range chunk {
					got, err := scenarioStates(r.fsys)
					if err == nil && !maps.Equal(awayFrom(s, r.commit, got), awayFrom(s, r.commit, whole)) {
						t.Errorf("%s reads at the subjects at other commits than %s:\n%v\nand the base reads:\n%v", r.what, r.commit, awayFrom(s, r.commit, got), awayFrom(s, r.commit, whole))
					}
					if r.judged {
						c.judge(t, whole, r.sweepInput, got, err)
					}
				}
				return c
			}) {
				n.add(c)
			}
			atFloor(t, "refusals", name, n)
			t.Logf("%d refusals added: %d refused, %d read", n.inputs, n.refused, n.read)
		})
	}
}

func awayFrom(s Scenario, commit string, states map[string]string) map[string]string {
	away := maps.Clone(states)
	for i, subject := range s.Subjects {
		if subject.Commit == commit {
			maps.DeleteFunc(away, func(at, _ string) bool { return strings.HasPrefix(at, fmt.Sprintf("subject %d ", i+1)) })
		}
	}
	return away
}

func decodedScenario(t *testing.T, base fstest.MapFS) Scenario {
	t.Helper()
	s, err := ReadScenario(base)
	if err != nil {
		t.Fatalf("the base: %v", err)
	}
	return s
}

const plantedOnElsewhere = `a planted_on that names a commit of the history leaves the record counting at that commit alone (R8); at each other subject the older evidence decides`

func withoutResult(t *testing.T, base fstest.MapFS, i int) map[string]string {
	t.Helper()
	fsys := changedFile(t, base, "results.json", treeChange{place: []string{strconv.Itoa(i)}, out: true}, leftOutAt)
	states, err := scenarioStates(fsys)
	if err != nil {
		t.Fatalf("the base with result %d taken out: %v", i+1, err)
	}
	return states
}

func addableMembers() map[string]addableRecords {
	return map[string]addableRecords{
		"results.json": {nil, [][2]string{{"commit", "commit"}, {"deploy", "deploy"}, {"graph_tx", "graph_tx"}, {"job", "job"},
			{"attempt", "attempt"}, {"fault_author", "author"}, {"test_authors", "authors"}, {"test_commit", "commit"},
			{"planted_on", "commit"}, {"fault_paths", "paths"}}},
		"subjects.json": {nil, [][2]string{{"graph_tx", "graph_tx"}}},
		"history.json":  {[]string{"commits"}, [][2]string{{"parent", "commit"}}},
	}
}

type addableRecords struct {
	records []string
	members [][2]string
}

// A member that a record leaves out, added, states one more fact of the record. No such input may
// move a state toward true: the sweep adds each member of addableMembers to each record of each base
// (sweepBases) that leaves it out, one at a time, with each value of its kind that a record of the
// base names and one that none names. A test_commit on a result of a check of the code moves
// nothing, since the commit of a result has one reading, its commit (resultCommit), for the judge
// and for the leg rule alike; one on a result of a query or an agent of production or of the graph
// moves nothing, also where CI refused the check at that commit, since such a check reads no commit
// (countsAtACommit); and a commit on a result of a check of production or of the graph is refused.
// A planted_on alone, or fault_paths alone, on a failing example of a program check of the code
// that no step planted moves no state: it counts from planted_on only with both, and with one of
// the two it reads unknown with the reason that names the other (deriveChecks, step 7). A planted_on
// that names a commit of the history has one right: at a subject at another commit, a record whose
// record counts at the commit that its planted_on names and nowhere else, so at each other subject
// the base without that record decides (plantedOnElsewhere),
// derived once for the record (withoutResult). A planted_on that names no commit of the history has
// none: such a record reads unknown, planted_on_outside_history. The subtest of each base builds its
// inputs, and parallel subtests of at most sweepChunk inputs each judge them (sweepAgainst).
func TestAddingAMemberMovesNoStateTowardTrue(t *testing.T) {
	t.Parallel()
	bases := sweepBases(t)
	floorsCover(t, "members", bases)
	for _, name := range slices.Sorted(maps.Keys(bases)) {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			base := bases[name]
			s, err := ReadScenario(base)
			if err != nil {
				t.Fatalf("the base: %v", err)
			}
			names := namesOf(t, base)
			values := map[string][]any{"attempt": {2}}
			for kind, other := range map[string]string{"commit": "c9", "deploy": "d9", "graph_tx": "g9", "job": "other-job", "author": "other-author", "path": "packages/envoy/cmd/other/main.go"} {
				for slices.Contains(names[kind], other) {
					other += "x"
				}
				for _, v := range append(slices.Clone(names[kind]), other) {
					values[kind] = append(values[kind], v)
					switch kind {
					case "author":
						values["authors"] = append(values["authors"], []any{v})
					case "path":
						values["paths"] = append(values["paths"], []any{v})
					}
				}
			}
			var inputs []sweepInput
			addable := addableMembers()
			for _, file := range slices.Sorted(maps.Keys(addable)) {
				var tree any
				if err := json.Unmarshal(base[file].Data, &tree); err != nil {
					t.Fatalf("%s: %v", file, err)
				}
				list := tree
				for _, name := range addable[file].records {
					list = list.(map[string]any)[name]
				}
				for i, record := range list.([]any) {
					place := append(slices.Clone(addable[file].records), strconv.Itoa(i))
					var without map[string]string
					for _, m := range addable[file].members {
						if _, set := record.(map[string]any)[m[0]]; set {
							continue
						}
						for _, v := range values[m[1]] {
							fsys := changedFile(t, base, file, treeChange{place: append(slices.Clone(place), m[0]), value: v}, valueAt)
							in := sweepInput{what: fmt.Sprintf("%s %s with %s %s", file, treePointer(place), m[0], encodeTree(t, v)), fsys: fsys}
							if commit, named := v.(string); file == "results.json" && m[0] == "planted_on" && named {
								if _, held, err := s.History.Changed(commit, commit); err == nil && held {
									if without == nil {
										without = withoutResult(t, base, i)
									}
									in.right, in.allowed = plantedOnElsewhere, without
								}
							}
							inputs = append(inputs, in)
						}
					}
				}
			}
			n := sweepAgainst(t, "inputs", base, inputs)
			atFloor(t, "members", name, n)
			t.Logf("%d members added: %d refused, %d read", n.inputs, n.refused, n.read)
		})
	}
}

func namesOf(t *testing.T, fsys fstest.MapFS) map[string][]string {
	t.Helper()
	names := map[string]map[string]bool{}
	add := func(kind string, v any) {
		if s, ok := v.(string); ok && s != "" {
			if names[kind] == nil {
				names[kind] = map[string]bool{}
			}
			names[kind][s] = true
		}
	}
	read := func(file string) any {
		var tree any
		if err := json.Unmarshal(fsys[file].Data, &tree); err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		return tree
	}
	for _, c := range read("history.json").(map[string]any)["commits"].([]any) {
		add("commit", c.(map[string]any)["id"])
		for path := range c.(map[string]any)["files"].(map[string]any) {
			add("path", path)
		}
	}
	for _, file := range []string{"subjects.json", "results.json", "jobs.json"} {
		for _, r := range read(file).([]any) {
			r := r.(map[string]any)
			add("commit", r["commit"])
			add("commit", r["test_commit"])
			add("commit", r["planted_on"])
			add("deploy", r["deploy"])
			add("graph_tx", r["graph_tx"])
			add("job", r["job"])
			add("author", r["fault_author"])
			for member, kind := range map[string]string{"test_authors": "author", "fault_paths": "path"} {
				if list, ok := r[member].([]any); ok {
					for _, v := range list {
						add(kind, v)
					}
				}
			}
		}
	}
	for _, file := range []string{"ties.json", "uncited.json"} {
		for commit := range read(file).(map[string]any) {
			add("commit", commit)
		}
	}
	sorted := map[string][]string{}
	for kind, set := range names {
		sorted[kind] = slices.Sorted(maps.Keys(set))
	}
	return sorted
}

type sweepInput struct {
	what    string
	fsys    fstest.MapFS
	right   string
	allowed map[string]string
}

func sweepInputs(t *testing.T, base fstest.MapFS) ([]sweepInput, fstest.MapFS) {
	t.Helper()
	var inputs []sweepInput
	entryMaps, pathPlaces := sweepMaps(), sweepPaths()
	roundTrip := maps.Clone(base)
	with := func(what, name string, want treeChange, write treeWriter) {
		inputs = append(inputs, sweepInput{what: what, fsys: changedFile(t, base, name, want, write)})
	}
	for _, name := range slices.Sorted(maps.Keys(base)) {
		out := filesWritten(t, base, map[string][]byte{name: nil}, takenOut(name))
		inputs = append(inputs, sweepInput{what: name + " taken out", fsys: out})
		if path.Ext(name) != ".json" {
			continue
		}
		var tree any
		if err := json.Unmarshal(base[name].Data, &tree); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		roundTrip[name] = &fstest.MapFile{Data: encodeTree(t, tree)}
		with(name+" as null", name, treeChange{}, nullAt)
		var walk func(v any, at []string)
		walk = func(v any, at []string) {
			switch v := v.(type) {
			case map[string]any:
				entries := slices.ContainsFunc(entryMaps[name], func(p []string) bool { return placeMatches(p, at) })
				paths := slices.ContainsFunc(pathPlaces[name].keysOf, func(p []string) bool { return placeMatches(p, at) })
				for _, key := range slices.Sorted(maps.Keys(v)) {
					place := append(slices.Clone(at), key)
					with(name+" "+treePointer(place)+" as null", name, treeChange{place: place}, nullAt)
					if !entries {
						with(name+" "+treePointer(place)+" left out", name, treeChange{place: place, out: true}, leftOutAt)
					}
					var renames []string
					if entries {
						renames = namesOfNothing()
					}
					if paths {
						renames = append(slices.Clone(renames), notRepoPaths(key)...)
					}
					for _, renamed := range renames {
						if _, taken := v[renamed]; !taken {
							with(fmt.Sprintf("%s %s as the key %q", name, treePointer(place), renamed), name, treeChange{place: place, value: renamed, renamed: true}, renamedAt)
						}
					}
					walk(v[key], place)
				}
			case []any:
				for i, x := range v {
					place := append(slices.Clone(at), strconv.Itoa(i))
					with(name+" "+treePointer(place)+" as null", name, treeChange{place: place}, nullAt)
					walk(x, place)
				}
			case string:
				forms := namesOfNothing()
				if slices.ContainsFunc(pathPlaces[name].values, func(p []string) bool { return placeMatches(p, at) }) {
					forms = append(forms, notRepoPaths(v)...)
				}
				for _, form := range forms {
					if form != v {
						with(fmt.Sprintf("%s %s as %q", name, treePointer(at), form), name, treeChange{place: at, value: form}, valueAt)
					}
				}
			}
		}
		walk(tree, nil)
	}
	return inputs, roundTrip
}

func recordKinds() map[string][][]string {
	return map[string][][]string{
		"results.json": {{"*"}},
		"jobs.json":    {{"*"}},
		"uncited.json": {{"*"}, {"*", "*"}},
		"ties.json":    {{"*"}, {"*", "*"}},
		"history.json": {{"commits", "*"}, {"commits", "*", "files", "*"}},
	}
}

// A record taken out whole is another input, not one that says nothing: the history in which the
// fact did not happen. A record that states a fact against a check, taken out, can move a state
// toward true by right, and each kind of record has a row here, with the state of the check with
// the record and with it taken out, and its reason; a kind with no row fails the test. A row whose
// two states are one says that the record decides nothing there, which the ties and the trees of
// the history do: a result counts at the commit that it read and at no other (R8), so no file of
// a tree and no tie carries one. Each row derives the check at the subject of its
// scenario with the record, and with the record taken out; setup makes the scenario first.
func TestTakingOutAWholeRecordMovesAStateOnlyByItsRight(t *testing.T) {
	t.Parallel()
	const c = "a-restart-loses-no-message"
	const q = "production-delivery-takes-under-a-second"
	type row struct {
		kind, reason  string
		scenario      string
		setup         func(t *testing.T, fsys fstest.MapFS) fstest.MapFS
		file          string
		place         []string
		subject       int
		check         string
		with, without string
	}
	linuxPassAtM2 := func(t *testing.T, fsys fstest.MapFS) fstest.MapFS {
		return editTree(t, fsys, "results.json", resultsAdded([]addedResult{{0, map[string]any{"commit": "m2", "at": "2026-11-13T10:00:00Z", "seq": 7}}}))
	}
	rows := []row{
		{kind: "a file of a commit's tree", reason: "a commit's tree says which commits the history holds and no more: a result counts at its own commit alone (R8), and the tie, not the tree, says which paths a planted fault may change (R9), so the fault planted at c2 counts with the file and without it",
			scenario: "carry", file: "history.json", place: []string{"commits", "2", "files", "packages/envoy/cmd/listener/main.go"},
			subject: 1, check: c, with: "true", without: "true"},
		{kind: "a failing result", reason: "the failure is the record against the check, and the history without it holds no failure (R7: \"a later failure cancels an earlier pass\")",
			scenario: "silent-leg", file: "results.json", place: []string{"5"},
			subject: 3, check: q, with: "false", without: "true"},
		{kind: "a run of a job", reason: "with no run of leg arm that ended, no leg is silent, and leg linux's pass at m2 counts (R9: \"after a run of its job ends\")",
			scenario: "silent-leg", setup: linuxPassAtM2, file: "jobs.json", place: []string{"1"},
			subject: 1, check: c, with: "unknown", without: "true"},
		{kind: "the refusals of CI at a commit", reason: "CI then refused no check at the commit (R48)",
			scenario: "refusal", file: "uncited.json", place: []string{"c2"},
			subject: 1, check: c, with: "unknown", without: "true"},
		{kind: "a refusal of CI", reason: "CI then refused no check at the commit (R48)",
			scenario: "refusal", file: "uncited.json", place: []string{"c2", c},
			subject: 1, check: c, with: "unknown", without: "true"},
		{kind: "the ties at a commit", reason: "the tie says which paths a planted fault may change (R9), and a tie that is not known states no such limit, so the fault planted at c2 counts with the record and without it; no result counts at another commit, so no tie carries one (R8)",
			scenario: "carry", file: "ties.json", place: []string{"c1"},
			subject: 1, check: c, with: "true", without: "true"},
		{kind: "a tie", reason: "the same of one check's tie: the fault planted at c2 counts with the tie at c2 and without it",
			scenario: "carry", file: "ties.json", place: []string{"c2", c},
			subject: 1, check: c, with: "true", without: "true"},
		{kind: "a commit of the history", reason: "the history then holds no commit c2, so the failing example planted there counts from no commit (planted_on_outside_history), and c2's pass has no failing example",
			scenario: "carry", file: "history.json", place: []string{"commits", "2"},
			subject: 1, check: c, with: "true", without: "unknown"},
	}
	kinds := recordKinds()
	for kind := range maps.Keys(kinds) {
		for _, pattern := range kinds[kind] {
			if !slices.ContainsFunc(rows, func(r row) bool { return r.file == kind && placeMatches(pattern, r.place) }) {
				t.Errorf("no row takes out a record of %s at %s", kind, treePointer(pattern))
			}
		}
	}
	for _, r := range rows {
		base := scenarioFS(t, filepath.Join("testdata", "scenarios", r.scenario))
		if r.setup != nil {
			base = r.setup(t, base)
		}
		without := changedFile(t, base, r.file, treeChange{place: r.place, out: true}, leftOutAt)
		for _, read := range []struct {
			fsys fstest.MapFS
			want string
			form string
		}{{base, r.with, "with"}, {without, r.without, "without"}} {
			states, err := scenarioStates(read.fsys)
			if err != nil {
				t.Errorf("%s, %s the record: %v", r.kind, read.form, err)
				continue
			}
			at := ""
			for key := range states {
				if strings.HasPrefix(key, fmt.Sprintf("subject %d ", r.subject)) && strings.HasSuffix(key, " check "+r.check) {
					at = key
				}
			}
			if got := states[at]; got != read.want {
				t.Errorf("%s, %s the record %s %s: the check reads %q, want %q (%s)", r.kind, read.form, r.file, treePointer(r.place), got, read.want, r.reason)
			}
		}
	}
}

func refusalAdded(t *testing.T, base fstest.MapFS, commit, id string) fstest.MapFS {
	t.Helper()
	want := map[string]map[string]string{commit: {}}
	for at, checks := range decodedScenario(t, base).Uncited {
		want[at] = maps.Clone(checks)
	}
	want[commit][id] = "test-did-not-run"
	fsys := editTree(t, base, "uncited.json", refusalAt(commit, id))
	refusalRead(t, fsys, commit, id, want)
	return fsys
}

func refusalAt(commit, id string) treeEdit {
	return func(v any) any {
		uncited := v.(map[string]any)
		checks := map[string]any{}
		if at, held := uncited[commit].(map[string]any); held {
			checks = maps.Clone(at)
		}
		checks[id] = "test-did-not-run"
		uncited[commit] = checks
		return uncited
	}
}

func refusalRead(t *testing.T, fsys fstest.MapFS, commit, id string, want map[string]map[string]string) {
	t.Helper()
	if read, err := ReadScenario(fsys); err != nil || !reflect.DeepEqual(read.Uncited, want) {
		t.Fatalf("the sweep wrote CI's refusal of %s at %s, and the reader reads the refusals %v (%v), where it should read %v", id, commit, read.Uncited, err, want)
	}
}
