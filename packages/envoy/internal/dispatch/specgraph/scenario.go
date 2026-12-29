package specgraph

import (
	"cmp"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/architecture/notes"
)

type Scenario struct {
	Approved Approved
	Files    map[string]Tree
	History  FixtureHistory
	Ties     CommitTies
	Results  []Result
	JobRuns  []JobRun
	Subjects []ScenarioSubject
	Uncited  map[string]map[string]string
	Units    []Unit
}

type ScenarioSubject struct {
	Point
	Now time.Time `json:"now" input:"nonzero"`
}

type ScenarioError struct {
	File string
	Line int
	Err  error
}

func (e *ScenarioError) Error() string {
	if e.Line > 0 {
		return fmt.Sprintf("%s:%d: %s", e.File, e.Line, e.Err)
	}
	return e.File + ": " + e.Err.Error()
}

func (e *ScenarioError) Unwrap() error { return e.Err }

var (
	scenarioRequired = []string{"approved.json", "files", "history.json", "jobs.json", "results.json", "subjects.json", "ties.json", "uncited.json"}
	scenarioOptional = map[string]string{
		"units.json": "no unit, so no wait and no cycle of waits is read",
		"want.txt":   "ReadScenario does not read it",
	}
)

type scenarioResult struct {
	Result
	Leg          *string `json:"leg" input:"present: \"\" is the leg of no matrix, which the results of a job from before its matrix give"`
	CheckVersion int     `json:"check_version" input:"nonzero"`
}

const (
	subjectForm = `{"commit":"<commit>","branch":"<branch>","deploy":"<deploy>","graph_tx":"<transaction>","now":"` + timeForm + `"}`
	resultForm  = `{"check":"<check id>","check_version":<whole number from 1>,"kind":"<run or failing_example>","outcome":"<pass, fail or could_not_run>","commit":"<commit>","deploy":"<deploy>","graph_tx":"<transaction>","job":"<job>","leg":"<leg>","attempt":<whole number>,"at":"` + timeForm + `","seq":<whole number from 1>,"fault_author":"<author>","test_authors":["<author>", …],"test_commit":"<commit>","planted_on":"<commit>","fault_paths":["<repository path>", …]}`
	jobRunForm  = `{"job":"<job>","leg":"<leg>","commit":"<commit>","ended":<true or false>}`
	unitForm    = `{"id":"<unit>","serves":["<statement id>", …],"needs":["<unit>", …],"waits_on":["<statement id>", …]}`
	uncitedForm = `{"<commit>":{"<check id>":"<R48 rule>"}}`
)

func ReadScenario(fsys fs.FS) (Scenario, error) {
	var s Scenario
	entries, err := fs.ReadDir(fsys, ".")
	if err != nil {
		return s, &ScenarioError{File: ".", Err: err}
	}
	holds := map[string]bool{}
	for _, entry := range entries {
		if _, optional := scenarioOptional[entry.Name()]; !optional && !slices.Contains(scenarioRequired, entry.Name()) {
			return s, scenarioFault(entry.Name(), "the format of a scenario holds no such file")
		}
		holds[entry.Name()] = true
	}
	for _, name := range scenarioRequired {
		if !holds[name] {
			return s, scenarioFault(name, "does not exist")
		}
	}

	if s.Approved, err = readWith(fsys, "approved.json", ReadApproved); err != nil {
		return s, err
	}
	if s.Subjects, err = readSubjects(fsys); err != nil {
		return s, err
	}
	if s.Files, err = readScenarioFiles(fsys, s.Subjects); err != nil {
		return s, err
	}
	if s.History, err = readWith(fsys, "history.json", ReadFixtureHistory); err != nil {
		return s, err
	}
	if s.Ties, err = readWith(fsys, "ties.json", ReadCommitTies); err != nil {
		return s, err
	}
	var procedures []*Check
	if s.Results, procedures, err = readResults(fsys, s.Approved); err != nil {
		return s, err
	}
	if s.JobRuns, err = readJobRuns(fsys); err != nil {
		return s, err
	}
	if fault, ofRun := legFault(s.JobRuns, s.Results, procedures); fault != "" {
		file := "results.json"
		if ofRun {
			file = "jobs.json"
		}
		return s, scenarioFault(file, "%s", fault)
	}
	if err := readJSON(fsys, "uncited.json", &s.Uncited, uncitedForm); err != nil {
		return s, err
	}
	if fault := uncitedFault(s.Uncited); fault != "" {
		return s, scenarioFault("uncited.json", "%s", fault)
	}
	if holds["units.json"] {
		if s.Units, err = readUnits(fsys, s.Approved); err != nil {
			return s, err
		}
	}
	return s, nil
}

func (s Scenario) Input(i int) Input {
	subject := s.Subjects[i]
	return Input{Files: s.Files[subject.Commit], Approved: s.Approved, Results: s.Results, JobRuns: s.JobRuns,
		Ties: s.Ties, History: s.History, Subject: subject.Point, Now: subject.Now, Uncited: s.Uncited}
}

func readSubjects(fsys fs.FS) ([]ScenarioSubject, error) {
	subjects, err := readEach[ScenarioSubject](fsys, "subjects.json", "subject", subjectForm)
	if err != nil {
		return nil, err
	}
	if len(subjects) == 0 {
		return nil, scenarioFault("subjects.json", "it holds no subject")
	}
	for i, sub := range subjects {
		if fault := subjectFault(sub.Point, sub.Now); fault != "" {
			return nil, scenarioFault("subjects.json", "subject %d: %s", i+1, fault)
		}
	}
	return subjects, nil
}

func readScenarioFiles(fsys fs.FS, subjects []ScenarioSubject) (map[string]Tree, error) {
	trees := map[string]Tree{}
	for i, sub := range subjects {
		if _, read := trees[sub.Commit]; read {
			continue
		}
		dir := path.Join("files", sub.Commit)
		if !fs.ValidPath(dir) || strings.Count(dir, "/") != 1 {
			return nil, scenarioFault("subjects.json", "subject %d: commit %s is no name of a directory", i+1, quoted(sub.Commit))
		}
		entries, err := fs.ReadDir(fsys, dir)
		if errors.Is(err, fs.ErrNotExist) {
			return nil, scenarioFault(dir, "does not exist, and subject %d reads the spec files of its commit there", i+1)
		}
		if err != nil {
			var pathErr *fs.PathError
			if errors.As(err, &pathErr) {
				err = pathErr.Err
			}
			return nil, scenarioFault("subjects.json", "subject %d: the spec files of its commit %s cannot be read: %v", i+1, quoted(sub.Commit), err)
		}
		files := map[string][]byte{}
		for _, entry := range entries {
			name := path.Join(dir, entry.Name())
			if !IsFile(entry.Name(), notes.FileKind(entry.Type())) {
				return nil, scenarioFault(name, "the spec files of a commit are *.yaml files directly in its directory")
			}
			if files[entry.Name()], err = readScenarioFile(fsys, name, notes.MaxFileSize); err != nil {
				return nil, &ScenarioError{File: name, Err: err}
			}
		}
		if len(files) == 0 {
			return nil, scenarioFault(dir, "holds no spec file")
		}
		tree, problems := Parse(files)
		if len(problems) == 0 {
			problems = Validate(tree, Options{})
		}
		if len(problems) > 0 {
			SortProblems(problems)
			p := problems[0]
			return nil, &ScenarioError{File: path.Join(dir, p.Pos.File), Line: p.Pos.Line, Err: errors.New(p.Text())}
		}
		trees[sub.Commit] = tree
	}
	entries, err := fs.ReadDir(fsys, "files")
	if err != nil {
		return nil, &ScenarioError{File: "files", Err: err}
	}
	for _, entry := range entries {
		if _, read := trees[entry.Name()]; !read {
			return nil, scenarioFault(path.Join("files", entry.Name()), "no subject reads the spec files of this commit")
		}
	}
	return trees, nil
}

func readWith[T any](fsys fs.FS, name string, read func(io.Reader) (T, error)) (T, error) {
	f, err := fsys.Open(name)
	if err != nil {
		var zero T
		return zero, &ScenarioError{File: name, Err: err}
	}
	defer f.Close()
	v, err := read(f)
	if err != nil {
		return v, &ScenarioError{File: name, Err: err}
	}
	return v, nil
}

func readResults(fsys fs.FS, approved Approved) ([]Result, []*Check, error) {
	read, err := readEach[scenarioResult](fsys, "results.json", "result", resultForm)
	if err != nil {
		return nil, nil, err
	}
	results := make([]Result, len(read))
	texts := make([]Check, len(read))
	procedures := make([]*Check, len(read))
	for i, r := range read {
		check, held := checkVersion(approved, r.Check, r.CheckVersion)
		if !held {
			return nil, nil, scenarioFault("results.json", "result %d: the approved spec holds no version %d of check %s", i+1, r.CheckVersion, quoted(r.Check))
		}
		if r.Leg == nil {
			return nil, nil, scenarioFault("results.json", `result %d: it sets no leg; a result of no matrix sets ""`, i+1)
		}
		results[i] = r.Result
		results[i].Leg = *r.Leg
		results[i].CheckDigest = check.Digest()
		texts[i], procedures[i] = check, &texts[i]
		if fault := results[i].fault(procedures[i]); fault != "" {
			return nil, nil, scenarioFault("results.json", "result %d: %s", i+1, fault)
		}
	}
	if fault := sameRecordFault(results); fault != "" {
		return nil, nil, scenarioFault("results.json", "%s", fault)
	}
	return results, procedures, nil
}

func checkVersion(approved Approved, id string, v int) (Check, bool) {
	i := slices.IndexFunc(approved.Nodes[id].Versions, func(av ApprovedVersion) bool { return av.Version == v })
	if i < 0 {
		return Check{}, false
	}
	text, problems := versionText(id, approved.Nodes[id].Versions[i])
	if len(problems) > 0 || len(text.Checks) != 1 {
		return Check{}, false
	}
	return text.Checks[0], true
}

func readJobRuns(fsys fs.FS) ([]JobRun, error) {
	read, err := readEach[jobRunFile](fsys, "jobs.json", "job run", jobRunForm)
	if err != nil {
		return nil, err
	}
	runs := make([]JobRun, len(read))
	for i, r := range read {
		runs[i] = r.run()
		if fault := cmp.Or(r.unsetFault(), runs[i].fault()); fault != "" {
			return nil, scenarioFault("jobs.json", "job run %d: %s", i+1, fault)
		}
	}
	return runs, nil
}

func readUnits(fsys fs.FS, approved Approved) ([]Unit, error) {
	units, err := readEach[Unit](fsys, "units.json", "unit", unitForm)
	if err != nil {
		return nil, err
	}
	if fault := unitsFault(units); fault != "" {
		return nil, scenarioFault("units.json", "%s", fault)
	}
	current, _ := approved.Current()
	statements := make(map[string]bool, len(current.Statements))
	for _, st := range current.Statements {
		statements[st.ID] = true
	}
	ids := make(map[string]bool, len(units))
	for _, u := range units {
		ids[u.ID] = true
	}
	for _, u := range units {
		for _, field := range []struct {
			name string
			ids  []string
		}{{"serves", u.Serves}, {"waits_on", u.WaitsOn}} {
			for _, id := range field.ids {
				if !statements[id] {
					return nil, scenarioFault("units.json", "unit %s: %s names %s, which is no current statement of the approved spec", quoted(u.ID), field.name, quoted(id))
				}
			}
		}
		for _, id := range u.Needs {
			if !ids[id] {
				return nil, scenarioFault("units.json", "unit %s: needs names %s, which is no unit of the file", quoted(u.ID), quoted(id))
			}
		}
	}
	return units, nil
}

func readEach[T any](fsys fs.FS, name, noun, form string) ([]T, error) {
	var raw []jsontext.Value
	if err := readJSON(fsys, name, &raw, "["+form+", …]"); err != nil {
		return nil, err
	}
	all := make([]T, len(raw))
	for i, element := range raw {
		if err := decodeJSON(element, &all[i], form); err != nil {
			return nil, scenarioFault(name, "%s %d: %w", noun, i+1, err)
		}
	}
	return all, nil
}

func readJSON(fsys fs.FS, name string, v any, form string) error {
	content, err := readScenarioFile(fsys, name, fileBound)
	if err != nil {
		return &ScenarioError{File: name, Err: err}
	}
	if err := decodeJSON(content, v, form); err != nil {
		return &ScenarioError{File: name, Err: err}
	}
	return nil
}

func readScenarioFile(fsys fs.FS, name string, bound int) ([]byte, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return readBounded(f, bound)
}

func scenarioFault(name, format string, args ...any) *ScenarioError {
	return &ScenarioError{File: name, Err: fmt.Errorf(format, args...)}
}
