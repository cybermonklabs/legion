//go:build testhooks

package issues_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

const (
	headZ = "c3d4e5f60718293a4b5c6d7e8f9012345678a1b2"
)

func commitsOf(record model.StepRecord) string {
	return strings.Join([]string{apitest.PtrText(record.StartCommit), apitest.PtrText(record.EndCommit), apitest.PtrText(record.FixCheck)}, " ")
}

func v2StepsOf(t *testing.T, handler http.Handler, issue string) []model.StepRecord {
	t.Helper()
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/steps?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/steps: status=%d body=%s", issue, listed.Code, listed.Body.String())
	}
	return apitest.DecodeBody[core.PageForTest[model.StepRecord]](t, listed).Items
}

func TestTheCommitsRouteWritesEachFieldOnce(t *testing.T) {
	t.Parallel()
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range apitest.CommitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewStepTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			first, fix, tester := uuid.NewString(), uuid.NewString(), uuid.NewString()

			apitest.PutStepOK(t, handler, issue, first, apitest.ImplementerStart(daemon))
			started := apitest.PutCommitsOK(t, handler, version, issue, first, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX}))
			if apitest.PtrText(started.StartCommit) != apitest.HeadX || started.EndCommit != nil || started.StartedAt == nil {
				t.Fatalf("the start commit answers %s, want start_commit %s beside the run's start and no end_commit", apitest.AsJSON(t, started), apitest.HeadX)
			}
			apitest.PutStepOK(t, handler, issue, first, apitest.ImplementerEnd(daemon, "failed", apitest.StepEnd))
			ended := apitest.PutCommitsOK(t, handler, version, issue, first, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"end_commit": apitest.HeadY}))
			if apitest.PtrText(ended.StartCommit) != apitest.HeadX || apitest.PtrText(ended.EndCommit) != apitest.HeadY || ended.Result != "failed" {
				t.Fatalf("the end commit answers %s, want %s to %s beside the run's result", apitest.AsJSON(t, ended), apitest.HeadX, apitest.HeadY)
			}
			for _, again := range []struct {
				name string
				body map[string]any
			}{
				{"a second end", map[string]any{"end_commit": headZ}},
				{"the same commits again", map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY}},
			} {
				answer := apitest.PutCommitsOK(t, handler, version, issue, first, apitest.WithFields(apitest.StepIdentity(daemon), again.body))
				if apitest.PtrText(answer.StartCommit) != apitest.HeadX || apitest.PtrText(answer.EndCommit) != apitest.HeadY {
					t.Fatalf("%s answers %s, want the first, %s to %s", again.name, apitest.AsJSON(t, answer), apitest.HeadX, apitest.HeadY)
				}
			}

			apitest.PutStepOK(t, handler, issue, fix, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{"started_at": apitest.StepEnd}))
			fixed := apitest.PutCommitsOK(t, handler, version, issue, fix, apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadY, "fix_check": "k-ci"}))
			if apitest.PtrText(fixed.FixCheck) != "k-ci" || apitest.PtrText(fixed.StartCommit) != apitest.HeadY || fixed.Attempt != 2 {
				t.Fatalf("the fix's commits answer %s, want the step's second run, a fix of k-ci started at %s", apitest.AsJSON(t, fixed), apitest.HeadY)
			}
			unwritten := apitest.PutStepOK(t, handler, issue, tester, apitest.WithFields(apitest.ImplementerStart(daemon), map[string]any{
				"step": 3, "role": "tester", "type": "testing", "start_commit": headZ, "end_commit": headZ, "fix_check": "k-ci",
			}))
			if unwritten.StartCommit != nil || unwritten.EndCommit != nil || unwritten.FixCheck != nil {
				t.Fatalf("the step route answers %s, want no commit and no check: the commits have a route of their own", apitest.AsJSON(t, unwritten))
			}

			want := map[string]string{
				first:  apitest.HeadX + " " + apitest.HeadY + " null",
				fix:    apitest.HeadY + " null k-ci",
				tester: "null null null",
			}
			for _, read := range []struct {
				name string
				runs []model.StepRecord
			}{{"GET /api/v1/issues/{key}/steps", apitest.StepsOf(t, handler, issue)}, {"GET /api/v2/issues/{key}/steps", v2StepsOf(t, handler, issue)}} {
				got := map[string]string{}
				for _, record := range read.runs {
					got[record.ID] = commitsOf(record)
				}
				if !maps.Equal(got, want) {
					t.Errorf("%s lists start_commit, end_commit, fix_check %v, want %v", read.name, got, want)
				}
			}
			raw := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/steps", nil, "alice").Body.String()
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
	daemon := apitest.DaemonSessionOf("LEG")
	for _, version := range apitest.CommitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewStepTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps refused at "+version)
			other := apitest.CreateIssue(t, handler, map[string]any{"project": "LEG", "title": "A run of another issue", "force": true}, "alice").Key
			retro, elsewhere := uuid.NewString(), uuid.NewString()
			apitest.PutStepOK(t, handler, issue, retro, apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"started_at": apitest.StepStart}))
			apitest.PutStepOK(t, handler, other, elsewhere, apitest.ImplementerStart(daemon))

			for _, row := range []struct {
				name   string
				target string
				body   map[string]any
				code   apicode.Code
			}{
				{"a start_commit of 39 digits", apitest.CommitSetPath(version, issue, uuid.NewString()),
					apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX[:39]}), apicode.StepInput},
				{"an end_commit in upper case", apitest.CommitSetPath(version, issue, uuid.NewString()),
					apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"end_commit": strings.ToUpper(apitest.HeadY)}), apicode.StepInput},
				{"a fix_check of a retro", apitest.CommitSetPath(version, issue, uuid.NewString()),
					apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"fix_check": "k-ci"}), apicode.StepInput},
				{"a fix_check of a merge", apitest.CommitSetPath(version, issue, uuid.NewString()),
					apitest.WithFields(apitest.RetroIdentity(daemon, 1), map[string]any{"kind": "merge", "fix_check": "k-ci"}), apicode.StepInput},
				{"a fix_check of a record held as a retro", apitest.CommitSetPath(version, issue, retro),
					map[string]any{"actor": daemon, "fix_check": "k-ci"}, apicode.StepInput},
				{"a fix_check holding U+0000", apitest.CommitSetPath(version, issue, uuid.NewString()),
					apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"fix_check": "k\x00ci"}), apicode.NULCharacter},
				{"an undeclared query key", apitest.CommitSetPath(version, issue, retro) + "?zz_undeclared=1",
					map[string]any{"actor": daemon, "start_commit": apitest.HeadX}, apicode.QueryKeyUnknown},
				{"an issue that does not exist", apitest.CommitSetPath(version, "LEG-99999", uuid.NewString()),
					apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{"start_commit": apitest.HeadX}), apicode.IssueNotFound},
				{"a writer other than the issue's daemon", apitest.CommitSetPath(version, issue, retro),
					map[string]any{"actor": apitest.DaemonSessionOf("OTHER"), "start_commit": apitest.HeadX}, apicode.StepWriter},
				{"a run of another issue", apitest.CommitSetPath(version, issue, elsewhere),
					map[string]any{"actor": daemon, "start_commit": apitest.HeadX}, apicode.StepOtherIssue},
				{"commits that name no identity to an id no record has", apitest.CommitSetPath(version, issue, uuid.NewString()),
					map[string]any{"actor": daemon, "start_commit": apitest.HeadX}, apicode.StepNotFound},
			} {
				t.Run(row.name, func(t *testing.T) {
					var response *httptest.ResponseRecorder
					switch row.code {
					case apicode.IssueNotFound:
						response = apitest.DispatchRequest(t, handler, http.MethodPut, row.target, row.body, "alice")
					case apicode.StepWriter:
						response = apitest.SessionRequest(t, handler, http.MethodPut, row.target, row.body)
					default:
						response = apitest.DaemonStepRequest(t, handler, row.target, row.body)
					}
					apitest.RequireRefused(t, response, row.code.Status(), row.code.Name())
				})
			}
			if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != retro || commitsOf(steps[0]) != "null null null" {
				t.Fatalf("the refused writes left %s, want the one retro and no commit or check", apitest.AsJSON(t, steps))
			}
			if record := apitest.StepOf(t, handler, other, elsewhere); commitsOf(record) != "null null null" {
				t.Fatalf("the refused write of a run of %s left it %s, want no commit and no check", other, commitsOf(record))
			}

			landed := apitest.PutCommitsOK(t, handler, version, issue, uuid.NewString(), apitest.WithFields(apitest.StepIdentity(daemon), map[string]any{
				"start_commit": apitest.HeadX, "end_commit": apitest.HeadY, "fix_check": "check 1: the unit job",
			}))
			if commitsOf(landed) != apitest.HeadX+" "+apitest.HeadY+" check 1: the unit job" {
				t.Fatalf("the write in its forms answers %s, want each value as written", apitest.AsJSON(t, landed))
			}
			retroStarted := apitest.PutCommitsOK(t, handler, version, issue, retro, map[string]any{"actor": daemon, "start_commit": apitest.HeadX})
			if apitest.PtrText(retroStarted.StartCommit) != apitest.HeadX || retroStarted.Kind != "retro" {
				t.Fatalf("a retro's commit answers %s, want the retro started at %s: any run takes its commits", apitest.AsJSON(t, retroStarted), apitest.HeadX)
			}
		})
	}
}

func TestTheCommitsRouteRefusesAnotherWriter(t *testing.T) {
	t.Parallel()
	commits := map[string]any{"start_commit": apitest.HeadX, "fix_check": "k-ci"}
	for _, version := range apitest.CommitSetVersions {
		t.Run(version, func(t *testing.T) {
			handler := testserver.NewStepTestHandler(t)
			issue := testserver.CreateTestIssue(t, handler, "LEG", "A run of steps written at "+version)
			recorded := uuid.NewString()
			apitest.PutStepOK(t, handler, issue, recorded, apitest.ImplementerStart(apitest.DaemonSessionOf("LEG")))

			for _, id := range []string{recorded, uuid.NewString()} {
				person := apitest.DispatchRequest(t, handler, http.MethodPut, apitest.CommitSetPath(version, issue, id), apitest.WithFields(apitest.StepIdentity(nil), commits), "alice")
				t.Run("a person's commits of "+id, func(t *testing.T) {
					apitest.RequireRefused(t, person, http.StatusForbidden, apicode.StepWriter.Name())
				})
				for _, session := range []string{core.LegionDaemonSessionPrefixForTest + "OTHER", "ses_agent"} {
					refused := apitest.SessionRequest(t, handler, http.MethodPut, apitest.CommitSetPath(version, issue, id), apitest.WithFields(apitest.StepIdentity(map[string]any{"kind": "session", "id": session}), commits))
					t.Run("the commits of "+id+" as "+session, func(t *testing.T) {
						apitest.RequireRefused(t, refused, http.StatusForbidden, apicode.StepWriter.Name())
					})
				}
			}
			if steps := apitest.StepsOf(t, handler, issue); len(steps) != 1 || steps[0].ID != recorded || steps[0].StartCommit != nil || steps[0].FixCheck != nil {
				t.Fatalf("the refused writes left %s, want the one run %s, with no commit and no check", apitest.AsJSON(t, steps), recorded)
			}

			written := apitest.PutCommitsOK(t, handler, version, issue, recorded, apitest.WithFields(apitest.StepIdentity(apitest.DaemonSessionOf("LEG")), commits))
			if apitest.PtrText(written.StartCommit) != apitest.HeadX || apitest.PtrText(written.FixCheck) != "k-ci" {
				t.Fatalf("the daemon's write answers %s, want start_commit %s and fix_check k-ci", apitest.AsJSON(t, written), apitest.HeadX)
			}
		})
	}

	checkStepRouteRequiresProof(t, "", map[string]any{"result": "passed", "ended_at": apitest.StepEnd},
		func(t *testing.T, run workflowstore.StepRead) {
			if run.Result != "passed" || run.EndedAt == nil || !run.EndedAt.Equal(apitest.StepEnd) {
				t.Errorf("proven step did not store the passing result: %s", apitest.AsJSON(t, run))
			}
		})
	checkStepRouteRequiresProof(t, "/commit-set", map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY},
		func(t *testing.T, run workflowstore.StepRead) {
			if run.StartCommit != apitest.HeadX || run.EndCommit != apitest.HeadY {
				t.Errorf("proven commit-set did not store start and end commits: %s", apitest.AsJSON(t, run))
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
			handler, database, _, _ := testserver.NewStepTestServer(t, testserver.TestServerOptions{})
			issues := apitest.CreateListedIssues(t, handler, "LEG", 2)
			fixed, plain := issues[0], issues[1]
			daemon := apitest.DaemonSessionOf("LEG")
			apitest.RecordRuns(t, handler, "LEG", fixed,
				apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(0)), Ended: new(apitest.At(10)), Result: "passed"},
				apitest.Run{Kind: "step", Role: "tester", Place: 3, Started: new(apitest.At(10)), Ended: new(apitest.At(20)), Result: "failed"},
			)
			for index, checked := range []bool{true, row.secondChecked} {
				id := apitest.RecordRuns(t, handler, "LEG", fixed, apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(30 + 10*index)), Ended: new(apitest.At(35 + 10*index)), Result: "passed"})[0]
				commits := map[string]any{"start_commit": apitest.HeadX, "end_commit": apitest.HeadY}
				if checked {
					commits["fix_check"] = "k-ci"
				}
				apitest.PutCommitsOK(t, handler, apitest.CommitSetVersions[index], fixed, id, apitest.WithFields(apitest.StepIdentity(daemon), commits))
			}
			apitest.RecordRuns(t, handler, "LEG", plain, apitest.Run{Kind: "step", Role: "implementer", Place: 2, Started: new(apitest.At(0)), Ended: new(apitest.At(10)), Result: "passed"})
			for index, key := range []string{fixed, plain} {
				apitest.CloseIssue(t, handler, key)
				if _, err := database.Pool.Exec(context.Background(), "update issues set closed_at = $2 where key = $1", key, apitest.At(1000+index)); err != nil {
					t.Fatalf("close %s: %v", key, err)
				}
			}

			want := map[string][2]int{fixed: {row.fixes, 1}, plain: {0, 0}}
			v1 := map[string][2]int{}
			for _, issue := range apitest.ReadPlans(t, handler, "LEG", "").Issues {
				v1[issue.Issue] = [2]int{issue.Fixes, issue.FailedSteps}
			}
			listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/LEG/plans", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("GET /api/v2/projects/LEG/plans: status=%d body=%s", listed.Code, listed.Body.String())
			}
			v2 := map[string][2]int{}
			for _, issue := range apitest.DecodeBody[core.PageForTest[model.FinishedIssue]](t, listed).Items {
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
			raw := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/projects/LEG/plans", nil, "alice").Body.String()
			if !strings.Contains(raw, `"fixes":0`) {
				t.Fatalf("the read %s does not carry \"fixes\":0 for the issue with no fix", raw)
			}
		})
	}
}
