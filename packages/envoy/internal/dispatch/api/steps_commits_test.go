package api

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	headX = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678"
	headY = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1"
	headZ = "c3d4e5f60718293a4b5c6d7e8f9012345678a1b2"
)

var commitSetVersions = []string{"/api/v1", "/api/v2"}

func commitSetPath(version, issue, id string) string {
	return version + "/issues/" + issue + "/steps/" + id + "/commit-set"
}

func putCommits(t *testing.T, handler *daemonStepHandler, version, issue, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return daemonStepRequest(t, handler, commitSetPath(version, issue, id), body)
}

func putCommitsOK(t *testing.T, handler *daemonStepHandler, version, issue, id string, body any) model.StepRecord {
	t.Helper()
	response := putCommits(t, handler, version, issue, id, body)
	if response.Code != http.StatusOK {
		t.Fatalf("write the commits of step %s of %s at %s: status=%d body=%s, want 200", id, issue, version, response.Code, response.Body.String())
	}
	return decodeBody[model.StepRecord](t, response)
}

func commitsOf(record model.StepRecord) string {
	return strings.Join([]string{ptrText(record.StartCommit), ptrText(record.EndCommit), ptrText(record.FixCheck)}, " ")
}

func v2StepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/steps: status=%d body=%s", issue, listed.Code, listed.Body.String())
	}
	return decodeBody[page[model.StepRecord]](t, listed).Items
}

func TestTheCommitsRouteWritesEachFieldOnce(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newStepTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			first, fix, tester := uuid.NewString(), uuid.NewString(), uuid.NewString()

			putStepOK(t, handler, issue, first, implementerStart(daemon))
			started := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), map[string]any{"start_commit": headX}))
			if ptrText(started.StartCommit) != headX || started.EndCommit != nil || started.StartedAt == nil {
				t.Fatalf("the start commit answers %s, want start_commit %s beside the run's start and no end_commit", asJSON(t, started), headX)
			}
			putStepOK(t, handler, issue, first, implementerEnd(daemon, "failed", stepEnd))
			ended := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), map[string]any{"end_commit": headY}))
			if ptrText(ended.StartCommit) != headX || ptrText(ended.EndCommit) != headY || ended.Result != "failed" {
				t.Fatalf("the end commit answers %s, want %s to %s beside the run's result", asJSON(t, ended), headX, headY)
			}
			for _, again := range []struct {
				name string
				body map[string]any
			}{
				{"a second end", map[string]any{"end_commit": headZ}},
				{"the same commits again", map[string]any{"start_commit": headX, "end_commit": headY}},
			} {
				answer := putCommitsOK(t, handler, version, issue, first, withFields(stepIdentity(daemon), again.body))
				if ptrText(answer.StartCommit) != headX || ptrText(answer.EndCommit) != headY {
					t.Fatalf("%s answers %s, want the first, %s to %s", again.name, asJSON(t, answer), headX, headY)
				}
			}

			putStepOK(t, handler, issue, fix, withFields(implementerStart(daemon), map[string]any{"started_at": stepEnd}))
			fixed := putCommitsOK(t, handler, version, issue, fix, withFields(stepIdentity(daemon), map[string]any{"start_commit": headY, "fix_check": "k-ci"}))
			if ptrText(fixed.FixCheck) != "k-ci" || ptrText(fixed.StartCommit) != headY || fixed.Attempt != 2 {
				t.Fatalf("the fix's commits answer %s, want the step's second run, a fix of k-ci started at %s", asJSON(t, fixed), headY)
			}
			unwritten := putStepOK(t, handler, issue, tester, withFields(implementerStart(daemon), map[string]any{
				"step": 3, "role": "tester", "type": "testing", "start_commit": headZ, "end_commit": headZ, "fix_check": "k-ci",
			}))
			if unwritten.StartCommit != nil || unwritten.EndCommit != nil || unwritten.FixCheck != nil {
				t.Fatalf("the step route answers %s, want no commit and no check: the commits have a route of their own", asJSON(t, unwritten))
			}

			want := map[string]string{
				first:  headX + " " + headY + " null",
				fix:    headY + " null k-ci",
				tester: "null null null",
			}
			for _, read := range []struct {
				name string
				runs []model.StepRecord
			}{{"GET /api/v1/issues/{key}/steps", stepsOf(t, handler, issue)}, {"GET /api/v2/issues/{key}/steps", v2StepsOf(t, handler, issue)}} {
				got := map[string]string{}
				for _, record := range read.runs {
					got[record.ID] = commitsOf(record)
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s lists start_commit, end_commit, fix_check %v, want %v", read.name, got, want)
				}
			}
			raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
			for _, member := range []string{`"start_commit":null`, `"end_commit":null`, `"fix_check":null`} {
				if !strings.Contains(raw, member) {
					t.Fatalf("the read %s does not carry %s for a record that holds none", raw, member)
				}
			}
		})
	}
}

func TestACommitsWriteRefusesItsBadValues(t *testing.T) {
	t.Parallel()
	daemon := daemonSessionOf("LEG")
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newStepTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps refused at "+version)
			other := createAdvancingIssue(t, handler, map[string]any{"project": "LEG", "title": "A run of another issue", "force": true}, "alice").Key
			retro, elsewhere := uuid.NewString(), uuid.NewString()
			putStepOK(t, handler, issue, retro, withFields(retroIdentity(daemon, 1), map[string]any{"started_at": stepStart}))
			putStepOK(t, handler, other, elsewhere, implementerStart(daemon))

			for _, row := range []struct {
				name   string
				target string
				body   map[string]any
				code   apicode.Code
			}{
				{"a start_commit of 39 digits", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"start_commit": headX[:39]}), apicode.StepInput},
				{"an end_commit in upper case", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"end_commit": strings.ToUpper(headY)}), apicode.StepInput},
				{"a fix_check of a retro", commitSetPath(version, issue, uuid.NewString()),
					withFields(retroIdentity(daemon, 1), map[string]any{"fix_check": "k-ci"}), apicode.StepInput},
				{"a fix_check of a merge", commitSetPath(version, issue, uuid.NewString()),
					withFields(retroIdentity(daemon, 1), map[string]any{"kind": "merge", "fix_check": "k-ci"}), apicode.StepInput},
				{"a fix_check of a record held as a retro", commitSetPath(version, issue, retro),
					map[string]any{"actor": daemon, "fix_check": "k-ci"}, apicode.StepInput},
				{"a fix_check holding U+0000", commitSetPath(version, issue, uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"fix_check": "k\x00ci"}), apicode.NULCharacter},
				{"an undeclared query key", commitSetPath(version, issue, retro) + "?zz_undeclared=1",
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.QueryKeyUnknown},
				{"an issue that does not exist", commitSetPath(version, "LEG-99999", uuid.NewString()),
					withFields(stepIdentity(daemon), map[string]any{"start_commit": headX}), apicode.IssueNotFound},
				{"a writer other than the issue's daemon", commitSetPath(version, issue, retro),
					map[string]any{"actor": daemonSessionOf("OTHER"), "start_commit": headX}, apicode.StepWriter},
				{"a run of another issue", commitSetPath(version, issue, elsewhere),
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.StepOtherIssue},
				{"commits that name no identity to an id no record has", commitSetPath(version, issue, uuid.NewString()),
					map[string]any{"actor": daemon, "start_commit": headX}, apicode.StepNotFound},
			} {
				t.Run(row.name, func(t *testing.T) {
					var response *httptest.ResponseRecorder
					switch row.code {
					case apicode.IssueNotFound:
						response = dispatchRequest(t, handler, http.MethodPut, row.target, row.body, "alice")
					case apicode.StepWriter:
						response = sessionRequest(t, handler, http.MethodPut, row.target, row.body)
					default:
						response = daemonStepRequest(t, handler, row.target, row.body)
					}
					expectRefusal(t, row.name, response, row.code.Status(), row.code.Name())
				})
			}
			if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != retro || commitsOf(steps[0]) != "null null null" {
				t.Fatalf("the refused writes left %s, want the one retro and no commit or check", asJSON(t, steps))
			}
			if record := stepOf(t, handler, other, elsewhere); commitsOf(record) != "null null null" {
				t.Fatalf("the refused write of a run of %s left it %s, want no commit and no check", other, commitsOf(record))
			}

			landed := putCommitsOK(t, handler, version, issue, uuid.NewString(), withFields(stepIdentity(daemon), map[string]any{
				"start_commit": headX, "end_commit": headY, "fix_check": "check 1: the unit job",
			}))
			if commitsOf(landed) != headX+" "+headY+" check 1: the unit job" {
				t.Fatalf("the write in its forms answers %s, want each value as written", asJSON(t, landed))
			}
			retroStarted := putCommitsOK(t, handler, version, issue, retro, map[string]any{"actor": daemon, "start_commit": headX})
			if ptrText(retroStarted.StartCommit) != headX || retroStarted.Kind != "retro" {
				t.Fatalf("a retro's commit answers %s, want the retro started at %s: any run takes its commits", asJSON(t, retroStarted), headX)
			}
		})
	}
}

func TestTheCommitsRouteRefusesAnotherWriter(t *testing.T) {
	t.Parallel()
	commits := map[string]any{"start_commit": headX, "fix_check": "k-ci"}
	for _, version := range commitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := newStepTestHandler(t)
			issue := createTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			recorded := uuid.NewString()
			putStepOK(t, handler, issue, recorded, implementerStart(daemonSessionOf("LEG")))

			for _, id := range []string{recorded, uuid.NewString()} {
				person := dispatchRequest(t, handler, http.MethodPut, commitSetPath(version, issue, id), withFields(stepIdentity(nil), commits), "alice")
				expectRefusal(t, "a person's commits of "+id, person, http.StatusForbidden, apicode.StepWriter.Name())
				for _, session := range []string{legionDaemonSessionPrefix + "OTHER", "ses_agent"} {
					refused := sessionRequest(t, handler, http.MethodPut, commitSetPath(version, issue, id), withFields(stepIdentity(map[string]any{"kind": "session", "id": session}), commits))
					expectRefusal(t, "the commits of "+id+" as "+session, refused, http.StatusForbidden, apicode.StepWriter.Name())
				}
			}
			if steps := stepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != recorded || steps[0].StartCommit != nil || steps[0].FixCheck != nil {
				t.Fatalf("the refused writes left %s, want the one run %s, with no commit and no check", asJSON(t, steps), recorded)
			}

			written := putCommitsOK(t, handler, version, issue, recorded, withFields(stepIdentity(daemonSessionOf("LEG")), commits))
			if ptrText(written.StartCommit) != headX || ptrText(written.FixCheck) != "k-ci" {
				t.Fatalf("the daemon's write answers %s, want start_commit %s and fix_check k-ci", asJSON(t, written), headX)
			}
		})
	}

	checkStepRouteRequiresProof(t, "", map[string]any{"result": "passed", "ended_at": stepEnd},
		func(t *testing.T, run workflowstore.StepRead) {
			if run.Result != "passed" || run.EndedAt == nil || !run.EndedAt.Equal(stepEnd) {
				t.Errorf("proven step did not store the passing result: %s", asJSON(t, run))
			}
		})
	checkStepRouteRequiresProof(t, "/commit-set", map[string]any{"start_commit": headX, "end_commit": headY},
		func(t *testing.T, run workflowstore.StepRead) {
			if run.StartCommit != headX || run.EndCommit != headY {
				t.Errorf("proven commit-set did not store start and end commits: %s", asJSON(t, run))
			}
		})
}

func TestTheProjectReadCountsFixes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		secondChecked bool
		fixes         int
	}{
		{"two runs naming a check", true, 2},
		{"the control: one of them names none", false, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			handler, database, _, _ := newStepTestServer(t, testServerOptions{})
			issues := createListedIssues(t, handler, "LEG", 2)
			fixed, plain := issues[0], issues[1]
			daemon := daemonSessionOf("LEG")
			recordRuns(t, handler, "LEG", fixed,
				run{"step", "implementer", 2, new(at(0)), new(at(10)), "passed"},
				run{"step", "tester", 3, new(at(10)), new(at(20)), "failed"},
			)
			for index, checked := range []bool{true, row.secondChecked} {
				id := recordRuns(t, handler, "LEG", fixed, run{"step", "implementer", 2, new(at(30 + 10*index)), new(at(35 + 10*index)), "passed"})[0]
				commits := map[string]any{"start_commit": headX, "end_commit": headY}
				if checked {
					commits["fix_check"] = "k-ci"
				}
				putCommitsOK(t, handler, commitSetVersions[index], fixed, id, withFields(stepIdentity(daemon), commits))
			}
			recordRuns(t, handler, "LEG", plain, run{"step", "implementer", 2, new(at(0)), new(at(10)), "passed"})
			for index, key := range []string{fixed, plain} {
				closeIssue(t, handler, key)
				if _, err := database.Pool.Exec(context.Background(), "update issues set closed_at = $2 where key = $1", key, at(1000+index)); err != nil {
					t.Fatalf("close %s: %v", key, err)
				}
			}

			want := map[string][2]int{fixed: {row.fixes, 1}, plain: {0, 0}}
			v1 := map[string][2]int{}
			for _, issue := range readPlans(t, handler, "LEG", "").Issues {
				v1[issue.Issue] = [2]int{issue.Fixes, issue.FailedSteps}
			}
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/projects/LEG/plans: status=%d body=%s", listed.Code, listed.Body.String())
			}
			v2 := map[string][2]int{}
			for _, issue := range decodeBody[page[model.FinishedIssue]](t, listed).Items {
				v2[issue.Issue] = [2]int{issue.Fixes, issue.FailedSteps}
			}
			for _, read := range []struct {
				name   string
				counts map[string][2]int
			}{{"GET /api/v1/projects/LEG/plans", v1}, {"GET /api/v2/projects/LEG/plans", v2}} {
				if !maps.Equal(read.counts, want) {
					t.Errorf("%s counts fixes and failed_steps %v, want %v", read.name, read.counts, want)
				}
			}
			raw := dispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans", nil, "alice").Body.String()
			if !strings.Contains(raw, `"fixes":0`) {
				t.Fatalf("the read %s does not carry \"fixes\":0 for the issue with no fix", raw)
			}
		})
	}
}
