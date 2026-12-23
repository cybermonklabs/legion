package specgraph

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"
)

// Point is the subject that states are derived at (R10): the head of a branch, with Branch set and
// Deploy and GraphTx "", or the commit that production runs, with Deploy set and Branch "", and
// GraphTx the transaction of the graph that it reads, "" for none (R13: a query "reads the graph at
// one transaction"). A check of production or of the graph has a state only at a Point that names a
// Deploy, whatever its GraphTx. It is not named Subject, which is what a check reads.
type Point struct {
	Commit  string `json:"commit" input:"nonzero"`
	Branch  string `json:"branch" input:"one of deploy: a subject is the head of a branch or the commit that production runs"`
	Deploy  string `json:"deploy" input:"one of branch: a subject is the head of a branch or the commit that production runs"`
	GraphTx string `json:"graph_tx" input:"zero: the subject reads no transaction, so a check of the graph reads unknown"`
}

func subjectFault(p Point, now time.Time) string {
	switch {
	case p.Commit == "":
		return "it sets no commit"
	case now.IsZero():
		return "it sets no now"
	case p.Branch == "" && p.Deploy == "":
		return "it sets neither branch nor deploy; a subject sets exactly one of them"
	case p.Branch != "" && p.Deploy != "":
		return "it sets both branch and deploy; a subject sets exactly one of them"
	case p.GraphTx != "" && p.Deploy == "":
		return "it sets graph_tx with no deploy; the commit that production runs reads the graph, and the head of a branch does not"
	}
	return nameFault(namedMember{"commit", "commit", p.Commit}, namedMember{"branch", "branch", p.Branch},
		namedMember{"deploy", "deploy", p.Deploy}, namedMember{"graph_tx", "transaction of the graph", p.GraphTx})
}

// Input is what the states at one subject are derived from: the spec files at Subject.Commit, the
// approved spec, every stored result, the runs of CI jobs, the tie of each check at each commit, the
// history of the repository, the time of the derivation, and the checks that CI refused at each
// commit (R48), by commit and then by check id, each with the rule that refused it. Its tag input
// marks how each member reads when the caller does not set it (members.go): a run of a job never
// moves a state toward true, and a refusal by CI makes its check read unknown at its commit (R48,
// deriveChecks step 2), so each can move a state away from what the evidence without it gives, and
// never toward true, and the caller gives JobRuns and Uncited, empty for none, and Input.check
// refuses nil.
// Where a result counts is deriveChecks' steps 4 and 7: at the commit that it read, and nowhere
// else. Dispatch carries nothing between commits and reads no file to decide it (R8; R9:
// "Dispatch carries no failing example to another
// commit, as it carries no result"). Ties and History still decide two things about one record:
// History whether the commit that a failing example was planted on is a commit at all (unplaced),
// and Ties whether each path of its fault is code that the check runs (faultCommit). So a caller
// that gives no Ties or no History is refused too, and one that states that it has none gives
// CommitTies{} or FixtureHistory{Commits: []FixtureCommit{}}, the empty values that are not nil.
// The command gives the ties and the history of its scenario.
type Input struct {
	Files    Tree                         `input:"zero: no spec file, so each statement reads not built"`
	Approved Approved                     `input:"zero: no approved node, so no state is derived"`
	Results  []Result                     `input:"zero: no result, so each check reads unknown"`
	JobRuns  []JobRun                     `input:"nonzero"`
	Ties     CommitTies                   `input:"nonzero"`
	History  History                      `input:"nonzero"`
	Subject  Point                        `input:"nonzero"`
	Now      time.Time                    `input:"nonzero"`
	Uncited  map[string]map[string]string `input:"nonzero"`
}

type CheckState struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Reason   string `json:"reason"`
	Detail   string `json:"detail"`
	From     string `json:"from"`
	Disagree bool   `json:"disagree"`
}

// The states of a check (R7); the command names CheckTrue and CheckFalse.
const (
	CheckTrue    = "true"
	CheckFalse   = "false"
	checkUnknown = "unknown"
)

// The reason codes of a check state, each the step of deriveChecks that gives it; the command names
// ReasonNotBuilt and ReasonPlantedOnOutside.
const (
	ReasonNotBuilt             = "not_built"
	reasonRefused              = "refused"
	reasonUncited              = "uncited"
	reasonStatementChanged     = "statement_changed"
	reasonCIFault              = "ci_fault"
	reasonSubjectMoved         = "subject_moved"
	reasonNoResult             = "no_result"
	reasonDisagree             = "disagree"
	reasonCouldNotRun          = "could_not_run"
	reasonExpired              = "expired"
	reasonNoFailingExample     = "no_failing_example"
	reasonFailingExampleMissed = "failing_example_missed"
	reasonFaultByTestAuthor    = "fault_by_test_author"
	reasonNoPlantedOn          = "no_planted_on"
	reasonNoFaultPaths         = "no_fault_paths"
	reasonBlankFaultPath       = "blank_fault_path"
	reasonPlantedOnTested      = "planted_on_tested_commit"
	ReasonPlantedOnOutside     = "planted_on_outside_history"
	reasonPassed               = "passed"
	reasonFailed               = "failed"
)

func deriveChecks(in Input) (*checkJudge, []CheckState, error) {
	j, err := newCheckJudge(in)
	if err != nil {
		return nil, nil, err
	}
	states, err := j.states()
	if err != nil {
		return nil, nil, err
	}
	return j, states, nil
}

func newCheckJudge(in Input) (*checkJudge, error) {
	current, _ := in.Approved.Current()
	if err := in.check(current); err != nil {
		return nil, err
	}
	switch h := in.History.(type) {
	case FixtureHistory:
		in.History = h.trees()
	case *FixtureHistory:
		in.History = h.trees()
	}
	j := &checkJudge{in: in, current: current, holds: Compare(in.Files, in.Approved).Holds, refused: refusals(in.Files),
		results: map[string][]Result{}, placed: map[string]bool{}}
	for _, r := range in.Results {
		j.results[r.Check] = append(j.results[r.Check], r)
	}
	return j, nil
}

func (j *checkJudge) states() ([]CheckState, error) {
	var states []CheckState
	for _, c := range j.current.Checks {
		if readsProduction(c) && j.in.Subject.Deploy == "" {
			continue
		}
		state := j.state(c)
		state.ID = c.ID
		states = append(states, state)
	}
	if j.historyErr != nil {
		return nil, j.historyErr
	}
	return states, nil
}

type checkJudge struct {
	in         Input
	current    Tree
	holds      map[string]Holding
	refused    map[string]string
	results    map[string][]Result
	placed     map[string]bool
	historyErr error
}

func refusals(files Tree) map[string]string {
	problems := append(schemaProblems(files), Validate(files, Options{})...)
	SortProblems(problems)
	if len(problems) == 0 {
		return nil
	}
	statements := make(map[string]bool, len(files.Statements))
	nodes := make(map[string]bool, len(files.Statements)+len(files.Checks))
	for _, s := range files.Statements {
		statements[s.ID], nodes[s.ID] = true, true
	}
	for _, c := range files.Checks {
		nodes[c.ID] = true
	}
	loopOf := map[string][]string{}
	for _, part := range loopParts(statementEdges(files.Statements)) {
		for _, id := range part {
			loopOf[id] = part
		}
	}
	refused := map[string]string{}
	refuse := func(rule string, ids ...string) {
		for _, id := range ids {
			if _, done := refused[id]; !done {
				refused[id] = rule
			}
		}
	}
	for _, p := range problems {
		switch {
		case p.Rule == "loop" && statements[p.Node]:
			refuse(p.Rule, loopOf[p.Node]...)
		case nodes[p.Node]:
			refuse(p.Rule, p.Node)
		default:
			refuse(p.Rule, slices.Collect(maps.Keys(nodes))...)
		}
		if len(refused) == len(nodes) {
			break
		}
	}
	return refused
}

func (j *checkJudge) state(c Check) CheckState {
	if !j.holds[c.ID].holdsCurrent() {
		return unknownCheck(ReasonNotBuilt, "")
	}
	if !hasWord(c.FailingExample) {
		return unknownCheck(reasonNoFailingExample, "")
	}
	if rule, refused := j.refused[c.ID]; refused {
		return unknownCheck(reasonRefused, rule)
	}
	if rule, refused := j.in.Uncited[j.in.Subject.Commit][c.ID]; refused {
		return unknownCheck(reasonUncited, rule)
	}
	job := checkJob(c)
	runs, faults, statement, suspect := j.candidates(c, job)
	counting := j.countingRuns(c, runs)
	if suspect && len(runs) == 0 && len(faults) == 0 {
		return unknownCheck(reasonStatementChanged, statement)
	}

	if len(counting) == 0 {
		switch {
		case job != "" && j.jobEnded(job):
			return unknownCheck(reasonCIFault, "")
		case len(runs) > 0:
			return unknownCheck(reasonSubjectMoved, "")
		default:
			return unknownCheck(reasonNoResult, "")
		}
	}
	latest, _ := newestResult(counting)
	newest := map[string]Result{latest.Leg: latest}
	if countsAtACommit(c) {
		newest = newestOfEachLeg(counting)
		switch leg, ended, found := j.legWithNoResult(job, newest); {
		case job == "" || !found:
		case ended:
			return unknownCheck(reasonCIFault, leg)
		default:
			return unknownCheck(reasonNoResult, leg)
		}
	}
	if c.Subject != SubjectProduction && answersDisagree(c, counting) || legsDisagree(newest) {
		state := unknownCheck(reasonDisagree, "")
		state.Disagree = true
		return state
	}
	for _, r := range newest {
		if r.Outcome != OutcomePass && r.Outcome != OutcomeFail {
			return unknownCheck(reasonCouldNotRun, "")
		}
	}

	for _, r := range newest {
		if c.TimeLimit > 0 && j.in.Now.Sub(r.At) > c.TimeLimit {
			return unknownCheck(reasonExpired, "")
		}
	}

	fault, caught := newestResult(j.countingFaults(c, faults))
	if caught && countsFromPlantedOn(c) {
		if reason, detail := j.unknownPlacement(fault); reason != "" {
			return unknownCheck(reason, detail)
		}
	}
	switch {
	case !caught:
		return unknownCheck(reasonNoFailingExample, "")
	case fault.Outcome != OutcomeFail:
		return unknownCheck(reasonFailingExampleMissed, "")
	case c.Procedure == ProcedureProgram && !byAnotherAgent(fault):
		return unknownCheck(reasonFaultByTestAuthor, "")
	}

	from := readOf(c, latest.Commit, latest.Deploy, latest.GraphTx)
	if latest.Outcome == OutcomePass {
		return CheckState{State: CheckTrue, Reason: reasonPassed, From: from}
	}
	return CheckState{State: CheckFalse, Reason: reasonFailed, From: from}
}

func (j *checkJudge) candidates(c Check, job string) (runs, faults []Result, statement string, suspect bool) {
	statement, since := j.newestApproval(c.Serves)
	digest, approved := c.Digest(), j.in.Approved.Since(c.ID)
	for _, r := range j.results[c.ID] {
		switch {
		case r.CheckDigest != digest || r.At.Before(approved) || r.Kind != ResultRun && r.Kind != ResultFailingExample:
		case r.Kind == ResultRun && c.Procedure == ProcedureProgram && r.Job != job:
		case r.At.Before(since):
			suspect = true
		case r.Kind == ResultRun:
			runs = append(runs, r)
		default:
			faults = append(faults, r)
		}
	}
	return runs, faults, statement, suspect
}

func byAnotherAgent(fault Result) bool {
	namesTestAuthor := slices.ContainsFunc(fault.TestAuthors, hasWord)
	author := agentName(fault.FaultAuthor)
	return hasWord(fault.FaultAuthor) && namesTestAuthor &&
		!slices.ContainsFunc(fault.TestAuthors, func(a string) bool { return strings.EqualFold(agentName(a), author) })
}

func agentName(name string) string {
	return strings.Join(strings.Fields(name), " ")
}

func (j *checkJudge) newestApproval(statement string) (string, time.Time) {
	newest, at := "", time.Time{}
	for seen := map[string]bool{}; statement != "" && !seen[statement]; {
		seen[statement] = true
		if since := j.in.Approved.Since(statement); since.After(at) {
			newest, at = statement, since
		}
		s, held := j.current.StatementByID(statement)
		if !held {
			break
		}
		statement = s.Parent
	}
	return newest, at
}

func (j *checkJudge) countingRuns(c Check, runs []Result) []Result {
	return resultsWhere(runs, func(r Result) bool { return j.runCountsAt(c, r) })
}

func (j *checkJudge) runCountsAt(c Check, r Result) bool {
	if countsAtACommit(c) && !j.runCounts(resultCommit(r)) {
		return false
	}
	if c.Subject == SubjectCode {
		return true
	}
	s := j.in.Subject
	subject := readOf(c, s.Commit, s.Deploy, s.GraphTx)
	return subject != "" && readOf(c, r.Commit, r.Deploy, r.GraphTx) == subject
}

func (j *checkJudge) runCounts(commit string) bool {
	return commit == j.in.Subject.Commit
}

func countsAtACommit(c Check) bool {
	return c.Subject == SubjectCode || c.Procedure == ProcedureProgram
}

func readOf(c Check, commit, deploy, graphTx string) string {
	switch c.Subject {
	case SubjectProduction:
		return deploy
	case SubjectGraph:
		return graphTx
	}
	return commit
}

func (j *checkJudge) countingFaults(c Check, faults []Result) []Result {
	return resultsWhere(faults, func(r Result) bool {
		if countsFromPlantedOn(c) {
			if reason, _ := j.unknownPlacement(r); reason != "" {
				return j.unplacedAt(r) == j.in.Subject.Commit
			}
		}
		return j.faultCountsAt(c, r)
	})
}

func (j *checkJudge) unplacedAt(r Result) string {
	if r.PlantedOn != "" && !j.unplaced(r) {
		return r.PlantedOn
	}
	return r.Commit
}

func (j *checkJudge) faultCountsAt(c Check, r Result) bool {
	if !countsAtACommit(c) {
		return true
	}
	return j.faultCommit(c, r) == j.in.Subject.Commit
}

func countsFromPlantedOn(c Check) bool {
	return c.Subject == SubjectCode && c.Procedure == ProcedureProgram
}

func unplanted(r Result) string {
	blank := func(path string) bool { return strings.TrimSpace(path) == "" }
	switch {
	case r.PlantedOn == "":
		return reasonNoPlantedOn
	case !slices.ContainsFunc(r.FaultPaths, func(path string) bool { return !blank(path) }):
		return reasonNoFaultPaths
	case slices.ContainsFunc(r.FaultPaths, blank):
		return reasonBlankFaultPath
	case r.PlantedOn == r.Commit:
		return reasonPlantedOnTested
	}
	return ""
}

func (j *checkJudge) unknownPlacement(r Result) (reason, detail string) {
	if reason := unplanted(r); reason != "" {
		return reason, ""
	}
	if j.unplaced(r) {
		return ReasonPlantedOnOutside, r.PlantedOn
	}
	return "", ""
}

func (j *checkJudge) unplaced(r Result) bool {
	if held, read := j.placed[r.PlantedOn]; read {
		return !held
	}
	_, held, err := j.in.History.Changed(r.PlantedOn, r.PlantedOn)
	if err != nil && j.historyErr == nil {
		j.historyErr = err
	}
	j.placed[r.PlantedOn] = held
	return !held
}

func (j *checkJudge) faultCommit(c Check, r Result) string {
	if !countsFromPlantedOn(c) {
		return resultCommit(r)
	}
	tie := j.in.Ties[r.PlantedOn][c.ID]
	if reason, _ := j.unknownPlacement(r); reason != "" || slices.ContainsFunc(r.FaultPaths, func(path string) bool {
		return !isFaultPath(path) || tie.Known && !tie.Covers(path)
	}) {
		return ""
	}
	return r.PlantedOn
}

func isFaultPath(path string) bool {
	dirs := strings.Split(path, "/")
	name := dirs[len(dirs)-1]
	dirs = dirs[:len(dirs)-1]
	endsIn := func(ends ...string) bool {
		return slices.ContainsFunc(ends, func(end string) bool { return strings.HasSuffix(name, end) })
	}
	testDir := func(dir string) bool {
		return strings.HasPrefix(dir, "test") || strings.HasSuffix(dir, "test") || strings.HasSuffix(dir, "tests") || dir == "__tests__" || dir == "e2e"
	}
	return endsIn(".go", ".ts", ".tsx") && !endsIn("_test.go", ".test.ts", ".test.tsx", ".e2e.ts") && !slices.ContainsFunc(dirs, testDir)
}

func (j *checkJudge) jobEnded(job string) bool {
	return slices.ContainsFunc(j.in.JobRuns, func(r JobRun) bool { return r.Job == job && r.Ended && j.runCounts(r.Commit) })
}

func (j *checkJudge) legWithNoResult(job string, newest map[string]Result) (leg string, ended, found bool) {
	var silent, running []string
	for _, r := range j.in.JobRuns {
		if _, reported := newest[r.Leg]; r.Job != job || reported || !j.runCounts(r.Commit) {
			continue
		}
		if r.Ended {
			silent = append(silent, r.Leg)
		} else {
			running = append(running, r.Leg)
		}
	}
	switch {
	case len(silent) > 0:
		return slices.Min(silent), true, true
	case len(running) > 0:
		return slices.Min(running), false, true
	}
	return "", false, false
}

func answersDisagree(c Check, counting []Result) bool {
	type answers struct{ passed, failed bool }
	bySubject := map[string]answers{}
	failed := false
	for _, r := range slices.SortedFunc(slices.Values(counting), byRecord) {
		at := readOf(c, r.Commit, r.Deploy, r.GraphTx)
		a := bySubject[at]
		switch r.Outcome {
		case OutcomePass:
			if failed {
				return true
			}
			a.passed = true
		case OutcomeFail:
			failed = true
			a.failed = true
		}
		if a.passed && a.failed {
			return true
		}
		bySubject[at] = a
	}
	return false
}

func legsDisagree(newest map[string]Result) bool {
	passed, failed := false, false
	for _, r := range newest {
		passed = passed || r.Outcome == OutcomePass
		failed = failed || r.Outcome == OutcomeFail
	}
	return passed && failed
}

func readsProduction(c Check) bool {
	return c.Subject == SubjectProduction || c.Subject == SubjectGraph
}

func checkJob(c Check) string {
	if c.Test == nil {
		return ""
	}
	return c.Test.Job
}

func newestOfEachLeg(results []Result) map[string]Result {
	newest := map[string]Result{}
	for _, r := range results {
		if old, held := newest[r.Leg]; !held || byRecord(r, old) > 0 {
			newest[r.Leg] = r
		}
	}
	return newest
}

func newestResult(results []Result) (Result, bool) {
	if len(results) == 0 {
		return Result{}, false
	}
	return slices.MaxFunc(results, byRecord), true
}

func byRecord(a, b Result) int {
	return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.Seq, b.Seq))
}

func resultsWhere(results []Result, keep func(Result) bool) []Result {
	var kept []Result
	for _, r := range results {
		if keep(r) {
			kept = append(kept, r)
		}
	}
	return kept
}

func unknownCheck(reason, detail string) CheckState {
	return CheckState{State: checkUnknown, Reason: reason, Detail: detail}
}
