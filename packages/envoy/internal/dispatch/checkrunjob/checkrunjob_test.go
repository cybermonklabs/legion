package checkrunjob

//ci:reads .github/workflows/ci-job-envoy-go.yaml envoyGoJobs reads it under ../../../../.., the workflow file of the rows of TestJobOfReadsTheEnvoyGoFile, TestAStripOfEveryNameFailsTheAloneRow and TestJobOfCalledReadsLargePRLanes
//ci:reads .github/workflows/large-pr-lanes.yaml repositoryFile reads it under ../../../../.., the caller file of TestJobOfCalledReadsLargePRLanes
//ci:reads .github/workflows/ci.yaml repositoryFile reads it under ../../../../.., the workflow file of TestJobOfReadsCIYamlBesideItsJobsNamedByAnExpression
//ci:builds packages/envoy/internal/dispatch/checkrunjob . TestCheckrunjobReachesNoStore go list -deps .

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// row is one check run's name and the job JobOf must map it to, "" for no job.
type row struct{ checkRun, job string }

// mismatches is a line for each row of rows that jobOf, given jobs, maps otherwise than the row
// says, each line starting with the row's check run name quoted.
func mismatches(rows []row, jobs Jobs, jobOf func(string, Jobs) (string, error)) []string {
	var wrong []string
	for _, r := range rows {
		job, err := jobOf(r.checkRun, jobs)
		if job != r.job || (err == nil) != (r.job != "") {
			wrong = append(wrong, fmt.Sprintf("%q maps to %q, error %v; want %q", r.checkRun, job, err, r.job))
		}
	}
	return wrong
}

// expectRows fails the test for each row JobOf maps otherwise over the workflow file yaml.
func expectRows(t *testing.T, yaml string, rows []row) {
	t.Helper()
	jobs := ReadJobs([]byte(yaml))
	if jobs.Problem != "" {
		t.Fatalf("the workflow file does not read: %s", jobs.Problem)
	}
	for _, wrong := range mismatches(rows, jobs, JobOf) {
		t.Error(wrong)
	}
}

// repositoryFile is the file at path of the repository, read from the repository root.
func repositoryFile(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", filepath.FromSlash(path)))
	if err != nil {
		t.Fatal(err)
	}
	return content
}

// envoyGoJobs is the jobs of the repository's own .github/workflows/ci-job-envoy-go.yaml, read
// from the repository root: its one matrix job is named `envoy-go (leg ${{ matrix.leg }})`, and
// `envoy-go (alone share)` is one of its jobs with no matrix. No matrix job named plainly or job
// with no matrix named `envoy-go` may be present. It fails the test, naming the file, where the
// file no longer holds what the rows lean on.
func envoyGoJobs(t *testing.T) Jobs {
	t.Helper()
	const path = ".github/workflows/ci-job-envoy-go.yaml"
	jobs := ReadJobs(repositoryFile(t, path))
	if jobs.Problem != "" || !slices.Equal(jobs.MatrixExpressions, []string{"envoy-go (leg ${{ matrix.leg }})"}) || len(jobs.Matrix) != 0 ||
		!slices.Contains(jobs.Plain, "envoy-go (alone share)") || slices.Contains(jobs.Plain, "envoy-go") {
		t.Fatalf("%s reads as %+v: want its one matrix job named envoy-go (leg ${{ matrix.leg }}), no matrix jobs named plainly, and envoy-go (alone share) and no envoy-go among its jobs with no matrix", path, jobs)
	}
	return jobs
}

// envoyGoRows are R5's examples over ci-job-envoy-go.yaml (Verification's c-r-signin), the name
// of its leg in large-pr-lanes.yaml's run, where `approval` calls ci.yaml and ci.yaml's job
// `envoy-go` calls the file, and names in parentheses that no matrix job of the file makes.
var envoyGoRows = []row{
	{"envoy-go / envoy-go (leg 3)", "envoy-go / envoy-go"},
	{"envoy-go / envoy-go (alone share)", "envoy-go / envoy-go (alone share)"},
	{"envoy-go / envoy-go (natslive share)", "envoy-go / envoy-go (natslive share)"},
	{"approval / envoy-go / envoy-go (leg 3)", "approval / envoy-go / envoy-go"},
	{"envoy-go / envoy-go-race (leg 3)", ""},
	{"envoy-go / lint (leg 3)", ""},
	// The matrix job's name holds the leg, so it makes no check run of its bare name.
	{"envoy-go / envoy-go", ""},
}

// R5's three steps over the repository's own ci-job-envoy-go.yaml: a leg of the matrix job named
// by an expression maps to the job without its leg, a job with no matrix whose name ends in
// parentheses maps to itself, a calling chain of two jobs is kept whole before the job's own name,
// and a name in parentheses that no matrix job of the file makes maps to no job.
func TestJobOfReadsTheEnvoyGoFile(t *testing.T) {
	t.Parallel()
	jobs := envoyGoJobs(t)
	for _, wrong := range mismatches(envoyGoRows, jobs, JobOf) {
		t.Error(wrong)
	}
	if _, err := JobOf("envoy-go / lint (leg 3)", jobs); err == nil || !strings.Contains(err.Error(), `"lint (leg 3)"`) {
		t.Errorf("the refusal %v names no part of the name read in the file, \"lint (leg 3)\"", err)
	}
}

// stripEveryName is a reading of R5 that the rows must refuse: it takes the parentheses off the
// end of every check run's name, whatever the workflow file declares.
func stripEveryName(checkRun string, _ Jobs) (string, error) {
	if at := strings.LastIndex(checkRun, " ("); at > 0 && strings.HasSuffix(checkRun, ")") {
		return checkRun[:at], nil
	}
	return checkRun, nil
}

// The rows of TestJobOfReadsTheEnvoyGoFile tell R5's rule from a strip of every name's
// parentheses: stripEveryName maps envoy-go / envoy-go (alone share), a job with no matrix, to
// envoy-go / envoy-go, and the rows fail it there. Rows that it passed would not show that a job
// with no matrix whose name ends in parentheses is its own job, which no leg of the matrix job
// envoy-go (leg ${{ matrix.leg }}) can make.
func TestAStripOfEveryNameFailsTheAloneRow(t *testing.T) {
	t.Parallel()
	wrong := mismatches(envoyGoRows, envoyGoJobs(t), stripEveryName)
	if !slices.ContainsFunc(wrong, func(line string) bool { return strings.HasPrefix(line, `"envoy-go / envoy-go (alone share)" `) }) {
		t.Errorf("the rows pass a strip of every name at envoy-go / envoy-go (alone share); it fails only %q", wrong)
	}
}

// The three kinds of JobOf's refusal (JobOf's doc): two jobs of one job name, a matrix job one of
// them; two or more jobs that can make the name; and no job, or one with no job name.
const (
	sharedJobName = "two jobs of one job name"
	twoJobs       = "two jobs can make it"
	noJob         = "no job"
)

// refusal is one check run's name that JobOf must map to no job, and the kind of its refusal.
type refusal struct{ checkRun, kind string }

// refusalKind is the kind of err, JobOf's refusal: its type, a *SharedJobNameError or a
// *TwoJobsError, and noJob for any other error.
func refusalKind(err error) string {
	var shared *SharedJobNameError
	var two *TwoJobsError
	switch {
	case errors.As(err, &shared):
		return sharedJobName
	case errors.As(err, &two):
		return twoJobs
	}
	return noJob
}

// refusalMismatches is a line for each row of rows that jobOf, given jobs, maps to a job or
// refuses with another kind than the row says, each line starting with the row's name quoted.
func refusalMismatches(rows []refusal, jobs Jobs, jobOf func(string, Jobs) (string, error)) []string {
	var wrong []string
	for _, r := range rows {
		job, err := jobOf(r.checkRun, jobs)
		if job != "" || err == nil || refusalKind(err) != r.kind {
			wrong = append(wrong, fmt.Sprintf("%q maps to %q, error %v (%s); want no job, refused as %s", r.checkRun, job, err, refusalKind(err), r.kind))
		}
	}
	return wrong
}

// ruleFile is one workflow file of the rows of R5's rule: the names JobOf must refuse, each with
// its kind, and the names it must map, each to its job.
type ruleFile struct {
	shape   string
	yaml    string
	refused []refusal
	mapped  []row
}

// twoJobsFiles are Verification's four shapes of a name that two jobs of the file can make, each
// beside a name that one of them alone makes, where there is one.
var twoJobsFiles = []ruleFile{
	{
		shape: "a job with no matrix named build (linux) beside the matrix job build",
		yaml: `
jobs:
  build:
    strategy:
      matrix:
        os: [linux, darwin]
  build-linux:
    name: build (linux)
`,
		refused: []refusal{{"build (linux)", twoJobs}, {"ci / build (linux)", twoJobs}},
		mapped:  []row{{"ci / build (darwin)", "ci / build"}},
	},
	{
		shape: "a job with no matrix named envoy-go (leg 3) beside envoy-go (leg ${{ matrix.leg }})",
		yaml: `
jobs:
  envoy-go-legs:
    name: envoy-go (leg ${{ matrix.leg }})
    strategy:
      matrix:
        leg: [1, 2, 3]
  envoy-go-three:
    name: envoy-go (leg 3)
  envoy-go-alone:
    name: envoy-go (alone)
`,
		refused: []refusal{{"envoy-go / envoy-go (leg 3)", twoJobs}},
		mapped:  []row{{"envoy-go / envoy-go (leg 2)", "envoy-go / envoy-go"}, {"envoy-go / envoy-go (alone)", "envoy-go / envoy-go (alone)"}},
	},
	{
		shape: "a job with no matrix named build (${{ github.event_name }}) beside the matrix job build",
		yaml: `
jobs:
  build:
    strategy:
      matrix:
        os: [linux, darwin]
  build-by-event:
    name: build (${{ github.event_name }})
`,
		refused: []refusal{{"build (pull_request)", twoJobs}, {"build (linux)", twoJobs}},
	},
	{
		shape: "two jobs with no matrix of one name",
		yaml: `
jobs:
  lint:
    runs-on: ubuntu-24.04
  lint-again:
    name: lint
    runs-on: ubuntu-24.04
  test:
    runs-on: ubuntu-24.04
`,
		refused: []refusal{{"lint", twoJobs}, {"ci / lint", twoJobs}},
		mapped:  []row{{"test", "test"}},
	},
}

// sharedJobNameFiles are Verification's three shapes of two jobs of one job name, a matrix job one
// of them, where every name either can make is refused, and the shape of a matrix job <P> beside a
// matrix job `<P> (<text> ${{ … }})`, whose names the first alone can make are refused too.
var sharedJobNameFiles = []ruleFile{
	{
		shape: "a matrix job build beside a job with no matrix named build",
		yaml: `
jobs:
  build:
    strategy:
      matrix:
        os: [linux, darwin]
  build-alone:
    name: build
  lint:
    runs-on: ubuntu-24.04
`,
		refused: []refusal{{"build (linux)", sharedJobName}, {"build", sharedJobName}, {"ci / build", sharedJobName}},
		mapped:  []row{{"ci / lint", "ci / lint"}},
	},
	{
		shape: "a matrix job build beside a matrix job build (${{ matrix.os }})",
		yaml: `
jobs:
  build:
    strategy:
      matrix:
        arch: [amd64, arm64]
  build-os:
    name: build (${{ matrix.os }})
    strategy:
      matrix:
        os: [linux, darwin]
`,
		refused: []refusal{{"build (linux)", sharedJobName}, {"ci / build (amd64)", sharedJobName}},
	},
	{
		shape: "a job with no matrix named formal-models beside the matrix job formal-models (${{ matrix.model.id }}), as the removed ci-job-formal-models.yaml had them",
		yaml: `
on:
  workflow_call:
jobs:
  formal-models:
    runs-on: ubuntu-24.04-arm
  formal-models-legs:
    needs: formal-models
    name: formal-models (${{ matrix.model.id }})
    strategy:
      matrix:
        model: ${{ fromJSON(needs.formal-models.outputs.models) }}
`,
		refused: []refusal{{"formal-models / formal-models", sharedJobName}, {"formal-models / formal-models (fixture-simulate)", sharedJobName}},
	},
	{
		shape: "a matrix job a beside a matrix job a (n ${{ matrix.n }}) and a matrix job a (b)",
		yaml: `
jobs:
  a:
    strategy:
      matrix:
        x: [1]
  ab:
    name: a (b)
    strategy:
      matrix:
        x: [1]
  a-by-expression:
    name: a (n ${{ matrix.n }})
    strategy:
      matrix:
        n: [1]
`,
		refused: []refusal{{"a (n 1)", sharedJobName}, {"a (b)", sharedJobName}, {"a (b) (c)", sharedJobName}},
	},
}

// expectRuleFiles fails the test for each row of files that JobOf answers otherwise.
func expectRuleFiles(t *testing.T, files []ruleFile) {
	t.Helper()
	for _, file := range files {
		jobs := ReadJobs([]byte(file.yaml))
		if jobs.Problem != "" {
			t.Fatalf("%s: the workflow file does not read: %s", file.shape, jobs.Problem)
		}
		for _, wrong := range slices.Concat(refusalMismatches(file.refused, jobs, JobOf), mismatches(file.mapped, jobs, JobOf)) {
			t.Errorf("%s: %s", file.shape, wrong)
		}
	}
}

// R5's rule refuses a name that two or more jobs of the file can make, whatever their job names:
// in each of Verification's four shapes, the refusal is a *TwoJobsError that names both jobs, and
// a name one of them alone makes still maps.
func TestJobOfRefusesANameTwoJobsCanMake(t *testing.T) {
	t.Parallel()
	expectRuleFiles(t, twoJobsFiles)
	_, err := JobOf("ci / build (linux)", ReadJobs([]byte(twoJobsFiles[0].yaml)))
	if want := `"build (linux)" can be made by 2 jobs of the workflow file, the job with no matrix "build (linux)" and the matrix job "build", so it does not say which job ran`; err == nil || err.Error() != want {
		t.Errorf("JobOf(ci / build (linux)) refuses with %v; want %q", err, want)
	}
}

// R5's rule refuses each name of a job whose job name another job of the file has, a matrix job
// one of the two: in each of Verification's three shapes, and where a matrix job <P> beside a
// matrix job `<P> (n ${{ … }})` alone makes the name, the refusal is a *SharedJobNameError that
// names the job name and both jobs, ahead of the refusal of two jobs that can make it.
func TestJobOfRefusesANameOfAJobNameOfTwoJobs(t *testing.T) {
	t.Parallel()
	expectRuleFiles(t, sharedJobNameFiles)
	_, err := JobOf("formal-models / formal-models (fixture-simulate)", ReadJobs([]byte(sharedJobNameFiles[2].yaml)))
	if want := `"formal-models (fixture-simulate)" can be made by a job of the job name "formal-models", which is the job name of 2 jobs of the workflow file, the job with no matrix "formal-models" and the matrix job "formal-models (${{ matrix.model.id }})", so it does not say which job ran`; err == nil || err.Error() != want {
		t.Errorf("JobOf(formal-models / formal-models (fixture-simulate)) refuses with %v; want %q", err, want)
	}
}

// slashedLegFile is a workflow file whose matrix job build has legs whose matrix value holds
// " / ", beside a job with no matrix, lint.
const slashedLegFile = `
jobs:
  build:
    strategy:
      matrix:
        target: [linux / arm64, linux / amd64]
  lint:
    runs-on: ubuntu-24.04
`

// slashedLegRows are names of the legs of slashedLegFile's build, of a run of the file and of runs
// that call it, of its lint, and names that no job of the file makes.
var slashedLegRows = []row{
	{"push / build (linux / arm64)", "push / build"},
	{"build (linux / arm64)", "build"},
	{"approval / push / build (linux / amd64)", "approval / push / build"},
	{"push / lint", "push / lint"},
	{"push / build", ""},
	{"push / lint (linux / arm64)", ""},
}

// A matrix value can hold " / ", and GitHub writes it in its leg's name: of the candidates JobOf
// reads, one at each " / " and the whole name, only the one that starts at the leg's job is a
// name a job of the file makes, so the leg maps to its job, each calling job kept whole before it.
func TestJobOfReadsALegWhoseMatrixValueHoldsTheSeparator(t *testing.T) {
	t.Parallel()
	expectRows(t, slashedLegFile, slashedLegRows)
}

// twoCutsFiles are two shapes of a name two of whose candidates each count: a job with no matrix
// named a / b beside a job with no matrix named b, and a job with no matrix named p / q, whose job
// name the matrix job p / q has too, beside a job with no matrix named q.
var twoCutsFiles = []ruleFile{
	{
		shape: "a job with no matrix named a / b beside a job with no matrix named b",
		yaml: `
jobs:
  ab:
    name: a / b
  b:
    runs-on: ubuntu-24.04
  cd:
    name: c / d
`,
		refused: []refusal{{"ci / a / b", twoJobs}, {"a / b", twoJobs}},
		mapped:  []row{{"ci / b", "ci / b"}, {"b", "b"}, {"c / d", "c / d"}, {"ci / c / d", "ci / c / d"}},
	},
	{
		// Alone, the candidate p / q is refused as a *SharedJobNameError, as p / q (linux) is, and
		// the candidate q maps to the job q, as ci / q does. In p / q the two give two outcomes, so
		// the name is refused as two jobs and does not map to q.
		shape: "a job with no matrix named p / q, whose job name the matrix job p / q has too, beside a job with no matrix named q",
		yaml: `
jobs:
  pq-legs:
    name: p / q
    strategy:
      matrix:
        os: [linux, darwin]
  pq:
    name: p / q
  q:
    runs-on: ubuntu-24.04
`,
		refused: []refusal{{"p / q", twoJobs}, {"ci / p / q", twoJobs}, {"p / q (linux)", sharedJobName}},
		mapped:  []row{{"ci / q", "ci / q"}},
	},
}

// A name two of whose candidates give two outcomes is refused as a *TwoJobsError that names each
// reading, even where one candidate alone would map or be refused another way: the name does not
// say which job ran. A name of which one candidate counts still maps, the name of a job whose own
// name holds " / " among them.
func TestJobOfRefusesANameTwoCandidatesGiveToTwoJobs(t *testing.T) {
	t.Parallel()
	expectRuleFiles(t, twoCutsFiles)
	_, err := JobOf("ci / a / b", ReadJobs([]byte(twoCutsFiles[0].yaml)))
	if want := `"ci / a / b" reads 2 ways, "a / b" as the job "ci / a / b" (the job with no matrix "a / b") and "b" as the job "ci / a / b" (the job with no matrix "b"), so it does not say which job ran`; err == nil || err.Error() != want {
		t.Errorf("JobOf(ci / a / b) refuses with %v; want %q", err, want)
	}
}

// oneJobTwoWaysFile is a workflow file whose one matrix job, build, can make
// `build (a) / build (b)` under two of its candidates: the whole name, a leg whose matrix value
// is `a) / build (b`, which maps to build, and `build (b)`, a leg of a run that `build (a)` calls,
// which maps to `build (a) / build`.
const oneJobTwoWaysFile = `
jobs:
  build:
    strategy:
      matrix:
        os: [linux, darwin]
`

// A name that one job makes under two candidates, each mapping to another job name, reads two
// ways, so it does not say which job a check names: it is refused as two jobs, and the refusal
// gives both readings and names the one job once. A leg of a run that calls the file still maps.
func TestJobOfRefusesANameOneJobMapsTwoWays(t *testing.T) {
	t.Parallel()
	expectRuleFiles(t, []ruleFile{{
		shape:   "the matrix job build, whose legs' matrix values can hold \" / \" and parentheses",
		yaml:    oneJobTwoWaysFile,
		refused: []refusal{{"build (a) / build (b)", twoJobs}},
		mapped:  []row{{"push / build (linux)", "push / build"}},
	}})
	_, err := JobOf("build (a) / build (b)", ReadJobs([]byte(oneJobTwoWaysFile)))
	var two *TwoJobsError
	if !errors.As(err, &two) {
		t.Fatalf("JobOf(build (a) / build (b)) refuses with %v; want a *TwoJobsError", err)
	}
	if len(two.Readings) != 2 || !slices.Equal(two.Jobs, []string{`the matrix job "build"`}) {
		t.Errorf("JobOf(build (a) / build (b)) refuses with the readings %q and the jobs %q; want 2 readings and the matrix job build once", two.Readings, two.Jobs)
	}
}

// lastCut is a reading of R5 that the rows must refuse: it cuts the name at its last " / " alone,
// and maps the text after it as JobOf maps a name that holds no " / ".
func lastCut(checkRun string, jobs Jobs) (string, error) {
	at := strings.LastIndex(checkRun, CalledJobSeparator)
	if at < 0 {
		return JobOf(checkRun, jobs)
	}
	job, err := JobOf(checkRun[at+len(CalledJobSeparator):], jobs)
	if err != nil {
		return "", err
	}
	return checkRun[:at+len(CalledJobSeparator)] + job, nil
}

// The rows of TestJobOfReadsALegWhoseMatrixValueHoldsTheSeparator and
// TestJobOfRefusesANameTwoCandidatesGiveToTwoJobs tell R5's candidates from a cut at the last
// " / " alone: lastCut reads push / build (linux / arm64) as arm64), which no job makes, and maps
// ci / a / b and p / q to a job by b and q alone, and the rows fail it there. Rows that it passed
// would not show that a leg whose matrix value holds " / " maps to its job, nor that a name two
// candidates give to two jobs is refused.
func TestALastCutFailsTheRowsOfEveryCandidate(t *testing.T) {
	t.Parallel()
	fails := func(wrong []string, start string) bool {
		return slices.ContainsFunc(wrong, func(line string) bool { return strings.HasPrefix(line, start) })
	}
	if wrong := mismatches(slashedLegRows, ReadJobs([]byte(slashedLegFile)), lastCut); !fails(wrong, `"push / build (linux / arm64)" `) {
		t.Errorf("the rows pass a last cut at push / build (linux / arm64); it fails only %q", wrong)
	}
	for i, start := range []string{`"ci / a / b" maps to "ci / a / b", error <nil>`, `"p / q" maps to "p / q", error <nil>`} {
		file := twoCutsFiles[i]
		if wrong := refusalMismatches(file.refused, ReadJobs([]byte(file.yaml)), lastCut); !fails(wrong, start) {
			t.Errorf("%s: the rows pass a last cut where it maps a name to a job (%s); it fails only %q", file.shape, start, wrong)
		}
	}
}

// A matrix job named plainly <P>, with no expression in its name: GitHub names each leg
// `<P> (<matrix values>)`, which maps to <P>, any text in the parentheses, the empty text among
// it, and the matrix job makes no check run of its bare name. A name with no " / " is a job of
// the run's own file, and one with it keeps its calling job.
func TestJobOfReadsALegOfAMatrixJobNamedPlainly(t *testing.T) {
	t.Parallel()
	expectRows(t, `
on: push
jobs:
  build:
    strategy:
      matrix:
        os: [linux, darwin]
    runs-on: ubuntu-24.04
  lint:
    runs-on: ubuntu-24.04
`, []row{
		{"build (linux)", "build"},
		{"build (x)", "build"},
		{"ci / build (darwin, 2)", "ci / build"},
		{"lint", "lint"},
		{"ci / lint", "ci / lint"},
		{"build", ""},
		{"ci / build", ""},
		{"build ()", "build"},
		{"lint (x)", ""},
		{"test", ""},
	})
}

// A job with no `name:` is named by its key: these rows hold a called file whose two jobs have no
// `name:`, a job with no matrix and a matrix job. GitHub names the check run of the job with no
// matrix `<caller> / <key>`, which maps to itself, and a leg of the matrix job `<caller> / <key>
// (<value>)`, which maps to `<caller> / <key>`. The matrix job's key with no leg makes no check
// run, and the job with no matrix makes no leg, so neither name is a job's.
func TestJobOfNamesAJobWithNoNameByItsKey(t *testing.T) {
	t.Parallel()
	expectRows(t, `
on:
  workflow_call:
jobs:
  model-fixture:
    runs-on: ubuntu-24.04-arm
  formal-models-deep:
    runs-on: ubuntu-24.04-arm
    strategy:
      fail-fast: false
      matrix:
        model: [fixture-simulate, fixture-tlc, airlock-fuzz]
`, []row{
		{"model-fixture / model-fixture", "model-fixture / model-fixture"},
		{"formal-models-deep / formal-models-deep (fixture-simulate)", "formal-models-deep / formal-models-deep"},
		{"formal-models-deep / formal-models-deep (airlock-fuzz)", "formal-models-deep / formal-models-deep"},
		{"formal-models-deep / formal-models-deep", ""},
		{"model-fixture / model-fixture (fixture-simulate)", ""},
	})
}

// A leg's name is read as a leg only of a job with a matrix: a job with no matrix whose name is
// <P>, " (", an expression and ")" makes check runs of that shape too, which are no legs, and it
// has no job name, so a name it alone makes maps to no job, saying so. The expression may sit
// after text in the parentheses, and a matrix job named by an expression of another shape has no
// job name and makes no name of any <P>.
func TestJobOfReadsALegOfAMatrixJobNamedByAnExpression(t *testing.T) {
	t.Parallel()
	const yaml = `
jobs:
  models:
    name: formal-models (${{ matrix.model.id }})
    strategy:
      matrix:
        model:
          - id: raft
  rounds:
    name: ${{ matrix.lane }} lane, round ${{ matrix.round }}
    strategy:
      matrix: ${{ fromJSON(inputs.rounds) }}
  deploy:
    name: deploy (${{ inputs.environment }})
    runs-on: ubuntu-24.04
`
	expectRows(t, yaml, []row{
		{"formal-models (raft)", "formal-models"},
		{"ci / formal-models (raft, 2)", "ci / formal-models"},
		{"deploy (production)", ""},
		{"fast lane, round 2", ""},
		{"fast lane (2)", ""},
	})
	_, err := JobOf("deploy (production)", ReadJobs([]byte(yaml)))
	if want := `"deploy (production)" can be made only by the job with no matrix "deploy (${{ inputs.environment }})", whose name holds an expression, so it has no job name to map to`; err == nil || err.Error() != want || refusalKind(err) != noJob {
		t.Errorf("JobOf(deploy (production)) refuses with %v; want %q", err, want)
	}
}

// A job with no matrix whose name holds expressions and literal text that is a space alone,
// `${{ a }} ${{ b }}`, is counted, as R5 counts every such name with literal text: it can make
// `x y`, so beside a job with no matrix named x y that name has two makers, and maps to no job.
func TestJobOfCountsANameWhoseLiteralTextIsASpace(t *testing.T) {
	t.Parallel()
	file := ruleFile{
		shape: "a job with no matrix named ${{ a }} ${{ b }} beside a job with no matrix named x y",
		yaml: `
jobs:
  spaced:
    name: ${{ a }} ${{ b }}
    runs-on: ubuntu-24.04
  xy:
    name: x y
    runs-on: ubuntu-24.04
`,
		refused: []refusal{{"x y", twoJobs}},
	}
	expectRuleFiles(t, []ruleFile{file})
	_, err := JobOf("x y", ReadJobs([]byte(file.yaml)))
	if want := `"x y" can be made by 2 jobs of the workflow file, the job with no matrix "x y" and the job with no matrix "${{ a }} ${{ b }}", so it does not say which job ran`; err == nil || err.Error() != want {
		t.Errorf("JobOf(x y) refuses with %v; want %q", err, want)
	}
}

// ci.yaml names three jobs by one expression alone, pr-title, private-names and ci-ok, each of
// which could make any name: they are counted nowhere, so the repository's own ci.yaml, read whole,
// still maps its jobs of no matrix to themselves.
func TestJobOfReadsCIYamlBesideItsJobsNamedByAnExpression(t *testing.T) {
	t.Parallel()
	jobs := ReadJobs(repositoryFile(t, ".github/workflows/ci.yaml"))
	if jobs.Problem != "" || len(jobs.PlainExpressions) < 3 {
		t.Fatalf(".github/workflows/ci.yaml reads as %+v: want its jobs pr-title, private-names and ci-ok named by an expression", jobs)
	}
	for _, name := range jobs.PlainExpressions {
		if !strings.HasPrefix(name, "${{") || !strings.HasSuffix(name, "}}") {
			t.Fatalf(".github/workflows/ci.yaml names a job %q: want each of its expression names one expression alone", name)
		}
	}
	for _, wrong := range mismatches(ciYamlRows, jobs, JobOf) {
		t.Error(wrong)
	}
}

// ciYamlRows are Verification's names of ci.yaml's own jobs.
var ciYamlRows = []row{
	{"changes", "changes"},
	{"priority-conflicts", "priority-conflicts"},
	{"changelog-fragments", "changelog-fragments"},
	{"cancel-started", "cancel-started"},
}

// A file that does not read as a workflow file maps every name to no job, and says why.
func TestJobOfReadsNoJobOfAFileThatIsNoWorkflow(t *testing.T) {
	t.Parallel()
	jobs := ReadJobs([]byte("jobs: [\n"))
	job, err := JobOf("lint", jobs)
	if job != "" || err == nil || !strings.Contains(err.Error(), "it does not read as a workflow file") {
		t.Errorf("JobOf over a file that is no YAML = %q, %v; want no job and the file's problem", job, err)
	}
}

// JobOfCalled over the repository's own large-pr-lanes.yaml, whose job approval calls ci.yaml,
// and ci-job-envoy-go.yaml, the file ci.yaml's envoy-go calls: a check run of its
// pull_request_review run maps as a check run of a run of ci.yaml, after `approval / `, and a name
// that does not start so maps to no job, the name of a run of ci.yaml itself among them.
func TestJobOfCalledReadsLargePRLanes(t *testing.T) {
	t.Parallel()
	caller := ReadCaller(repositoryFile(t, ".github/workflows/large-pr-lanes.yaml"))
	if caller != (Caller{Job: "approval"}) {
		t.Fatalf(".github/workflows/large-pr-lanes.yaml reads as %+v: want its job approval, which calls %s", caller, CICall)
	}
	jobs := envoyGoJobs(t)
	for _, r := range []row{
		{"approval / envoy-go / envoy-go (leg 3)", "envoy-go / envoy-go"},
		{"approval / envoy-go / envoy-go (alone share)", "envoy-go / envoy-go (alone share)"},
		{"approval / envoy-go / lint (leg 3)", ""},
		{"envoy-go / envoy-go (leg 3)", ""},
		{"lead / envoy-go / envoy-go (leg 3)", ""},
		{"approval / ", ""},
	} {
		job, err := JobOfCalled(r.checkRun, caller, jobs)
		if job != r.job || (err == nil) != (r.job != "") {
			t.Errorf("JobOfCalled(%q) = %q, %v; want %q", r.checkRun, job, err, r.job)
		}
	}
	_, err := JobOfCalled("envoy-go / envoy-go (leg 3)", caller, jobs)
	if want := `"envoy-go / envoy-go (leg 3)" does not start with "approval", the name of the caller workflow file's job that calls ./.github/workflows/ci.yaml, and " / "`; err == nil || err.Error() != want {
		t.Errorf("JobOfCalled(envoy-go / envoy-go (leg 3)) refuses with %v; want %q", err, want)
	}
}

// ReadCaller names the job that calls ci.yaml by its `name:`, else its id, and a caller file with
// no such job, with two, or whose such job is named by an expression, names none, so JobOfCalled
// maps every name to no job and says why.
func TestReadCaller(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, yaml string
		want       Caller
	}{
		{"a job named by its key", "jobs:\n  lead:\n    runs-on: ubuntu-24.04\n  approval:\n    uses: ./.github/workflows/ci.yaml\n", Caller{Job: "approval"}},
		{"a job of a name of its own", "jobs:\n  approval:\n    name: slow lanes\n    uses: ./.github/workflows/ci.yaml\n", Caller{Job: "slow lanes"}},
		{"no job that calls ci.yaml", "jobs:\n  approval:\n    uses: ./.github/workflows/ci-job-test.yaml\n", Caller{Problem: "no job of it calls ./.github/workflows/ci.yaml"}},
		{"two jobs that call ci.yaml", "jobs:\n  approval:\n    uses: ./.github/workflows/ci.yaml\n  again:\n    uses: ./.github/workflows/ci.yaml\n",
			Caller{Problem: `2 jobs of it call ./.github/workflows/ci.yaml, ["again" "approval"], so the name of a check run does not say which one ran it`}},
		{"a job named by an expression", "jobs:\n  approval:\n    name: ${{ inputs.name }}\n    uses: ./.github/workflows/ci.yaml\n",
			Caller{Problem: `its job "approval", which calls ./.github/workflows/ci.yaml, is named by something a run evaluates`}},
	} {
		got := ReadCaller([]byte(c.yaml))
		if got != c.want {
			t.Errorf("%s: ReadCaller = %+v, want %+v", c.name, got, c.want)
		}
		if c.want.Problem == "" {
			continue
		}
		if job, err := JobOfCalled("approval / lint", got, ReadJobs([]byte("jobs:\n  lint:\n    runs-on: ubuntu-24.04\n"))); job != "" || err == nil || !strings.Contains(err.Error(), c.want.Problem) {
			t.Errorf("%s: JobOfCalled = %q, %v; want no job and the caller file's problem", c.name, job, err)
		}
	}
	if got := ReadCaller([]byte("jobs: [\n")); !strings.HasPrefix(got.Problem, "it does not read as a workflow file") {
		t.Errorf("ReadCaller of a file that is no YAML = %+v, want its problem", got)
	}
}

// ReadJobs, the one reader of a workflow file's jobs, which specresults judges a results token's
// check run by too: a job's name is its `name:`, else its id; an alias reads as the node it
// names; a matrix is a mapping with a key or an expression; a name that holds an expression is in
// MatrixExpressions or PlainExpressions by its matrix, and sets Expressions, as a name that is no
// scalar does, which is in no list.
func TestReadJobs(t *testing.T) {
	t.Parallel()
	got := ReadJobs([]byte(`
jobs:
  plain:
    runs-on: ubuntu-24.04
  named:
    name: &shared Named job
  nulled:
    name: ~
  aliased:
    name: *shared
    strategy:
      matrix: &matrix
        os: [linux]
  matrix-alias:
    strategy:
      matrix: *matrix
  empty-matrix:
    strategy:
      matrix: {}
  scalar-matrix:
    strategy:
      matrix: ${{ fromJSON(inputs.matrix) }}
  legs:
    name: legs (n ${{ matrix.n }})
    strategy:
      matrix:
        n: [1]
  plain-legs:
    name: plain (${{ inputs.n }})
  evaluated:
    name: ${{ inputs.name }}
  listed:
    name: [a, b]
`))
	want := Jobs{
		Matrix:            []string{"Named job", "matrix-alias", "scalar-matrix"},
		Plain:             []string{"Named job", "empty-matrix", "nulled", "plain"},
		Expressions:       true,
		MatrixExpressions: []string{"legs (n ${{ matrix.n }})"},
		PlainExpressions:  []string{"${{ inputs.name }}", "plain (${{ inputs.n }})"},
	}
	if got.Problem != "" || !slices.Equal(got.Matrix, want.Matrix) || !slices.Equal(got.Plain, want.Plain) || got.Expressions != want.Expressions ||
		!slices.Equal(got.MatrixExpressions, want.MatrixExpressions) || !slices.Equal(got.PlainExpressions, want.PlainExpressions) {
		t.Errorf("ReadJobs = %+v\nwant %+v", got, want)
	}
	if plain := ReadJobs([]byte("jobs:\n  lint:\n    runs-on: ubuntu-24.04\n")); plain.Expressions {
		t.Errorf("a file whose names hold no expression reads as %+v, with Expressions set", plain)
	}
}

// matchesExpressions reads each expression as any text, the empty text among them, and each
// literal part in its order.
func TestMatchesExpressions(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		pattern, name string
		want          bool
	}{
		{"envoy-go (leg ${{ matrix.leg }})", "envoy-go (leg 3)", true},
		{"envoy-go (leg ${{ matrix.leg }})", "envoy-go (leg )", true},
		{"envoy-go (leg ${{ matrix.leg }})", "envoy-go (alone)", false},
		{"${{ a }} lane, round ${{ b }}", "fast lane, round 2", true},
		{"${{ a }} lane, round ${{ b }}", "fast lane (2)", false},
		{"a${{ x }}b${{ y }}b", "ab", false},
		{"a${{ x }}b${{ y }}b", "abb", true},
		{"a${{ x }}", "a", true},
		{"a ${{ x", "b ${{ x", false},
		{"a ${{ x", "a anything", true},
	} {
		if got := matchesExpressions(c.pattern, c.name); got != c.want {
			t.Errorf("matchesExpressions(%q, %q) = %v, want %v", c.pattern, c.name, got, c.want)
		}
	}
}

// TestJobOfRefusesANameOneJobMakesTwoWaysAsThatJobsOwn holds that a name only one job of the
// file can make, though under two of its candidates, gets that job's own refusal: its candidates
// are refused by the same one job, so they give one outcome, and the name is not refused as 409
// CHECK_RUN_TWO_JOBS, which JobOf gives where two candidates give two outcomes. The job here has
// no matrix and a name that starts with an expression, so it has no job name (R5), as a called
// workflow's job named ${{ inputs.os }} build has; the expression can read the calling job's name
// and its " / " too.
func TestJobOfRefusesANameOneJobMakesTwoWaysAsThatJobsOwn(t *testing.T) {
	t.Parallel()
	jobs := ReadJobs([]byte("jobs:\n  b:\n    name: ${{ inputs.os }} build\n    runs-on: x\n    steps: []\n"))
	for _, checkRun := range []string{"push / linux build", "linux / arm64 build", "a / b / linux build"} {
		job, err := JobOf(checkRun, jobs)
		var two *TwoJobsError
		var shared *SharedJobNameError
		switch {
		case err == nil:
			t.Errorf("JobOf(%q) maps to %q; want no job, as its one job has no job name", checkRun, job)
		case errors.As(err, &two):
			t.Errorf("JobOf(%q) refuses as reading two ways, with the readings %q; want the one job's own refusal, as its candidates are refused by that one job and so give one outcome", checkRun, two.Readings)
		case errors.As(err, &shared):
			t.Errorf("JobOf(%q) refuses as a shared job name (%v); want the refusal of the one job, whose name holds an expression", checkRun, err)
		}
	}
}

// checkrunjob reaches no database, no GitHub client and no model of Dispatch's, so spec-check and
// the reporter, which pick a check run's checks by it, build with no more than the spec rules
// they read. go list lists the package's whole import graph, its tests' imports aside.
// Under Bazel it reads the checkout's sources, not the runfiles links, with no workspace or
// inherited Go flags changing the graph.
func TestCheckrunjobReachesNoStore(t *testing.T) {
	t.Parallel()
	list := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".")
	list.Dir = testcheckout.Dir(t)
	list.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
	out, err := list.CombinedOutput()
	if err != nil {
		t.Fatalf("go list -deps: %v\n%s", err, out)
	}
	deps := strings.Fields(string(out))
	if !slices.Contains(deps, "github.com/sjawhar/envoy/internal/dispatch/checkrunjob") {
		t.Fatalf("go list -deps listed %d packages and not checkrunjob itself: %q", len(deps), deps)
	}
	for _, dep := range deps {
		for _, banned := range []string{
			"github.com/jackc/pgx",
			"github.com/sjawhar/envoy/internal/dispatch/githubapp",
			"github.com/sjawhar/envoy/internal/dispatch/model",
			"github.com/sjawhar/envoy/internal/dispatch/store",
		} {
			if dep == banned || strings.HasPrefix(dep, banned+"/") {
				t.Errorf("checkrunjob imports %s", dep)
			}
		}
	}
}
