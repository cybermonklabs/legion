// Package checkrunjob reads the name of a GitHub check run as the job of a check of the spec files
// (R5 of the spec). JobOf maps the name of the check run of a job, with the jobs of the workflow
// file that job ran (ReadJobs), to the job a check's test part names, or to no job: it is R5's
// reading of the check run of a GitHub Actions token's job, which the results route judges that
// token's result by, and the reading by which spec-check and the reporter pick the checks of a
// check run's job. JobOfCalled is the same reading for a run that entered through a caller of
// ci.yaml, large-pr-lanes.yaml's pull_request_review run: it first removes the name of the
// caller's job that calls ci.yaml (ReadCaller). It is not the only reading of such a name: the
// result of a broker results token is judged by specresults.Reads.JobOfCheckRun, a second
// reading with rules of its own. JobOf maps a name only where exactly one job of the file that it
// counts can make it and no other job shares that job's job name (JobOf's doc gives R5's one
// rule). It counts no matrix job whose name holds an expression outside the `<P> (…)` shape and no
// job whose whole name is one expression (fileJob.makes), so a check run such a job makes under
// the name of a job JobOf counts maps to that job. The package is also the one reader of a
// workflow file's jobs: package specresults judges the check run of a results token by what
// ReadJobs reads (specresults.Reads.JobOfCheckRun). It reads nothing of GitHub, of Postgres or of
// the API, so spec-check and the reporter, which pick the checks of a check run's job by it, take
// no more into their builds for it than the YAML library. Those two commands name the job the
// same way, so the problem of their flags (JobFlagsProblem) and the read of a workflow file a flag
// names (ReadWorkflowFile) are here too.
package checkrunjob

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// CalledJobSeparator is what GitHub writes between the calling job's name and the called job's in
// the name of the check run of a job of a called (reusable) workflow.
const CalledJobSeparator = " / "

// Jobs is what a workflow file says of its jobs (ReadJobs): the name GitHub gives the check runs
// of each of its jobs, the job's `name:` where it sets one and else its id, among the names of the
// jobs with a matrix or of those with none, each split by whether the name holds an expression
// (`${{`), since the names of the check runs of such a job are known only once a run evaluates
// it. A list holds a name once for each job of that name, so JobOf and specresults see two jobs of
// one name. Problem, when set, is why the file says nothing of its jobs: it does not read as a
// workflow file, or, where its reader sets it, it is over a bound of that reader's.
type Jobs struct {
	Problem string `json:"problem,omitempty"`
	// Matrix and Plain are the names, holding no expression, of the jobs with a matrix and of
	// those with none.
	Matrix []string `json:"matrix,omitempty"`
	Plain  []string `json:"plain,omitempty"`
	// Expressions is whether a job of the file is named by something a run evaluates: its name
	// holds an expression, or is no scalar. The name of a check run such a job makes is known only
	// to that run, so no name of the file's own says which job made a given check run.
	Expressions bool `json:"expressions,omitempty"`
	// MatrixExpressions and PlainExpressions are the names that hold an expression, of the jobs
	// with a matrix and of those with none. A job whose name is no scalar is in no list and sets
	// Expressions: GitHub takes no such workflow file, so no run of it makes a check run.
	MatrixExpressions []string `json:"matrix_expressions,omitempty"`
	PlainExpressions  []string `json:"plain_expressions,omitempty"`
}

// ReadJobs reads the jobs of a workflow file (Jobs). A job's name is its `name:` where that is
// set, else its id, as GitHub names the job's check runs. A job has a matrix where its
// `strategy.matrix` is a mapping with a key, or an expression, which GitHub expands into legs when
// the run starts. A file that YAML cannot read into jobs is a problem of the file.
func ReadJobs(content []byte) Jobs {
	var workflow struct {
		Jobs map[string]struct {
			Name     yaml.Node `yaml:"name"`
			Strategy struct {
				Matrix yaml.Node `yaml:"matrix"`
			} `yaml:"strategy"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return Jobs{Problem: fmt.Sprintf("it does not read as a workflow file: %v", err)}
	}
	var jobs Jobs
	for id, job := range workflow.Jobs {
		name := id
		if node := YAMLValue(&job.Name); node.Kind != 0 && node.Tag != "!!null" {
			if node.Kind != yaml.ScalarNode {
				jobs.Expressions = true
				continue
			}
			name = node.Value
		}
		matrix := YAMLValue(&job.Strategy.Matrix)
		hasMatrix := matrix.Kind == yaml.MappingNode && len(matrix.Content) > 0 ||
			matrix.Kind == yaml.ScalarNode && matrix.Tag != "!!null" && matrix.Value != ""
		switch expression := strings.Contains(name, "${{"); {
		case expression && hasMatrix:
			jobs.Expressions = true
			jobs.MatrixExpressions = append(jobs.MatrixExpressions, name)
		case expression:
			jobs.Expressions = true
			jobs.PlainExpressions = append(jobs.PlainExpressions, name)
		case hasMatrix:
			jobs.Matrix = append(jobs.Matrix, name)
		default:
			jobs.Plain = append(jobs.Plain, name)
		}
	}
	// Sorted, so one file is read as one value whatever order the map gives its jobs in.
	for _, names := range [][]string{jobs.Matrix, jobs.Plain, jobs.MatrixExpressions, jobs.PlainExpressions} {
		slices.Sort(names)
	}
	return jobs
}

// expressionLegs is <P> where name, a job's name that holds an expression, is `<P> (`, a text that
// holds an expression, and `)`, and <P> holds none: the name up to the last " (" before its first
// expression. It is "" for a name of any other shape, and where <P> would be empty, so such a
// matrix job has no job name (fileJobs).
func expressionLegs(name string) string {
	before, _, found := strings.Cut(name, "${{")
	if !found || !strings.HasSuffix(name, ")") {
		return ""
	}
	at := strings.LastIndex(before, " (")
	if at <= 0 {
		return ""
	}
	return name[:at]
}

// matchesExpressions reports whether name matches pattern, a job's name that holds an expression,
// with each expression `${{ … }}` of it read as any text, the empty text among them: the literal
// parts of pattern, in order, are the whole of name but for what stands in for the expressions.
// An expression with no closing `}}` runs to the end of pattern.
func matchesExpressions(pattern, name string) bool {
	literals := expressionLiterals(pattern)
	first, last := literals[0], literals[len(literals)-1]
	if len(literals) == 1 {
		return name == first
	}
	if len(name) < len(first)+len(last) || !strings.HasPrefix(name, first) || !strings.HasSuffix(name, last) {
		return false
	}
	// Each middle literal at its first place after the one before it: where any place matches,
	// the first does too, since the text between two literals can be any text.
	rest := name[len(first) : len(name)-len(last)]
	for _, literal := range literals[1 : len(literals)-1] {
		at := strings.Index(rest, literal)
		if at < 0 {
			return false
		}
		rest = rest[at+len(literal):]
	}
	return true
}

// expressionLiterals is the literal text of pattern, a job's name, around and between its
// expressions: one more part than it holds expressions, each part empty where two expressions,
// or an expression and an end of the name, meet.
func expressionLiterals(pattern string) []string {
	var literals []string
	for {
		before, after, found := strings.Cut(pattern, "${{")
		literals = append(literals, before)
		if !found {
			return literals
		}
		_, pattern, found = strings.Cut(after, "}}")
		if !found {
			return append(literals, "")
		}
	}
}

// YAMLValue is the node an alias names, followed to the end, or node itself where it is no alias.
func YAMLValue(node *yaml.Node) *yaml.Node {
	for node.Kind == yaml.AliasNode && node.Alias != nil {
		node = node.Alias
	}
	return node
}

// LegOf reads name, a check run's name, as GitHub names the check run of one leg of a matrix job
// called job: the job's name, " (", the leg's matrix values, ")". The leg is all that the
// parentheses hold, a matrix value that holds parentheses of its own included; ok is false for any
// other name, for a job of no name, and for an empty leg, `<job> ()`, which
// specresults.Reads.JobOfCheckRun reads as no leg by its own rules. GitHub writes that shape for a
// job that is no leg too, one whose own name ends in parentheses, so the shape alone makes no
// check run a leg: JobOf takes it for one only where the workflow file the job ran declares a
// matrix job that makes it, an empty leg among them (anyLegOf), and
// specresults.Reads.JobOfCheckRun only where the file says so by its rules.
func LegOf(name, job string) (leg string, ok bool) {
	leg, ok = anyLegOf(name, job)
	return leg, ok && leg != ""
}

// anyLegOf is LegOf with the empty leg read as a leg too: R5 reads `<P> (<leg>)`, with <leg> any
// text, as a leg of a matrix job named <P> (fileJob.makes).
func anyLegOf(name, job string) (string, bool) {
	if job == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(name, job+" (")
	if !ok {
		return "", false
	}
	return strings.CutSuffix(rest, ")")
}

// fileJob is one job of a workflow file as JobOf reads it: its name, whether it has a matrix, and
// its job name, "" for a job that has none.
type fileJob struct {
	name    string
	matrix  bool
	jobName string
}

// fileJobs is every job of jobs, with its job name (R5): a job with no matrix whose name holds no
// expression, its name; a matrix job named <P>, <P>; a matrix job named `<P> (`, a text that holds
// an expression, and `)`, that <P> (expressionLegs); and no job name for any other job, a job with
// no matrix whose name holds an expression among them. They come in one order, the jobs with no
// matrix named plainly first, then the matrix jobs named plainly, then the matrix jobs and the
// jobs with no matrix named by an expression, each list sorted as ReadJobs sorts it.
func fileJobs(jobs Jobs) []fileJob {
	var all []fileJob
	for _, name := range jobs.Plain {
		all = append(all, fileJob{name: name, jobName: name})
	}
	for _, name := range jobs.Matrix {
		all = append(all, fileJob{name: name, matrix: true, jobName: name})
	}
	for _, name := range jobs.MatrixExpressions {
		all = append(all, fileJob{name: name, matrix: true, jobName: expressionLegs(name)})
	}
	for _, name := range jobs.PlainExpressions {
		all = append(all, fileJob{name: name})
	}
	return all
}

// makes reports whether job can make a check run named name (R5): a job with no matrix named
// exactly name; a matrix job of job name <P> where name is `<P> (<leg>)`, with <leg> any text for
// a job named <P> (anyLegOf), and matching the text in its name's parentheses, each expression
// read as any text, for one named `<P> (…)`; or a job with no matrix whose name holds an
// expression and literal text, spaces among it, where name matches that name, each expression
// read as any text. A job whose whole name is one expression is not counted: it could make any
// name, and ci.yaml names pr-title, private-names and ci-ok so.
func (job fileJob) makes(name string) bool {
	switch {
	case !strings.Contains(job.name, "${{"):
		if job.matrix {
			_, ok := anyLegOf(name, job.name)
			return ok
		}
		return name == job.name
	case job.matrix:
		return job.jobName != "" && matchesExpressions(job.name, name)
	default:
		return slices.ContainsFunc(expressionLiterals(job.name), func(literal string) bool { return literal != "" }) && matchesExpressions(job.name, name)
	}
}

// String names job in a refusal: its name quoted, and its kind.
func (job fileJob) String() string {
	if job.matrix {
		return fmt.Sprintf("the matrix job %q", job.name)
	}
	return fmt.Sprintf("the job with no matrix %q", job.name)
}

// TwoJobsError is JobOf's refusal of a name that does not say which job of the workflow file ran.
// With no Readings, Name is the name read in the file: two or more jobs of the file can make it,
// and Jobs names each of them. With Readings, Name is the whole check-run name, two of whose
// candidates read two different ways (JobOf). Readings then says what each candidate that a job
// can make reads as, a job or a refusal, in the order JobOf reads them, and Jobs names each job
// that can make one of them, once.
type TwoJobsError struct {
	Name     string
	Jobs     []string
	Readings []string
}

func (e *TwoJobsError) Error() string {
	if len(e.Readings) > 0 {
		return fmt.Sprintf("%q reads %d ways, %s, so it does not say which job ran",
			e.Name, len(e.Readings), strings.Join(e.Readings, " and "))
	}
	return fmt.Sprintf("%q can be made by %d jobs of the workflow file, %s, so it does not say which job ran",
		e.Name, len(e.Jobs), strings.Join(e.Jobs, " and "))
}

// SharedJobNameError is JobOf's refusal of a name that a job of the workflow file can make whose
// job name is the job name of another job of the file too, a matrix job one of them, so a check of
// that job name would take the results of both: Name is the name read in the file, JobName the
// job name, and Jobs names each job of that job name.
type SharedJobNameError struct {
	Name, JobName string
	Jobs          []string
}

func (e *SharedJobNameError) Error() string {
	return fmt.Sprintf("%q can be made by a job of the job name %q, which is the job name of %d jobs of the workflow file, %s, so it does not say which job ran",
		e.Name, e.JobName, len(e.Jobs), strings.Join(e.Jobs, " and "))
}

// JobOf is the job of the check run named checkRun (R5): the job a check's test part names, as
// jobs, the jobs of the workflow file the check run's job ran at the commit of it that ran, show
// it, or the error that says why the check run is no job's. The name is read as `<calling job> /
// <name>`, or as `<name>` alone for the check run of a job of the run's own file. <name> is the
// name of the job's check run in the innermost file the run called, the one the job ran, and all
// before it is the calling job, every job of the chain of calls, outermost first.
//
// A matrix value of a leg, and the name of a job in its file, can hold " / " too
// (CalledJobSeparator), so the name does not say at which " / " <name> starts. Each " / " of the
// name gives one candidate <name>, the text after it, and the whole name is one more; an empty
// text is no candidate. JobOf is not told whether jobs is the run's own file, so it splits the
// name of a job of the run's own file at each " / " too: where a job of that file makes the text
// after one, the name can map to the text before it, " / " and that job's job name. Each job of
// the file has a job name or none (fileJobs), and can make a candidate or not (fileJob.makes); a
// job named by one expression alone is counted nowhere.
//
// JobOf reads each candidate that a job of the file can make by the rule below, so each one gives
// a job name or a refusal. Where they all give the same outcome, that outcome stands: the first
// one's, the whole name first. Two outcomes are the same where the same jobs of the file make both
// candidates, and both map to one job name or both are refusals of one kind; two jobs of one name
// are two jobs. Where two candidates give different outcomes, the name maps to no job, with a
// *TwoJobsError that gives each reading: the name does not say which job a check names, whether
// one job or two make the candidates. Where no job can make any candidate, the name maps to no
// job, with an error of no type of this package.
//
// A candidate <name> maps to a job name where exactly one job can make it, and no other job of the
// file has its job name: that job name, in the check-run name in place of <name>, the whole name
// for a job with no matrix, and the name with ` (<leg>)` removed for a leg of a matrix job.
// Otherwise <name> is refused, and JobOf decides why in this order:
//
//   - where a job that can make <name> has a job name that another job of the file has too, and
//     a matrix job is one of the jobs of that job name, a *SharedJobNameError: a check of that
//     job name would take the results of each of them;
//   - else, where two or more jobs can make <name>, a *TwoJobsError: two jobs with no matrix of
//     one name among them, whose job name is the very name each makes;
//   - else, where the one job that can make <name> has no job name (a job with no matrix whose
//     name holds an expression), an error of no type of this package.
func JobOf(checkRun string, jobs Jobs) (string, error) {
	if jobs.Problem != "" {
		return "", fmt.Errorf("the workflow file does not say which jobs it holds: %s", jobs.Problem)
	}
	candidates := []string{checkRun}
	// Each byte is tried, since a " / " can start inside the one before it, as in "a / / b".
	for at := range len(checkRun) {
		if rest, ok := strings.CutPrefix(checkRun[at:], CalledJobSeparator); ok && rest != "" {
			candidates = append(candidates, rest)
		}
	}
	all := fileJobs(jobs)
	var readings []reading
	for _, candidate := range candidates {
		// Only an empty checkRun is an empty candidate: it stays one so that the refusal quotes it.
		if candidate == "" {
			continue
		}
		var makers []int
		for i, job := range all {
			if job.makes(candidate) {
				makers = append(makers, i)
			}
		}
		if len(makers) > 0 {
			job, err := judgeCandidate(checkRun, candidate, makers, all)
			readings = append(readings, reading{candidate: candidate, makers: makers, job: job, err: err})
		}
	}
	if len(readings) == 0 {
		quoted := make([]string, len(candidates))
		for i, candidate := range candidates {
			quoted[i] = fmt.Sprintf("%q", candidate)
		}
		return "", fmt.Errorf("no job of the workflow file can make a check run named %s", strings.Join(quoted, " or "))
	}
	first := readings[0]
	if !slices.ContainsFunc(readings, func(r reading) bool { return !r.sameOutcome(first) }) {
		return first.job, first.err
	}
	refusal := &TwoJobsError{Name: checkRun}
	var named []int
	for _, r := range readings {
		refusal.Readings = append(refusal.Readings, r.text(all))
		for _, maker := range r.makers {
			if !slices.Contains(named, maker) {
				named = append(named, maker)
				refusal.Jobs = append(refusal.Jobs, all[maker].String())
			}
		}
	}
	return "", refusal
}

// reading is what JobOf reads one candidate as: the jobs of the file that can make it, by their
// places in fileJobs, and the job name it maps to or its refusal (judgeCandidate).
type reading struct {
	candidate string
	makers    []int
	job       string
	err       error
}

// sameOutcome reports whether r and other give one outcome (JobOf): the same jobs make both, and
// both map to one job name or both are refused. The makers alone decide whether judgeCandidate
// maps a candidate and the kind of its refusal, so two refusals by the same jobs are of one kind.
func (r reading) sameOutcome(other reading) bool {
	return slices.Equal(r.makers, other.makers) && r.job == other.job
}

// text says what r reads as, for a *TwoJobsError's Readings: the job it maps to, with the one job
// that makes it, or its refusal.
func (r reading) text(all []fileJob) string {
	if r.err != nil {
		return fmt.Sprintf("%q refused (%v)", r.candidate, r.err)
	}
	return fmt.Sprintf("%q as the job %q (%s)", r.candidate, r.job, all[r.makers[0]])
}

// judgeCandidate is what JobOf reads candidate as, a candidate of checkRun that the jobs at makers,
// places in all, can make: the job name it maps to, or its refusal, by JobOf's rule for one
// candidate. makers holds at least one place.
func judgeCandidate(checkRun, candidate string, makers []int, all []fileJob) (string, error) {
	for _, maker := range makers {
		jobName := all[maker].jobName
		if jobName == "" {
			continue
		}
		var holders []string
		matrix := false
		for _, job := range all {
			if job.jobName == jobName {
				holders = append(holders, job.String())
				matrix = matrix || job.matrix
			}
		}
		if len(holders) > 1 && matrix {
			return "", &SharedJobNameError{Name: candidate, JobName: jobName, Jobs: holders}
		}
	}
	if len(makers) > 1 {
		named := make([]string, len(makers))
		for i, maker := range makers {
			named[i] = all[maker].String()
		}
		return "", &TwoJobsError{Name: candidate, Jobs: named}
	}
	maker := all[makers[0]]
	if maker.jobName == "" {
		return "", fmt.Errorf("%q can be made only by %s, whose name holds an expression, so it has no job name to map to", candidate, maker)
	}
	return checkRun[:len(checkRun)-len(candidate)] + maker.jobName, nil
}

// CICall is the `uses:` of the job of a caller workflow file that calls ci.yaml, as
// large-pr-lanes.yaml's job approval writes it.
const CICall = "./.github/workflows/ci.yaml"

// Caller is what a caller workflow file says of its job that calls ci.yaml (ReadCaller): Job, the
// name GitHub gives that job's check runs, its `name:` where it sets one and else its id; or
// Problem, why the file names no one such job.
type Caller struct {
	Job     string `json:"job,omitempty"`
	Problem string `json:"problem,omitempty"`
}

// ReadCaller reads content, the workflow file a run entered through, for its job whose `uses:` is
// CICall (R5). A file that YAML cannot read into jobs, that holds no such job or two, or whose
// such job is named by something a run evaluates (an expression, or a name that is no scalar) is
// a problem of the file: GitHub names the check runs of the jobs ci.yaml runs for that job
// `<its name> / …`, and no name of the file's own says which name that is.
func ReadCaller(content []byte) Caller {
	var workflow struct {
		Jobs map[string]struct {
			Name yaml.Node `yaml:"name"`
			Uses yaml.Node `yaml:"uses"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(content, &workflow); err != nil {
		return Caller{Problem: fmt.Sprintf("it does not read as a workflow file: %v", err)}
	}
	var callers []string
	for id, job := range workflow.Jobs {
		if uses := YAMLValue(&job.Uses); uses.Kind != yaml.ScalarNode || uses.Value != CICall {
			continue
		}
		name := id
		if node := YAMLValue(&job.Name); node.Kind != 0 && node.Tag != "!!null" {
			if node.Kind != yaml.ScalarNode || strings.Contains(node.Value, "${{") {
				return Caller{Problem: fmt.Sprintf("its job %q, which calls %s, is named by something a run evaluates", id, CICall)}
			}
			name = node.Value
		}
		callers = append(callers, name)
	}
	slices.Sort(callers)
	switch len(callers) {
	case 0:
		return Caller{Problem: fmt.Sprintf("no job of it calls %s", CICall)}
	case 1:
		return Caller{Job: callers[0]}
	}
	return Caller{Problem: fmt.Sprintf("%d jobs of it call %s, %q, so the name of a check run does not say which one ran it", len(callers), CICall, callers)}
}

// CalledName is the name that checkRun, the check run of a job of a run that entered through a
// caller workflow file whose job that calls ci.yaml is caller's (ReadCaller), as of
// large-pr-lanes.yaml's pull_request_review run (R5), has as the check run of a run of ci.yaml:
// checkRun with `<caller.Job> / ` removed from its start. A name that does not start so, or holds
// nothing after it, is an error, and so is every name where the caller file names no one job that
// calls ci.yaml.
func CalledName(checkRun string, caller Caller) (string, error) {
	if caller.Problem != "" {
		return "", fmt.Errorf("the caller workflow file does not say which of its jobs calls %s: %s", CICall, caller.Problem)
	}
	rest, ok := strings.CutPrefix(checkRun, caller.Job+CalledJobSeparator)
	if !ok || rest == "" {
		return "", fmt.Errorf("%q does not start with %q, the name of the caller workflow file's job that calls %s, and %q", checkRun, caller.Job, CICall, CalledJobSeparator)
	}
	return rest, nil
}

// JobOfCalled is the job of the check run named checkRun, of a job of a run that entered through a
// caller workflow file whose job that calls ci.yaml is caller's (R5): the name CalledName gives,
// mapped by JobOf with jobs, the jobs of the file the job ran, as the check run of a run of
// ci.yaml. So `approval / envoy-go / envoy-go (leg 3)` maps to `envoy-go / envoy-go`. A name
// CalledName refuses maps to no job, with CalledName's error.
func JobOfCalled(checkRun string, caller Caller, jobs Jobs) (string, error) {
	named, err := CalledName(checkRun, caller)
	if err != nil {
		return "", err
	}
	return JobOf(named, jobs)
}

// JobFlagsProblem is why the flags by which spec-check's checks and ci-report name the job whose
// checks they read do not name it one way, or "" where they do: --job, or --check-run-name with
// --workflow, and --caller-workflow only beside them. A run that names neither way reads as one
// with no --job. Each command prints the problem with its own prefix and usage.
func JobFlagsProblem(job, checkRun, workflow, callerWorkflow string) string {
	switch {
	case job != "" && (checkRun != "" || workflow != "" || callerWorkflow != ""):
		return "takes --job, or --check-run-name with --workflow, and not both"
	case job == "" && checkRun == "" && workflow == "" && callerWorkflow == "":
		return "--job is required"
	case checkRun == "" && workflow != "":
		return "--check-run-name is required with --workflow"
	case checkRun == "" && callerWorkflow != "":
		return "--check-run-name is required with --caller-workflow"
	case checkRun != "" && workflow == "":
		return "--workflow is required with --check-run-name"
	}
	return ""
}

// ReadWorkflowFile is the content of the workflow file at path, as a command's flag names it, and
// its absolute path. Its error reads "<path>: cannot be read: <why>", with path as given where it
// has no absolute form, and else the absolute path.
func ReadWorkflowFile(path string) ([]byte, string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, "", fmt.Errorf("%s: cannot be read: %w", path, err)
	}
	content, err := os.ReadFile(abs)
	if err != nil {
		return nil, "", fmt.Errorf("%s: cannot be read: %w", abs, err)
	}
	return content, abs, nil
}
