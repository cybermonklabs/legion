package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The fixtures under testdata/event-fields are event-fields.json artifacts that real runs of
// ci.yaml recorded:
//
//   - current-pull-request-48944246441.json: pull-request run 48944246441 of #8908, at main's
//     ci.yaml after #8936 (blob 1a34dcbe), which records GitHub's whole pull_request object with
//     its label objects. It is reduced with
//     `jq '{event_name, ref, sha, selects_as_pull_request, pull_request: (.pull_request | {number, draft, labels}), merge_group, inputs}'`,
//     because the pull request's title and body name this deployment's issue keys, which the
//     repository may not hold; each label object is kept whole.
//   - legacy-pull-request-48861162274.json: pull-request run 48861162274 of #8908 before #8936,
//     whose producer recorded the label names alone.
//   - legacy-selected-dispatch-48952913656.json: dispatch run 48952913656 of a branch whose
//     ci.yaml predates #8936, which selected as a pull request with the lane labels it was given.
//   - current-ordinary-dispatch-48952997106.json: dispatch run 48952997106 of a scratch branch
//     after #8936, with every-job false: an ordinary dispatch, which requests the full eligible
//     population. The branch's ci.yaml records its event fields with main's own step.
func readFixture(t *testing.T, name string) *eventFields {
	t.Helper()
	fields, err := readEventFields(filepath.Join("testdata", "event-fields", name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return fields
}

// writeEventFields writes event-fields.json content to a new file and returns its path.
func writeEventFields(t *testing.T, content []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "event-fields.json")
	if err := os.WriteFile(name, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}

func TestReadEventFieldsReadsEachRecordedPullRequest(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		number int64
	}{
		{"current-pull-request-48944246441.json", 8908},
		{"legacy-pull-request-48861162274.json", 8908},
		{"legacy-selected-dispatch-48952913656.json", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			fields := readFixture(t, c.name)
			if fields.PullRequest == nil {
				t.Fatal("no pull request")
			}
			if got := fields.PullRequest.Number; c.number == 0 && got != nil || c.number != 0 && (got == nil || *got != c.number) {
				t.Errorf("pull request number %v, want %d", got, c.number)
			}
		})
	}
	// No rule reads a pull request's labels, so no shape of them fails the source.
	for _, labels := range []string{`null`, `"lane:test"`, `[5]`, `["lane:test", {"name": "lane:lint"}]`} {
		content := `{"event_name": "pull_request", "sha": "fd24ed93ec291f44bc8955d104be76ace649fdcd", "selects_as_pull_request": true, "pull_request": {"number": 8908, "labels": ` + labels + `}}`
		if _, err := readEventFields(writeEventFields(t, []byte(content))); err != nil {
			t.Errorf("labels %s: %v, want the source read", labels, err)
		}
	}
}

func TestSelectionProblemsRefuseAFullPopulationDispatch(t *testing.T) {
	t.Parallel()
	m := &proofManifest{
		PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"},
		Suites:      []suiteInput{{Suite: "envoy-go"}, {Suite: "envoy-go-race"}, {Suite: "daemon-go-tests"}},
	}
	run := func(sel *eventFields, side string, suites ...string) []string {
		return selectionProblems(m, &runRecord{Side: side, Event: sel.EventName, Commit: sel.SHA, Suites: suites, Selection: sel})
	}
	ordinary := readFixture(t, "current-ordinary-dispatch-48952997106.json")
	for side, route := range map[string]string{"head": "no selective head proof", "base": "no base proof", "measurement": "no measurement proof"} {
		problems := run(ordinary, side, "envoy-go")
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, route) }) {
			t.Errorf("an ordinary dispatch as the %s run: problems %q, want one naming %q", side, problems, route)
		}
	}
	// A selected dispatch, which only the producer before #8936 recorded, is a base or measurement
	// run, never a head run.
	selected := readFixture(t, "legacy-selected-dispatch-48952913656.json")
	for _, side := range []string{"base", "measurement"} {
		if problems := run(selected, side, "envoy-go", "envoy-go-race"); len(problems) != 0 {
			t.Errorf("a selected dispatch as the %s run: problems %q, want none", side, problems)
		}
	}
	if problems := run(selected, "head", "envoy-go", "envoy-go-race"); !slices.Contains(problems, "a workflow_dispatch run supplies no head report: a head report comes from the pull request's own run or a single-job dispatch of the head") {
		t.Errorf("a selected dispatch as the head run: problems %q, want one refusing it as a head run", problems)
	}
	for _, name := range []string{"current-pull-request-48944246441.json", "legacy-pull-request-48861162274.json"} {
		if problems := run(readFixture(t, name), "head", "daemon-go-tests"); len(problems) != 0 {
			t.Errorf("%s as the head run: problems %q, want none", name, problems)
		}
	}
	number := int64(8908)
	for _, c := range []struct {
		name string
		sel  eventFields
	}{
		{"a dispatch that selects as a pull request but records none", eventFields{EventName: "workflow_dispatch", SHA: ordinary.SHA, SelectsAsPullRequest: true}},
		{"a dispatch that records a pull request but does not select as one", eventFields{EventName: "workflow_dispatch", SHA: ordinary.SHA, PullRequest: &pullRequestFields{}}},
		{"a pull request run that does not select as one", eventFields{EventName: "pull_request", SHA: ordinary.SHA, PullRequest: &pullRequestFields{Number: &number}}},
	} {
		if problems := run(&c.sel, "base"); !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, "matches no selection ci.yaml records") }) {
			t.Errorf("%s: problems %q, want one refusing its shape", c.name, problems)
		}
	}
}

// singleJobCI declares ci.yaml's dispatch inputs since #9174, which added the `job` input;
// legacyCI declares those of ci.yaml before it, which had none.
const (
	singleJobCI = `on:
  workflow_dispatch:
    inputs:
      request_id:
        type: string
        default: ""
      job:
        type: string
      fresh:
        type: boolean
        default: false
      migration-base:
        type: string
`
	legacyCI = `on:
  workflow_dispatch:
    inputs:
      migration-base:
        type: string
      every-job:
        type: boolean
        default: false
      as-pull-request-labels:
        type: string
`
)

// testRepo commits one commit for each ci.yaml content, in order, each with a file holding its
// index, so no two commits share a tree. It returns the repository's Git directory and the commits.
// Its git commands inherit no GIT_* variable, which could name another repository, and read no
// global or system configuration.
func testRepo(t *testing.T, ciFiles ...string) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	env := slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "GIT_") })
	env = append(env, "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
	git := func(args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=ci-test-results", "-c", "user.email=ci-test-results@example.invalid", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Env = env
		out, err := cmd.Output()
		if exit, ok := err.(*exec.ExitError); ok {
			t.Fatalf("git %v: %v: %s", args, err, exit.Stderr)
		} else if err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "--quiet")
	if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o700); err != nil {
		t.Fatal(err)
	}
	var commits []string
	for i, ci := range ciFiles {
		for name, content := range map[string]string{".github/workflows/ci.yaml": ci, "change.txt": strconv.Itoa(i)} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		git("add", "--all")
		git("commit", "--quiet", "--message", strconv.Itoa(i))
		commits = append(commits, git("rev-parse", "HEAD"))
	}
	return filepath.Join(dir, ".git"), commits
}

// boundRun is one run attempt a runs manifest binds: its event-fields artifact, and one counted
// job whose log shows its checkout and which supplies one report of its side.
type boundRun struct {
	id       int64
	commit   string // the commit its sources claim
	fields   string // its event-fields.json
	checkout string // the commit its job log's checkout printed
	job      string // its counted job's name
	side     string // its report's side
}

// legJob is leg 3 of test-x86_64, as GitHub names a matrix leg's job: a declared suite, which a
// single-job dispatch of test-x86_64 runs.
const legJob = "test-x86_64 (3)"

// recordRuns joins the bound runs to the repository's commits as runsRecorded does for a runs
// manifest of pull request 8908 that declares each bound run's job a suite.
func recordRuns(t *testing.T, repo, base, head string, bound ...boundRun) map[int64][]string {
	t.Helper()
	m := &proofManifest{BaseSHA: base, HeadSHA: head, PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"}}
	for _, b := range bound {
		if !slices.Contains(m.Suites, suiteInput{Suite: b.job}) {
			m.Suites = append(m.Suites, suiteInput{Suite: b.job})
		}
	}
	files := &sourceFiles{paths: map[inputRef]string{}, specs: map[string]sourceInput{}}
	var reports []preparedReport
	for _, b := range bound {
		fields, log := "event-fields-"+strconv.FormatInt(b.id, 10), "log-"+strconv.FormatInt(b.id, 10)
		job := sourceInput{Key: log, RunID: b.id, Attempt: 1, HeadSHA: b.commit, JobID: b.id*10 + 1, JobName: b.job, Log: &memberInput{}}
		m.Sources = append(m.Sources, sourceInput{Key: fields, RunID: b.id, Attempt: 1, HeadSHA: b.commit, JobID: b.id * 10, JobName: "targets", Artifact: &artifactInput{Name: "event-fields"}}, job)
		files.paths[inputRef{fields, "event-fields.json"}] = writeEventFields(t, []byte(b.fields))
		files.paths[inputRef{Source: log}] = writeLog(t, []string{"[command]/usr/bin/git log -1 --format=%H", b.checkout})
		reports = append(reports, preparedReport{input: reportInput{Name: "report-" + strconv.FormatInt(b.id, 10), Side: b.side}, source: job})
	}
	ctx := context.Background()
	src, err := newSourceRepo(ctx, "", repo, false)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := runsRecorded(ctx, m, files, reports, src)
	if err != nil {
		t.Fatal(err)
	}
	problems := make(map[int64][]string)
	for _, r := range runs {
		problems[r.RunID] = r.Problems
	}
	return problems
}

// singleJobFields is the event-fields.json that ci.yaml's "Record dispatch inputs" step writes for
// a dispatch with a `job` input, in the shape the step wrote for every run before #9174. It is
// built here: no run that recorded it is old enough to be a fixture.
func singleJobFields(t *testing.T, sha, ref string, inputs map[string]string) string {
	t.Helper()
	content, err := json.Marshal(map[string]any{"event_name": "workflow_dispatch", "ref": ref, "sha": sha, "selects_as_pull_request": false, "pull_request": nil, "merge_group": nil, "inputs": inputs})
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

// singleJobInputs are the inputs a single-job dispatch of job records: ci.yaml's own, with each
// pair of set, a name and its value, put over them.
func singleJobInputs(job string, set ...string) map[string]string {
	inputs := map[string]string{"request_id": "", "job": job, "fresh": "false", "migration-base": ""}
	for i := 0; i+1 < len(set); i += 2 {
		inputs[set[i]] = set[i+1]
	}
	return inputs
}

// otherLegJob is leg 5 of test-x86_64: a test of legJob's at the base can run in it at the head.
const otherLegJob = "test-x86_64 (5)"

func TestRunsRecordedTakesASingleJobDispatchAsAHeadRun(t *testing.T) {
	t.Parallel()
	repo, commits := testRepo(t, singleJobCI, singleJobCI)
	base, head := commits[0], commits[1]
	for _, c := range []struct {
		name             string
		ref              string
		baseJob, headJob string
		baseSet, headSet []string
	}{
		{"a dispatch of a branch", "refs/heads/infra-6469", legJob, legJob, nil, nil},
		// ci.yaml runs a dispatch that names a job as that job alone on any ref.
		{"a dispatch of main", "refs/heads/main", legJob, legJob, nil, nil},
		{"a dispatch of a tag", "refs/tags/v1", legJob, legJob, nil, nil},
		// legion gh gives each dispatch its own request_id, which only names the run.
		{"dispatches with their own request ids", "refs/heads/infra-6469", legJob, legJob, []string{"request_id", "4b1c2d3e"}, []string{"request_id", "9e8f7a6b"}},
		{"a test that runs in another leg of the job at the head", "refs/heads/infra-6469", legJob, otherLegJob, nil, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			problems := recordRuns(t, repo, base, head,
				boundRun{id: 1, commit: base, fields: singleJobFields(t, base, "refs/heads/infra-6469-base", singleJobInputs("test-x86_64", c.baseSet...)), checkout: base, job: c.baseJob, side: "base"},
				boundRun{id: 2, commit: head, fields: singleJobFields(t, head, c.ref, singleJobInputs("test-x86_64", c.headSet...)), checkout: head, job: c.headJob, side: "head"},
			)
			for id, side := range map[int64]string{1: "base", 2: "head"} {
				if len(problems[id]) != 0 {
					t.Errorf("the single-job dispatch of test-x86_64 as the %s run: problems %q, want none", side, problems[id])
				}
			}
		})
	}
	// The measurement route takes the same dispatch of its own commit.
	m := &proofManifest{PullRequest: &pullRequestInput{Number: 8908, BaseRef: "main"}, Suites: []suiteInput{{Suite: legJob}}}
	sel, err := readEventFields(writeEventFields(t, []byte(singleJobFields(t, base, "refs/heads/infra-6469-measurement", singleJobInputs("test-x86_64")))))
	if err != nil {
		t.Fatal(err)
	}
	if got := selectionProblems(m, &runRecord{Side: "measurement", Event: sel.EventName, Commit: base, Suites: []string{legJob}, Selection: sel}); len(got) != 0 {
		t.Errorf("the single-job dispatch of test-x86_64 as the measurement run: problems %q, want none", got)
	}
}

func TestRunsRecordedRefusesOtherSingleJobDispatches(t *testing.T) {
	t.Parallel()
	repo, commits := testRepo(t, legacyCI, singleJobCI, singleJobCI, singleJobCI)
	legacyBase, base, head, other := commits[0], commits[1], commits[2], commits[3]
	dispatch := func(id int64, sha, ref string, inputs map[string]string, side string) boundRun {
		return boundRun{id: id, commit: sha, fields: singleJobFields(t, sha, ref, inputs), checkout: sha, job: legJob, side: side}
	}
	baseRun := dispatch(1, base, "refs/heads/infra-6469-base", singleJobInputs("test-x86_64"), "base")
	headRun := dispatch(2, head, "refs/heads/infra-6469", singleJobInputs("test-x86_64"), "head")
	elsewhere := headRun
	elsewhere.fields, elsewhere.checkout = singleJobFields(t, other, "refs/heads/infra-6469", singleJobInputs("test-x86_64")), other
	everyJob := singleJobInputs("", "every-job", "true")
	// The reviewer's case: a test that ran in leg 3 at the base and in leg 5 at the head, with a
	// fresh head run, besides the dispatches' own request ids.
	fresh := dispatch(2, head, "refs/heads/infra-6469", singleJobInputs("test-x86_64", "request_id", "9e8f7a6b", "fresh", "true"), "head")
	freshLeg := fresh
	freshLeg.job = otherLegJob
	idBase := dispatch(1, base, "refs/heads/infra-6469-base", singleJobInputs("test-x86_64", "request_id", "4b1c2d3e"), "base")
	// The legacy base is the recorded selected dispatch with its commit made the legacy base's.
	raw, err := os.ReadFile(filepath.Join("testdata", "event-fields", "legacy-selected-dispatch-48952913656.json"))
	if err != nil {
		t.Fatal(err)
	}
	var legacy map[string]any
	if err := json.Unmarshal(raw, &legacy); err != nil {
		t.Fatal(err)
	}
	legacy["sha"] = legacyBase
	legacyFields, err := json.Marshal(legacy)
	if err != nil {
		t.Fatal(err)
	}
	legacyRun := boundRun{id: 1, commit: legacyBase, fields: string(legacyFields), checkout: legacyBase, job: legJob, side: "base"}
	for _, c := range []struct {
		name  string
		base  string
		runs  []boundRun
		run   int64
		wants []string // patterns that each match one of the run's problems
	}{
		{"a head dispatch naming another job", base, []boundRun{baseRun, dispatch(2, head, "refs/heads/infra-6469", singleJobInputs("test-arm64"), "head")}, 2,
			[]string{`^it is a single-job dispatch of test-arm64, which names no job of suite test-x86_64 \(3\)$`}},
		{"a head dispatch naming a job the suite's name only starts with", base, []boundRun{baseRun, dispatch(2, head, "refs/heads/infra-6469", singleJobInputs("test-x86"), "head")}, 2,
			[]string{`^it is a single-job dispatch of test-x86, which names no job of suite test-x86_64 \(3\)$`}},
		{"a head dispatch of another commit", base, []boundRun{baseRun, elsewhere}, 2,
			[]string{`^its event-fields commit is not the run's commit$`, `^job 21 checked out ` + other + `, whose tree is not the tree of ` + head + `$`}},
		{"an every-job dispatch of main at the head", base, []boundRun{baseRun, dispatch(2, head, "refs/heads/main", singleJobInputs(""), "head")}, 2,
			[]string{`^it is an every-job dispatch$`}},
		{"an every-job dispatch of a tag at the head", base, []boundRun{baseRun, dispatch(2, head, "refs/tags/v1", singleJobInputs(""), "head")}, 2,
			[]string{`^it is an every-job dispatch$`}},
		{"an every-job dispatch with every-job at the head", base, []boundRun{baseRun, dispatch(2, head, "refs/heads/infra-6469", everyJob, "head")}, 2,
			[]string{`^it is an every-job dispatch$`}},
		{"a base dispatch naming another job, the base row", base, []boundRun{dispatch(1, base, "refs/heads/infra-6469-base", singleJobInputs("test-arm64"), "base"), headRun}, 1,
			[]string{`^it is a single-job dispatch of test-arm64, which names no job of suite test-x86_64 \(3\)$`}},
		{"a base dispatch naming another job, the head row", base, []boundRun{dispatch(1, base, "refs/heads/infra-6469-base", singleJobInputs("test-arm64"), "base"), headRun}, 2,
			[]string{`^report report-[12]: inputs \[job\] differ from base run 1 with no exception$`}},
		{"a legacy base, which ran with no job input", legacyBase, []boundRun{legacyRun, headRun}, 2,
			[]string{`^report report-[12]: inputs \[[^]]*\bjob\b[^]]*\] differ from base run 1 with no exception$`}},
		{"dispatches that differ in another input beside their request ids", base, []boundRun{idBase, fresh}, 2,
			[]string{`^report report-[12]: inputs \[fresh\] differ from base run 1 with no exception$`}},
		{"a test in another leg of the job at the head, run fresh there", base, []boundRun{idBase, freshLeg}, 2,
			[]string{`^report report-1: inputs \[fresh\] differ from base run 1 with no exception$`, `^report report-2: inputs \[fresh\] differ from base run 1 with no exception$`}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			problems := recordRuns(t, repo, c.base, head, c.runs...)[c.run]
			for _, want := range c.wants {
				pattern := regexp.MustCompile(want)
				if !slices.ContainsFunc(problems, pattern.MatchString) {
					t.Errorf("run %d: problems %q, want one matching %s", c.run, problems, want)
				}
			}
		})
	}
}
