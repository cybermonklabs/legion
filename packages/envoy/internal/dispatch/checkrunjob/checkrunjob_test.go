package checkrunjob

//ci:reads .github/workflows/ci-job-envoy-go.yaml envoyGoJobs reads it under ../../../../.., the workflow file of the rows of TestJobOfReadsTheEnvoyGoFile and TestAStripOfEveryNameFailsTheAloneRow
//ci:builds packages/envoy/internal/dispatch/checkrunjob . TestCheckrunjobReachesNoStore go list -deps .

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

// envoyGoJobs is the jobs of the repository's own .github/workflows/ci-job-envoy-go.yaml, read
// from the repository root: its matrix job is named `envoy-go (leg ${{ matrix.leg }})`, and
// `envoy-go (alone)` is one of its jobs with no matrix. It fails the test, naming the file, where
// the file no longer holds what the rows lean on.
func envoyGoJobs(t *testing.T) Jobs {
	t.Helper()
	path := filepath.Join("..", "..", "..", "..", "..", ".github", "workflows", "ci-job-envoy-go.yaml")
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	jobs := ReadJobs(content)
	if jobs.Problem != "" || !slices.Equal(jobs.ExpressionLegs, []string{"envoy-go"}) || len(jobs.Matrix) != 0 ||
		!slices.Contains(jobs.Plain, "envoy-go (alone)") || slices.Contains(jobs.Plain, "envoy-go") {
		t.Fatalf("%s reads as %+v: want its one matrix job named envoy-go (leg ${{ matrix.leg }}), and envoy-go (alone) and no envoy-go among its jobs with no matrix", path, jobs)
	}
	return jobs
}

// envoyGoRows are R5's examples over ci-job-envoy-go.yaml (Verification's c-r-signin), the name
// of its leg in large-pr-lanes.yaml's run, where `approval` calls ci.yaml and ci.yaml's job
// `envoy-go` calls the file, and names in parentheses that no matrix job of the file makes.
var envoyGoRows = []row{
	{"envoy-go / envoy-go (leg 3)", "envoy-go / envoy-go"},
	{"envoy-go / envoy-go (alone)", "envoy-go / envoy-go (alone)"},
	{"envoy-go / envoy-go (natslive)", "envoy-go / envoy-go (natslive)"},
	{"approval / envoy-go / envoy-go (leg 3)", "approval / envoy-go / envoy-go"},
	{"envoy-go / envoy-go-race (leg 3)", ""},
	{"envoy-go / lint (leg 3)", ""},
	// The matrix job's name holds the leg, so it makes no check run of its bare name.
	{"envoy-go / envoy-go", ""},
}

// R5's three steps over the repository's own ci-job-envoy-go.yaml: a leg of the matrix job named
// by an expression maps to the job without its leg, a job with no matrix whose name ends in
// parentheses maps to itself, a calling chain of two jobs is kept whole before the last " / ",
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

// The rows of TestJobOfReadsTheEnvoyGoFile tell R5's first step from a strip of every name's
// parentheses: stripEveryName maps envoy-go / envoy-go (alone), a job with no matrix, to
// envoy-go / envoy-go, and the rows fail it there. Rows that it passed would not show that an
// exact name of a job with no matrix comes first.
func TestAStripOfEveryNameFailsTheAloneRow(t *testing.T) {
	t.Parallel()
	wrong := mismatches(envoyGoRows, envoyGoJobs(t), stripEveryName)
	if !slices.ContainsFunc(wrong, func(line string) bool { return strings.HasPrefix(line, `"envoy-go / envoy-go (alone)" `) }) {
		t.Errorf("the rows pass a strip of every name at envoy-go / envoy-go (alone); it fails only %q", wrong)
	}
}

// A matrix job named plainly <P>, with no expression in its name: GitHub names each leg
// `<P> (<matrix values>)`, which maps to <P>, and the matrix job makes no check run of its bare
// name. A name with no " / " is a job of the run's own file, and one with it keeps its calling job.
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
		{"build ()", ""},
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

// A job with no matrix named exactly <name> comes before a leg: where a plain job is named
// `test (unit)` beside a matrix job named test, `test (unit)` is the plain job's own check run,
// and every other leg's name maps to test.
func TestJobOfTakesAnExactNameBeforeALeg(t *testing.T) {
	t.Parallel()
	expectRows(t, `
jobs:
  test:
    strategy:
      matrix:
        kind: [race, short]
  unit:
    name: test (unit)
`, []row{
		{"ci / test (unit)", "ci / test (unit)"},
		{"ci / test (race)", "ci / test"},
		{"test (unit)", "test (unit)"},
	})
}

// A leg's name is read as a leg only of a job with a matrix: a job with no matrix whose name is
// <P>, " (", an expression and ")" makes check runs of that shape too, which are no legs. The
// expression may sit after text in the parentheses, and a matrix job named by an expression of
// another shape makes no leg of any <P>.
func TestJobOfReadsALegOfAMatrixJobNamedByAnExpression(t *testing.T) {
	t.Parallel()
	expectRows(t, `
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
`, []row{
		{"formal-models (raft)", "formal-models"},
		{"ci / formal-models (raft, 2)", "ci / formal-models"},
		{"deploy (production)", ""},
		{"fast lane, round 2", ""},
		{"fast lane (2)", ""},
	})
}

// A name that reads as a leg of two matrix jobs of two names <P> does not say which job ran; two
// matrix jobs that read a name as a leg of one <P> agree on its job. A matrix job named `a (b)`
// makes no check run of that bare name, which is a leg of the matrix job a.
func TestJobOfRefusesALegOfTwoMatrixJobs(t *testing.T) {
	t.Parallel()
	const yaml = `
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
`
	expectRows(t, yaml, []row{
		{"a (b) (c)", ""},
		{"a (n 1)", "a"},
		{"a (b)", "a"},
	})
	if _, err := JobOf("a (b) (c)", ReadJobs([]byte(yaml))); err == nil || !strings.Contains(err.Error(), "does not say which job ran") {
		t.Errorf("JobOf(a (b) (c)) refuses with %v; want words that say the name does not say which job ran", err)
	}
}

// A leg of a matrix job named <P> beside a job with no matrix named <P> would map to the name of
// that job's own check run, so a check of the job would take the results of both: the leg maps to
// no job, and the job's own check run maps to itself. The first file is an example of that shape,
// which no workflow of this repository holds: a job formal-models with no `name:` beside
// formal-models-legs, named `formal-models (${{ matrix.model.id }})`; the second names its matrix
// job plainly.
func TestJobOfRefusesALegOfAMatrixJobNamedAsAJobWithNoMatrix(t *testing.T) {
	t.Parallel()
	const yaml = `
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
`
	expectRows(t, yaml, []row{
		{"formal-models / formal-models", "formal-models / formal-models"},
		{"formal-models / formal-models (fixture-simulate)", ""},
	})
	if _, err := JobOf("formal-models / formal-models (fixture-simulate)", ReadJobs([]byte(yaml))); err == nil ||
		!strings.Contains(err.Error(), `a job with no matrix of it is named "formal-models" too`) {
		t.Errorf("JobOf(formal-models / formal-models (fixture-simulate)) refuses with %v; want words that name the job with no matrix named formal-models", err)
	}
	expectRows(t, `
jobs:
  test:
    strategy:
      matrix:
        kind: [race, short]
  test-alone:
    name: test
`, []row{
		{"ci / test", "ci / test"},
		{"ci / test (race)", ""},
	})
}

// Two jobs with no matrix of one name make check runs of one name, which does not say which job
// ran: the name maps to no job, by itself or after a calling job, and the name of one job with no
// matrix beside them still maps to itself.
func TestJobOfRefusesTheNameOfTwoJobsWithNoMatrix(t *testing.T) {
	t.Parallel()
	const yaml = `
jobs:
  lint:
    runs-on: ubuntu-24.04
  lint-again:
    name: lint
    runs-on: ubuntu-24.04
  test:
    runs-on: ubuntu-24.04
`
	expectRows(t, yaml, []row{
		{"lint", ""},
		{"ci / lint", ""},
		{"test", "test"},
	})
	if _, err := JobOf("ci / lint", ReadJobs([]byte(yaml))); err == nil || !strings.Contains(err.Error(), `"lint" is the name of 2 jobs with no matrix`) {
		t.Errorf("JobOf(ci / lint) refuses with %v; want words that say two jobs with no matrix are named lint", err)
	}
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

// ReadJobs, the one reader of a workflow file's jobs, which specresults judges a results token's
// check run by too: a job's name is its `name:`, else its id; an alias reads as the node it
// names; a matrix is a mapping with a key or an expression; a name that holds an expression, or
// is no scalar, is in neither list and sets Expressions, and one of a matrix job of the shape
// `<P> (<text with an expression>)` gives <P> to ExpressionLegs.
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
		Matrix:         []string{"Named job", "matrix-alias", "scalar-matrix"},
		Plain:          []string{"Named job", "empty-matrix", "nulled", "plain"},
		Expressions:    true,
		ExpressionLegs: []string{"legs"},
	}
	if got.Problem != "" || !slices.Equal(got.Matrix, want.Matrix) || !slices.Equal(got.Plain, want.Plain) ||
		got.Expressions != want.Expressions || !slices.Equal(got.ExpressionLegs, want.ExpressionLegs) {
		t.Errorf("ReadJobs = %+v\nwant %+v", got, want)
	}
	if plain := ReadJobs([]byte("jobs:\n  lint:\n    runs-on: ubuntu-24.04\n")); plain.Expressions {
		t.Errorf("a file whose names hold no expression reads as %+v, with Expressions set", plain)
	}
}

// checkrunjob reaches no database, no GitHub client and no model of Dispatch's, so spec-check and
// the reporter, which pick a check run's checks by it, build with no more than the spec rules
// they read. go list lists the package's whole import graph, its tests' imports aside.
func TestCheckrunjobReachesNoStore(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("go", "list", "-deps", "-f", "{{.ImportPath}}", ".").CombinedOutput()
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
