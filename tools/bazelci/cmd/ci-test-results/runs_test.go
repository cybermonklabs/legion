package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// testdata/ci-targets/selection-50334728723.json is the selection.json of run 50334728723, a
// dispatch of ci.yaml that named test-arm64. Its targets job ran in attempt 1; attempt 2 re-ran a
// failed leg, so that leg's reports are attempt 2's while the selection stays attempt 1's. It is
// reduced with `jq '{run_id, run_attempt, head_sha, route, started, complete}'`, which drops each
// leg's labels.
const (
	namedRun    = 50334728723
	namedCommit = "df79f90433a37fd0d5e8de2266fffc596557b9c0"
	// The head and the merge commit of pull-request run 50217221485 of #10283: GITHUB_SHA, which
	// its event fields and its selection.json record, is the merge commit.
	pullHead  = "eea88d108bd5cf0919ca289b87334ff1cfd04e6b"
	pullMerge = "6e59b834f8317b0b82cc3887aaa19d1f2aa3f874"
	baseSHA   = "70d2847fd6d92bc0b93432e9c403bd136dbba113"
)

func readNamedSelection(t *testing.T) *appliedSelection {
	t.Helper()
	applied, err := readAppliedSelection(filepath.Join("testdata", "ci-targets", "selection-50334728723.json"))
	if err != nil {
		t.Fatal(err)
	}
	return applied
}

func provenanceManifest() *proofManifest {
	return &proofManifest{
		BaseSHA:     baseSHA,
		HeadSHA:     namedCommit,
		PullRequest: &pullRequestInput{Number: 10283, BaseRef: "main"},
		Suites:      []suiteInput{{Suite: "test-arm64"}, {Suite: "test-x86_64"}},
	}
}

// validRunsManifest is a runs-recorded manifest that validate accepts, with the head report head-r
// and the base report base-r, each of suite test-arm64.
func validRunsManifest() *proofManifest {
	m := provenanceManifest()
	m.Schema, m.Repository, m.Profile = 1, proofRepository, "runs-recorded-v1"
	m.Binding = consumerBinding{Consumer: "c", Population: "p"}
	member := memberInput{Path: "events.jsonl", SHA256: strings.Repeat("a", 64), Bytes: 1}
	for i, side := range []struct{ name, commit string }{{"head", m.HeadSHA}, {"base", m.BaseSHA}} {
		id := int64(i + 1)
		m.Sources = append(m.Sources, sourceInput{Key: side.name, RunID: id, Attempt: 1, HeadSHA: side.commit, JobID: id, JobName: "test-arm64 (1)",
			Artifact: &artifactInput{ID: id, Name: "events", SHA256: strings.Repeat("b", 64), Bytes: 1, Members: []memberInput{member}}})
		m.Reports = append(m.Reports, reportInput{Name: side.name + "-r", Side: side.name, Package: "github.com/sjawhar/envoy/internal/bus", Configuration: "c", Format: "go-json",
			Data: inputRef{side.name, member.Path}, NativeCommand: []string{"go", "test", "-json", "-count=1", "./internal/bus/"}})
	}
	return m
}

// oneJobDispatch is the row of a dispatch of ci.yaml naming test-arm64, on a branch at commit, in
// attempt 2, with run 50334728723's recorded selection bound to that commit.
func oneJobDispatch(t *testing.T, side, commit string) *runRecord {
	t.Helper()
	applied := readNamedSelection(t)
	applied.HeadSHA = commit
	return &runRecord{RunID: namedRun, Attempt: 2, Side: side, Event: "workflow_dispatch", Commit: commit, Suites: []string{"test-arm64"},
		Selection: &eventFields{EventName: "workflow_dispatch", SHA: commit, ref: "refs/heads/scratch/proof",
			Inputs: map[string]json.RawMessage{"job": json.RawMessage(`"test-arm64"`), "fresh": json.RawMessage(`"false"`)}},
		Applied: applied}
}

// pullRequestRun is the row of the pull request's own run at its head, checked out at its merge
// commit, supplying reports of test-x86_64.
func pullRequestRun() *runRecord {
	number := int64(10283)
	return &runRecord{RunID: 50217221485, Attempt: 1, Side: "head", Event: "pull_request", Commit: pullHead, Suites: []string{"test-x86_64"},
		Selection: &eventFields{EventName: "pull_request", SHA: pullMerge, ref: "refs/pull/10283/merge", PullRequest: &pullRequestFields{Number: &number}},
		Applied:   &appliedSelection{RunID: "50217221485", Attempt: "1", HeadSHA: pullMerge, Route: "pull_request", Started: []string{"test-arm64", "test-browser", "test-x86_64"}}}
}

func hasProblem(problems []string, want string) bool {
	return slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, want) })
}

func TestReadAppliedSelectionReadsTheRecordedNamedRun(t *testing.T) {
	t.Parallel()
	applied := readNamedSelection(t)
	if applied.RunID.String() != "50334728723" || applied.Attempt.String() != "1" || applied.HeadSHA != namedCommit ||
		applied.Route != "named" || !slices.Equal(applied.Started, []string{"test-arm64"}) {
		t.Errorf("selection %+v, want run 50334728723 attempt 1 at %s, route named, started [test-arm64]", applied, namedCommit)
	}
	for _, content := range []string{
		`{"run_id": "1", "run_attempt": "1", "head_sha": "` + namedCommit + `", "started": ["test-arm64"]}`,
		`{"run_id": "1", "run_attempt": "1", "head_sha": "` + namedCommit + `", "route": "named"}`,
		`{"run_id": "one", "run_attempt": "1", "head_sha": "` + namedCommit + `", "route": "named", "started": ["test-arm64"]}`,
		`{"run_id": "1", "head_sha": "` + namedCommit + `", "route": "named", "started": ["test-arm64"]}`,
		`{"run_id": "0", "run_attempt": "1", "head_sha": "` + namedCommit + `", "route": "named", "started": ["test-arm64"]}`,
		`{"run_id": "1", "run_attempt": "1", "head_sha": "HEAD", "route": "named", "started": ["test-arm64"]}`,
	} {
		if applied, err := readAppliedSelection(writeMember(t, []byte(content))); err == nil {
			t.Errorf("%s is read as %+v", content, applied)
		}
	}
}

func TestSelectionProblemsAcceptAOneJobDispatchOfEachSide(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		run  func() *runRecord
	}{
		{"the head, in an attempt after its selection's", func() *runRecord { return oneJobDispatch(t, "head", namedCommit) }},
		{"the head, in its selection's attempt", func() *runRecord {
			r := oneJobDispatch(t, "head", namedCommit)
			r.Attempt = 1
			return r
		}},
		{"the head, naming test-x86_64", func() *runRecord {
			r := oneJobDispatch(t, "head", namedCommit)
			r.Suites = []string{"test-x86_64"}
			r.Selection.Inputs["job"] = json.RawMessage(`"test-x86_64"`)
			r.Applied.Started = []string{"test-x86_64"}
			return r
		}},
		// ci-route.sh compares the ref in the shell, so refs/heads/Main is a branch other than main.
		{"the head on refs/heads/Main", func() *runRecord {
			r := oneJobDispatch(t, "head", namedCommit)
			r.Selection.ref = "refs/heads/Main"
			return r
		}},
		{"the base", func() *runRecord { return oneJobDispatch(t, "base", baseSHA) }},
		{"the measurement", func() *runRecord { return oneJobDispatch(t, "measurement", strings.Repeat("c", 40)) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			if problems := selectionProblems(c.run()); len(problems) != 0 {
				t.Errorf("problems %q, want none", problems)
			}
		})
	}
}

func TestSelectionProblemsRefuseEveryOtherDispatch(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(t *testing.T, r *runRecord)
		want   []string
	}{
		// A dispatch whose recorded selection ran a route other than the named one, as a pull
		// request's selection, although it started only the suite.
		{"a dispatch whose selection is not the named route", func(t *testing.T, r *runRecord) {
			r.Applied.Route = "pull_request"
		}, []string{"route pull_request, not named"}},
		{"a dispatch whose event fields record a pull request", func(t *testing.T, r *runRecord) {
			fields, err := readEventFields(writeMember(t, []byte(`{"event_name": "workflow_dispatch", "ref": "refs/heads/scratch/proof", "sha": "`+namedCommit+
				`", "pull_request": {"number": 10283}, "inputs": {"job": "test-arm64"}}`)))
			if err != nil {
				t.Fatal(err)
			}
			r.Selection = fields
		}, []string{"a dispatch that records a pull request"}},
		{"a dispatch naming another job", func(t *testing.T, r *runRecord) {
			r.Selection.Inputs["job"] = json.RawMessage(`"test-x86_64"`)
			r.Applied.Started = []string{"test-x86_64"}
		}, []string{"report suite test-arm64 is not its one job test-x86_64"}},
		{"a selection that started another job than the one requested", func(t *testing.T, r *runRecord) {
			r.Applied.Started = []string{"test-x86_64"}
		}, []string{`started [test-x86_64], not the one job "test-arm64" it requested`}},
		{"a selection of another run", func(t *testing.T, r *runRecord) { r.Applied.RunID = "50334728724" }, []string{"selection.json of run 50334728724"}},
		{"a selection of a later attempt", func(t *testing.T, r *runRecord) { r.Attempt, r.Applied.Attempt = 1, "2" }, []string{"selection.json of attempt 2"}},
		{"a selection of another commit", func(t *testing.T, r *runRecord) { r.Applied.HeadSHA = pullHead }, []string{"selection.json of commit " + pullHead}},
		{"the full route", func(t *testing.T, r *runRecord) {
			r.Applied.Route, r.Applied.Started = "full", []string{"test-arm64", "test-browser", "test-x86_64"}
		}, []string{"route full"}},
		{"the group route", func(t *testing.T, r *runRecord) {
			r.Applied.Route, r.Applied.Started = "group", []string{"test-arm64", "test-browser", "test-x86_64"}
		}, []string{"route group"}},
		{"the release route", func(t *testing.T, r *runRecord) {
			r.Applied.Route, r.Applied.Started = "release", []string{"test-x86_64"}
		}, []string{"route release"}},
		{"the schedule", func(t *testing.T, r *runRecord) {
			r.Event, r.Selection.EventName, r.Selection.Inputs = "schedule", "schedule", nil
			r.Applied.Route, r.Applied.Started = "full", []string{"test-arm64", "test-browser", "test-x86_64"}
		}, []string{"a schedule run supplies no head evidence"}},
		{"a dispatch of main", func(t *testing.T, r *runRecord) { r.Selection.ref = "refs/heads/main" }, []string{"a dispatch of refs/heads/main"}},
		{"a dispatch of a tag", func(t *testing.T, r *runRecord) { r.Selection.ref = "refs/tags/legion-envoy-v1" }, []string{"a dispatch of a ref that is no branch"}},
		{"a requested job with no selection.json", func(t *testing.T, r *runRecord) { r.Applied = nil }, []string{"no bound ci-targets artifact"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := oneJobDispatch(t, "head", namedCommit)
			c.change(t, r)
			problems := selectionProblems(r)
			for _, want := range c.want {
				if !hasProblem(problems, want) {
					t.Errorf("problems %q, want one naming %q", problems, want)
				}
			}
		})
	}
}

func TestSelectionProblemsRefuseAPullRequestRunOnEachSide(t *testing.T) {
	t.Parallel()
	for _, side := range []string{"head", "base"} {
		r := pullRequestRun()
		r.Side = side
		if problems := selectionProblems(r); !hasProblem(problems, "a pull_request run supplies no "+side+" evidence") {
			t.Errorf("the pull request's own run as the %s: problems %q, want one naming the pull_request event", side, problems)
		}
	}
}

// suiteReport is a report of suite test-arm64.
func suiteReport(name string) preparedReport {
	return preparedReport{input: reportInput{Name: name}, source: sourceInput{JobName: "test-arm64 (4)"}}
}

func TestCheckInputsLetsOnlyTheirExceptionsDiffer(t *testing.T) {
	t.Parallel()
	inputs := func(requestID, migrationBase string) map[string]string {
		return map[string]string{"job": "test-arm64", "request_id": requestID, "migration-base": migrationBase, "fresh": "false"}
	}
	for _, c := range []struct {
		name       string
		head, base map[string]string
		keys       []string
		want       string
	}{
		{"request_id alone", inputs("a1", ""), inputs("b2", ""), nil, ""},
		{"migration-base", inputs("", ""), inputs("", baseSHA), []string{"migration-base"}, ""},
		{"fresh, which no exception names", map[string]string{"fresh": "true"}, map[string]string{"fresh": "false"}, []string{"migration-base"},
			"report head-r: inputs [fresh] differ from base run 2 with no exception"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := provenanceManifest()
			if c.keys != nil {
				m.InputExceptions = []inputException{{Reports: []string{"base-r", "head-r"}, Keys: c.keys}}
			}
			head := &runRecord{RunID: 1, Side: "head", Suites: []string{"test-arm64"}, Inputs: c.head, reports: []preparedReport{suiteReport("head-r")}}
			base := &runRecord{RunID: 2, Side: "base", Suites: []string{"test-arm64"}, Inputs: c.base, reports: []preparedReport{suiteReport("base-r")}}
			checkInputs(m, []*runRecord{head, base})
			switch {
			case c.want == "" && len(head.Problems) != 0:
				t.Errorf("head problems %q, want none", head.Problems)
			case c.want != "" && !hasProblem(head.Problems, c.want):
				t.Errorf("head problems %q, want one naming %q", head.Problems, c.want)
			}
			if len(base.Problems) != 0 {
				t.Errorf("base problems %q: the head row holds the comparison", base.Problems)
			}
		})
	}
}

// The head and base runs that supply one suite's reports each requested that suite as their one
// job, so no exception may name job, and a job difference fails the head row.
func TestAJobDifferenceFailsTheHeadRow(t *testing.T) {
	t.Parallel()
	m := validRunsManifest()
	m.InputExceptions = []inputException{{Reports: []string{"base-r", "head-r"}, Keys: []string{"job"}}}
	if err := m.validate(); err == nil {
		t.Fatal("a manifest whose input exception names job is accepted")
	}
	m.InputExceptions = nil
	head := &runRecord{RunID: 1, Side: "head", Suites: []string{"test-arm64"}, Inputs: map[string]string{"job": "", "fresh": "false"},
		reports: []preparedReport{suiteReport("head-r")}}
	base := &runRecord{RunID: 2, Side: "base", Suites: []string{"test-arm64"}, Inputs: map[string]string{"job": "test-arm64", "fresh": "false"},
		reports: []preparedReport{suiteReport("base-r")}}
	checkInputs(m, []*runRecord{head, base})
	if want := "report head-r: inputs [job] differ from base run 2 with no exception"; !hasProblem(head.Problems, want) {
		t.Errorf("head problems %q, want one naming %q", head.Problems, want)
	}
}

func TestValidateTakesInputExceptionsOfMigrationBaseOnly(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		key     string
		refused bool
	}{{"migration-base", false}, {"job", true}, {"two-builds-previous", true}, {"request_id", true}, {"fresh", true}} {
		m := validRunsManifest()
		m.InputExceptions = []inputException{{Reports: []string{"head-r"}, Keys: []string{c.key}}}
		switch err := m.validate(); {
		case !c.refused && err != nil:
			t.Errorf("an input exception of %s: %v, want accepted", c.key, err)
		case c.refused && (err == nil || !strings.Contains(err.Error(), strconv.Quote(c.key))):
			t.Errorf("an input exception of %s: %v, want refused naming the key", c.key, err)
		}
	}
}

func TestDecodeStrictRefusesASuiteWithSlow(t *testing.T) {
	t.Parallel()
	const manifest = `{"schema": 1, "repository": "cybermonklabs/legion", "profile": "runs-recorded-v1", "suites": [%s]}`
	if err := decodeStrict([]byte(fmt.Sprintf(manifest, `{"suite": "test-arm64"}`)), &proofManifest{}); err != nil {
		t.Fatalf("a suite with only its name: %v", err)
	}
	err := decodeStrict([]byte(fmt.Sprintf(manifest, `{"suite": "test-arm64", "slow": true}`)), &proofManifest{})
	if err == nil || !strings.Contains(err.Error(), `unknown field "slow"`) {
		t.Errorf("a suite with slow: %v, want it refused as an unknown field", err)
	}
}

func TestReportSuiteIsTheJobWithoutItsMatrixSuffix(t *testing.T) {
	t.Parallel()
	for job, suite := range map[string]string{"test-arm64 (7)": "test-arm64", "test-x86_64 (12)": "test-x86_64", "test-browser": "test-browser"} {
		if got := reportSuite(sourceInput{JobName: job}); got != suite {
			t.Errorf("job %q: suite %q, want %q", job, got, suite)
		}
	}
}

// writeMember writes an artifact member's content to a new file and returns its path.
func writeMember(t *testing.T, content []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), "member.json")
	if err := os.WriteFile(name, content, 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
