// Package checkrunjob reads the name of a GitHub check run as the job of a check of the spec files
// (R5 of the spec). JobOf maps the name of the check run of a job, with the jobs of the workflow
// file that job ran (ReadJobs), to the job a check's test part names, or to no job: it is R5's
// reading of the check run of a GitHub Actions token's job, which the results route judges that
// token's result by, and the reading by which spec-check and the reporter pick the checks of a
// check run's job. It is not the only reading of such a name: the result of a broker results
// token is judged by specresults.Reads.JobOfCheckRun, a second reading with rules of its own.
// JobOf refuses a name by which a check of one job would take the results of another: the name of
// two jobs with no matrix, and a leg of a matrix job whose name a job with no matrix has too. The
// package is also the one reader of a workflow file's jobs: package specresults judges the check
// run of a results token by what ReadJobs reads (specresults.Reads.JobOfCheckRun). It reads
// nothing of GitHub, of Postgres or of the API, so spec-check and the reporter, which pick the
// checks of a check run's job by it, take no more into their builds for it than the YAML library.
package checkrunjob

import (
	"fmt"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// CalledJobSeparator is what GitHub writes between the calling job's name and the called job's in
// the name of the check run of a job of a called (reusable) workflow.
const CalledJobSeparator = " / "

// Jobs is what a workflow file says of its jobs (ReadJobs): the name GitHub gives the check runs
// of each of its jobs, the job's `name:` where it sets one and else its id, among the names of the
// jobs with a matrix or among those of the jobs with none. A job whose name holds an expression
// (`${{`) is in neither, since the names of its check runs are known only once a run evaluates it.
// A list holds a name once for each job of that name, so JobOf and specresults see two jobs of one
// name. Problem, when set, is why the file says nothing of its jobs: it does not read as a
// workflow file, or, where its reader sets it, it is over a bound of that reader's.
type Jobs struct {
	Problem string   `json:"problem,omitempty"`
	Matrix  []string `json:"matrix,omitempty"`
	Plain   []string `json:"plain,omitempty"`
	// Expressions is whether a job of the file is named by something a run evaluates: its name
	// holds an expression, or is no scalar. The name of a check run such a job makes is known only
	// to that run, so no name of the file's own says which job made a given check run.
	Expressions bool `json:"expressions,omitempty"`
	// ExpressionLegs is <P> of each matrix job named `<P> (`, a text that holds an expression, and
	// `)`, where <P> holds none (expressionLegs): a run names each leg of such a job `<P> (<that
	// text, evaluated>)`, the shape GitHub gives a leg of a matrix job named <P>, so JobOf reads
	// such a check run as a leg of <P>. The job is in Matrix and Plain neither, and sets
	// Expressions.
	ExpressionLegs []string `json:"expression_legs,omitempty"`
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
		if strings.Contains(name, "${{") {
			jobs.Expressions = true
			if legs, ok := expressionLegs(name); ok && hasMatrix {
				jobs.ExpressionLegs = append(jobs.ExpressionLegs, legs)
			}
			continue
		}
		if hasMatrix {
			jobs.Matrix = append(jobs.Matrix, name)
		} else {
			jobs.Plain = append(jobs.Plain, name)
		}
	}
	// Sorted, so one file is read as one value whatever order the map gives its jobs in.
	slices.Sort(jobs.Matrix)
	slices.Sort(jobs.Plain)
	slices.Sort(jobs.ExpressionLegs)
	return jobs
}

// expressionLegs is <P> where name, a job's name that holds an expression, is `<P> (`, a text that
// holds an expression, and `)`, and <P> holds none: the name up to the last " (" before its first
// expression. ok is false for a name of any other shape, and where <P> would be empty.
func expressionLegs(name string) (string, bool) {
	before, _, found := strings.Cut(name, "${{")
	if !found || !strings.HasSuffix(name, ")") {
		return "", false
	}
	at := strings.LastIndex(before, " (")
	if at <= 0 {
		return "", false
	}
	return name[:at], true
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
// other name, and for a job of no name. GitHub writes that shape for a job that is no leg too, one
// whose own name ends in parentheses, so the shape alone makes no check run a leg: JobOf takes it
// for one only where the workflow file the job ran declares a matrix job that makes it, and
// specresults.Reads.JobOfCheckRun only where the file says so by its rules.
func LegOf(name, job string) (leg string, ok bool) {
	if job == "" {
		return "", false
	}
	rest, ok := strings.CutPrefix(name, job+" (")
	if !ok {
		return "", false
	}
	leg, ok = strings.CutSuffix(rest, ")")
	return leg, ok && leg != ""
}

// JobOf is the job of the check run named checkRun (R5): the job a check's test part names, as
// jobs, the jobs of the workflow file the check run's job ran at the commit of it that ran, show
// it, or the error that says why the check run is no job's. The name is read as `<calling job> /
// <name>`, cut at its last " / " (CalledJobSeparator), or as `<name>` alone where it holds no
// " / ", the check run of a job of the run's own file. The file is the innermost one the run
// called, the one the job ran, so <name> is the name of the job's check run in it, and all before
// it is the calling job, every job of the chain of calls, outermost first. Then, in this order:
//
//   - where a job of the file with no matrix is named exactly <name>, the job is the whole name,
//     and where a second job of the file with no matrix is named <name> too, the name is no job's;
//   - where <name> is `<P> (<leg>)` (LegOf) and the file declares a matrix job named <P>, or named
//     `<P> (`, a text that holds an expression, and `)` (Jobs.ExpressionLegs), the job is the
//     whole name with ` (<leg>)` removed, and where a job of the file with no matrix is named <P>
//     too, the name is no job's;
//   - else the name is no job's.
//
// Two jobs with no matrix of one name make check runs of one name, and a leg of a matrix job <P>
// beside a job with no matrix named <P> maps to the name of that job's own check run: either
// would give a check of one job the results of the other, so neither name says which job ran. A
// name that reads as a leg of two matrix jobs of two names <P> does not say which job ran either,
// and is no job's. The cut at the last " / " reads the name right only where neither the name of
// the job's check run in its file nor a matrix value its leg's name carries holds " / ".
func JobOf(checkRun string, jobs Jobs) (string, error) {
	if jobs.Problem != "" {
		return "", fmt.Errorf("the workflow file does not say which jobs it holds: %s", jobs.Problem)
	}
	name := checkRun
	if at := strings.LastIndex(checkRun, CalledJobSeparator); at >= 0 {
		name = checkRun[at+len(CalledJobSeparator):]
	}
	plain := 0
	for _, plainJob := range jobs.Plain {
		if plainJob == name {
			plain++
		}
	}
	if plain > 1 {
		return "", fmt.Errorf("%q is the name of %d jobs with no matrix of the workflow file, so it does not say which job ran", name, plain)
	}
	if plain == 1 {
		return checkRun, nil
	}
	group := ""
	for _, matrixJobs := range [][]string{jobs.Matrix, jobs.ExpressionLegs} {
		for _, matrixJob := range matrixJobs {
			if _, ok := LegOf(name, matrixJob); !ok || matrixJob == group {
				continue
			}
			if group != "" {
				return "", fmt.Errorf("%q reads as a leg of %q and as a leg of %q, two matrix jobs of the workflow file, so it does not say which job ran", name, group, matrixJob)
			}
			group = matrixJob
		}
	}
	if group == "" {
		return "", fmt.Errorf("no job with no matrix in the workflow file is named %q, and no matrix job of it makes a leg of that name", name)
	}
	if slices.Contains(jobs.Plain, group) {
		return "", fmt.Errorf("%q reads as a leg of %q, a matrix job of the workflow file, and a job with no matrix of it is named %q too, so the leg would map to that job's name and it does not say which job ran", name, group, group)
	}
	return checkRun[:len(checkRun)-len(name)] + group, nil
}
