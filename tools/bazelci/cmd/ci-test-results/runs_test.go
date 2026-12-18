package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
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
		Suites:      []suiteInput{{Suite: "test-arm64", Slow: true}, {Suite: "test-x86_64", Slow: false}},
	}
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
// commit, supplying reports of suite.
func pullRequestRun(suite string) *runRecord {
	number := int64(10283)
	return &runRecord{RunID: 50217221485, Attempt: 1, Side: "head", Event: "pull_request", Commit: pullHead, Suites: []string{suite},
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
	m := provenanceManifest()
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
			if problems := selectionProblems(m, c.run()); len(problems) != 0 {
				t.Errorf("problems %q, want none", problems)
			}
		})
	}
}

func TestSelectionProblemsRefuseEveryOtherDispatch(t *testing.T) {
	t.Parallel()
	m := provenanceManifest()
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
			problems := selectionProblems(m, r)
			for _, want := range c.want {
				if !hasProblem(problems, want) {
					t.Errorf("problems %q, want one naming %q", problems, want)
				}
			}
		})
	}
}

func TestSelectionProblemsTakeEachSuiteTheRouteOfItsClass(t *testing.T) {
	t.Parallel()
	m := provenanceManifest()
	if problems := selectionProblems(m, pullRequestRun("test-x86_64")); len(problems) != 0 {
		t.Errorf("a fast suite from the pull request's own run: problems %q, want none", problems)
	}
	for _, c := range []struct {
		name string
		run  func() *runRecord
		want string
	}{
		{"a slow suite from the pull request's own run", func() *runRecord { return pullRequestRun("test-arm64") }, "slow suite test-arm64 needs a one-job dispatch"},
		{"a fast suite from a one-job dispatch", func() *runRecord {
			r := oneJobDispatch(t, "head", namedCommit)
			r.Suites = []string{"test-x86_64"}
			r.Selection.Inputs["job"] = json.RawMessage(`"test-x86_64"`)
			r.Applied.Started = []string{"test-x86_64"}
			return r
		}, "fast suite test-x86_64 needs the pull request's own run"},
		{"a pull request run whose selection.json is of its head, not the merge commit it ran", func() *runRecord {
			r := pullRequestRun("test-x86_64")
			r.Applied.HeadSHA = pullHead
			return r
		}, "selection.json of commit " + pullHead},
		{"a pull request run on another route", func() *runRecord {
			r := pullRequestRun("test-x86_64")
			r.Applied.Route = "group"
			return r
		}, "route group"},
		{"a pull request run as the base", func() *runRecord {
			r := pullRequestRun("test-x86_64")
			r.Side = "base"
			return r
		}, "a pull_request run supplies no base evidence"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if problems := selectionProblems(m, c.run()); !hasProblem(problems, c.want) {
				t.Errorf("problems %q, want one naming %q", problems, c.want)
			}
		})
	}
}

func TestCheckInputsLetsOnlyTheirExceptionsDiffer(t *testing.T) {
	t.Parallel()
	inputs := func(job, requestID, migrationBase string) map[string]string {
		return map[string]string{"job": job, "request_id": requestID, "migration-base": migrationBase, "fresh": "false"}
	}
	report := func(name string) preparedReport {
		return preparedReport{input: reportInput{Name: name}, source: sourceInput{JobName: "test-arm64 (4)"}}
	}
	for _, c := range []struct {
		name       string
		head, base map[string]string
		started    []string
		keys       []string
		want       string
	}{
		{"request_id alone", inputs("test-arm64", "a1", ""), inputs("test-arm64", "b2", ""), []string{"test-arm64"}, nil, ""},
		{"job, against a one-job baseline of the report's suite", inputs("", "", ""), inputs("test-arm64", "b2", ""), []string{"test-arm64"}, []string{"job"}, ""},
		{"migration-base", inputs("test-arm64", "", ""), inputs("test-arm64", "", baseSHA), []string{"test-arm64"}, []string{"migration-base"}, ""},
		{"job, against a baseline whose selection started another job", inputs("", "", ""), inputs("test-arm64", "", ""), []string{"test-x86_64"}, []string{"job"},
			"report head-r: input job differs from base run 2, whose requested job test-arm64, applied job [test-x86_64] and report suite test-arm64 do not agree"},
		{"job, with no exception", inputs("", "", ""), inputs("test-arm64", "", ""), []string{"test-arm64"}, nil, "report head-r: inputs [job] differ from base run 2 with no exception"},
		{"fresh, which no exception names", map[string]string{"fresh": "true"}, map[string]string{"fresh": "false"}, []string{"test-arm64"}, []string{"job"},
			"report head-r: inputs [fresh] differ from base run 2 with no exception"},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := provenanceManifest()
			if c.keys != nil {
				m.InputExceptions = []inputException{{Reports: []string{"base-r", "head-r"}, Keys: c.keys}}
			}
			head := &runRecord{RunID: 1, Side: "head", Suites: []string{"test-arm64"}, Inputs: c.head, reports: []preparedReport{report("head-r")}}
			base := &runRecord{RunID: 2, Side: "base", Suites: []string{"test-arm64"}, Inputs: c.base, reports: []preparedReport{report("base-r")},
				Selection: &eventFields{EventName: "workflow_dispatch", Inputs: map[string]json.RawMessage{"job": json.RawMessage(`"` + c.base["job"] + `"`)}},
				Applied:   &appliedSelection{Route: "named", Started: c.started}}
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

func TestValidateTakesInputExceptionsOfMigrationBaseAndJob(t *testing.T) {
	t.Parallel()
	member := memberInput{Path: "events.jsonl", SHA256: strings.Repeat("a", 64), Bytes: 1}
	for _, c := range []struct {
		key     string
		refused bool
	}{{"migration-base", false}, {"job", false}, {"two-builds-previous", true}, {"request_id", true}, {"fresh", true}} {
		m := provenanceManifest()
		m.Schema, m.Repository, m.Profile = 1, proofRepository, "runs-recorded-v1"
		m.Binding = consumerBinding{Consumer: "c", Population: "p"}
		m.Sources = []sourceInput{{Key: "s", RunID: 1, Attempt: 1, HeadSHA: namedCommit, JobID: 1, JobName: "test-arm64 (1)",
			Artifact: &artifactInput{ID: 1, Name: "events", SHA256: strings.Repeat("b", 64), Bytes: 1, Members: []memberInput{member}}}}
		m.Reports = []reportInput{{Name: "head-r", Side: "head", Package: "github.com/sjawhar/envoy/internal/bus", Configuration: "c", Format: "go-json",
			Data: inputRef{"s", member.Path}, NativeCommand: []string{"go", "test", "-json", "-count=1", "./internal/bus/"}}}
		m.InputExceptions = []inputException{{Reports: []string{"head-r"}, Keys: []string{c.key}}}
		if err := m.validate(); (err != nil) != c.refused {
			t.Errorf("an input exception of %s: %v, want refused %t", c.key, err, c.refused)
		}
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
