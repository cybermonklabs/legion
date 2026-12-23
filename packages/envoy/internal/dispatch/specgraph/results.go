package specgraph

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

type Outcome string

const (
	OutcomePass        Outcome = "pass"
	OutcomeFail        Outcome = "fail"
	OutcomeCouldNotRun Outcome = "could_not_run"
)

// ResultKind is what a result reports: a run of the check on its subject, or a run on its failing
// example (R9), where OutcomeFail means that the check failed on the fault, as it must.
type ResultKind string

const (
	ResultRun            ResultKind = "run"
	ResultFailingExample ResultKind = "failing_example"
)

// Result is one result of a check as Dispatch stores it (R7, R12): appended and never edited. Its
// JSON names are the form of results.json, which names the approved version of the check that ran
// in the place of CheckDigest (scenarioResult), and its tag input marks how each member reads when
// its writer does not set it (members.go).
type Result struct {
	Check       string     `json:"check" input:"nonzero"`
	CheckDigest string     `json:"-" input:"nonzero"`
	Kind        ResultKind `json:"kind" input:"nonzero"`
	Outcome     Outcome    `json:"outcome" input:"nonzero"`
	Commit      string     `json:"commit" input:"zero: it read no commit; fault refuses that for a run or a failing example of a check of the code"`
	Deploy      string     `json:"deploy" input:"zero: it read no deploy; fault refuses that for a run of a check of production"`
	GraphTx     string     `json:"graph_tx" input:"zero: it read no transaction; fault refuses that for a run of a check of the graph"`
	Job         string     `json:"job" input:"zero: no job reported it; fault refuses that for a run of a program check that names a job"`
	Leg         string     `json:"leg" input:"zero: the leg of no matrix, which the results of a job from before its matrix give; legFault refuses it where the runs of its job at its commit name legs"`
	Attempt     int        `json:"attempt" input:"zero: no rule reads it"`
	At          time.Time  `json:"at" input:"nonzero"`
	Seq         int64      `json:"seq" input:"nonzero"`
	FaultAuthor string     `json:"fault_author" input:"zero: it names no author, so a failing example of a program check reads fault_by_test_author"`
	TestAuthors []string   `json:"test_authors" input:"zero: it names no author, so a failing example of a program check reads fault_by_test_author"`
	TestCommit  string     `json:"test_commit" input:"zero: no test of its own ran; fault refuses that for a program check of production or the graph"`
	PlantedOn   string     `json:"planted_on" input:"zero: it names no commit that a fault was planted on, so a failing example of a program check of the code counts nowhere and, as the newest, reads no_planted_on"`
	FaultPaths  []string   `json:"fault_paths" input:"zero: it names no path of a fault, so a failing example of a program check of the code counts nowhere and, as the newest, reads no_fault_paths"`
}

func resultCommit(r Result) string {
	return cmp.Or(r.Commit, r.TestCommit)
}

func jobCommit(procedure *Check, r Result) string {
	switch {
	case procedure == nil:
		return r.Commit
	case countsAtACommit(*procedure):
		return resultCommit(r)
	}
	return ""
}

func (r Result) fault(procedure *Check) string {
	switch named := namedSubjects(r); {
	case r.Check == "":
		return "it sets no check"
	case r.CheckDigest == "":
		return "it carries no digest of the text of its check"
	case r.Kind != ResultRun && r.Kind != ResultFailingExample:
		return fmt.Sprintf("kind %s is not run or failing_example", quoted(string(r.Kind)))
	case r.Outcome != OutcomePass && r.Outcome != OutcomeFail && r.Outcome != OutcomeCouldNotRun:
		return fmt.Sprintf("outcome %s is not pass, fail or could_not_run", quoted(string(r.Outcome)))
	case len(named) > 1:
		return fmt.Sprintf("it names the subjects %s; a result reads one subject", strings.Join(named, " and "))
	case r.At.IsZero():
		return "it sets no at"
	case r.Seq < 1:
		return "it sets no seq"
	}
	if fault := nameFault(namedMember{"check", "check", r.Check}, namedMember{"commit", "commit", r.Commit},
		namedMember{"deploy", "deploy", r.Deploy}, namedMember{"graph_tx", "transaction of the graph", r.GraphTx},
		namedMember{"job", "job", r.Job}, namedMember{"leg", "leg", r.Leg}, namedMember{"test_commit", "commit", r.TestCommit},
		namedMember{"planted_on", "commit", r.PlantedOn}); fault != "" {
		return fault
	}
	if i := slices.IndexFunc(r.FaultPaths, func(path string) bool { return !isRepoPath(path) }); i >= 0 {
		return fmt.Sprintf(`it sets the fault path %s, which is no repository path, whose parts "/" separates and none of which is empty, "." or ".."`, quoted(r.FaultPaths[i]))
	}
	if procedure == nil {
		return ""
	}
	c, run := *procedure, r.Kind == ResultRun
	switch {
	case (run || c.Subject == SubjectCode) && readOf(c, r.Commit, r.Deploy, r.GraphTx) == "":
		return fmt.Sprintf("it sets no %s, the subject that a check of %s reads",
			readOf(c, "commit", "deploy", "graph_tx"), readOf(c, "the code", "production", "the graph"))
	case readsProduction(c) && r.Commit != "":
		return fmt.Sprintf("it sets the commit %s, which a check of %s does not read", quoted(r.Commit), readOf(c, "the code", "production", "the graph"))
	case run && c.Procedure == ProcedureProgram && checkJob(c) != "" && r.Job == "":
		return "it sets no job, and only the reports of the job of its check count"
	case c.Procedure == ProcedureProgram && readsProduction(c) && r.TestCommit == "":
		return "it sets no test_commit, the commit of the test that ran"
	}
	return ""
}

func namedSubjects(r Result) []string {
	var named []string
	for _, s := range []struct{ name, value string }{{"commit", r.Commit}, {"deploy", r.Deploy}, {"graph_tx", r.GraphTx}} {
		if s.value != "" {
			named = append(named, s.name)
		}
	}
	return named
}

func sameRecordFault(results []Result) string {
	type record struct {
		check     string
		sec, nsec int64
		seq       int64
	}
	first := make(map[record]int, len(results))
	for j, r := range results {
		key := record{r.Check, r.At.Unix(), int64(r.At.Nanosecond()), r.Seq}
		if i, seen := first[key]; seen {
			return fmt.Sprintf("result %d: it has the at and the seq of result %d, so neither of the two is the later", j+1, i+1)
		}
		first[key] = j
	}
	return ""
}

// JobRun is one run of a CI job at a commit, in one leg of its matrix ("" for none, the form of
// Result.Leg), and whether it ended (R9: "after a run of its job ends"). A run that has not ended is
// no silent leg and no pass: the check reads unknown until its leg reports. A caller that leaves
// Leg "" gives a run of no matrix, and one that leaves Ended false a run that has not ended;
// jobs.json sets both of each run, and its reader refuses a run that leaves one out (jobRunFile).
// Its JSON names are the form of jobs.json.
type JobRun struct {
	Job    string `json:"job" input:"nonzero"`
	Leg    string `json:"leg" input:"zero: the leg of no matrix, which the results of a job from before its matrix give; legFault refuses it where the other records of its job at its commit name legs"`
	Commit string `json:"commit" input:"nonzero"`
	Ended  bool   `json:"ended" input:"zero: a run that has not ended, which hides no silent leg and passes nothing: the check reads unknown until its leg reports"`
}

type jobRunFile struct {
	Job    string  `json:"job" input:"nonzero"`
	Leg    *string `json:"leg" input:"present: \"\" is the leg of no matrix, which the results of a job from before its matrix give"`
	Commit string  `json:"commit" input:"nonzero"`
	Ended  *bool   `json:"ended" input:"present: false is a run that has not ended"`
}

func (r jobRunFile) run() JobRun {
	run := JobRun{Job: r.Job, Commit: r.Commit}
	if r.Leg != nil {
		run.Leg = *r.Leg
	}
	if r.Ended != nil {
		run.Ended = *r.Ended
	}
	return run
}

func (r jobRunFile) unsetFault() string {
	switch {
	case r.Leg == nil:
		return `it sets no leg; a run of no matrix sets ""`
	case r.Ended == nil:
		return "it sets no ended; a run that has not ended sets false"
	}
	return ""
}

func (r JobRun) fault() string {
	switch {
	case r.Job == "":
		return "it sets no job"
	case r.Commit == "":
		return "it sets no commit"
	}
	return nameFault(namedMember{"job", "job", r.Job}, namedMember{"leg", "leg", r.Leg}, namedMember{"commit", "commit", r.Commit})
}

func legFault(runs []JobRun, results []Result, procedures []*Check) (fault string, ofRun bool) {
	type at struct{ job, commit string }
	type record struct{ name, leg string }
	first := map[at]record{}
	differs := func(name, job, commit, leg string) string {
		f, seen := first[at{job, commit}]
		switch {
		case !seen:
			first[at{job, commit}] = record{name, leg}
		case (leg == "") != (f.leg == ""):
			return fmt.Sprintf(`%s: it sets the leg %s, and %s of its job %s at the commit %s sets the leg %s; one job at one commit has legs or it has none, and "" is the leg of no matrix`,
				name, quoted(leg), f.name, quoted(job), quoted(commit), quoted(f.leg))
		}
		return ""
	}
	for i, r := range runs {
		if fault := differs(fmt.Sprintf("job run %d", i+1), r.Job, r.Commit, r.Leg); fault != "" {
			return fault, true
		}
	}
	for i, r := range results {
		if commit := jobCommit(procedures[i], r); r.Kind == ResultRun && r.Job != "" && commit != "" {
			if fault := differs(fmt.Sprintf("result %d", i+1), r.Job, commit, r.Leg); fault != "" {
				return fault, false
			}
		}
	}
	return "", false
}
