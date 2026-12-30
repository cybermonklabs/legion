//go:build testhooks

package checks_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const branchNewestChecks = ":::check{#c9 when=\"after_merge\"}\n" +
	"Production runs the image of the merged commit.\n" +
	":::\n\n" +
	":::check{#d9 when=\"default_branch\"}\n" +
	"The trunk builds at the merged commit.\n" +
	":::\n"

const (
	branchNewestC = "1d0adea3bdada61b2c393bfd3bff5888093cbe8d"
	branchNewestH = "1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	branchNewestX = "7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a"
	branchNewestY = "7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b"
	branchNewestZ = "7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c"
	branchNewestW = "7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
)

type branchNewestStands = apitest.AfterMergeStands

type branchNewestRig struct {
	rig   *testserver.AfterMergeRig
	issue string
}

func newBranchNewestRig(t *testing.T) branchNewestRig {
	t.Helper()
	return newBranchNewestRigAt(t, branchNewestC)
}

func newBranchNewestRigAt(t *testing.T, commit string) branchNewestRig {
	t.Helper()
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "A check of the deploy", branchNewestChecks)
	rig.Github.Carry("main", commit, branchNewestX, branchNewestY, branchNewestZ)
	rig.Github.Hold(commit, branchNewestX, branchNewestY, branchNewestZ)
	rig.Github.Fail(branchNewestW)
	rig.Github.SetPull(31, apitest.AfterMergePull(issue, 31, branchNewestH, "legion/"+issue, "main", commit, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 31, branchNewestH, "merged", issue, "main")
	return branchNewestRig{rig: rig, issue: issue}
}

func (r branchNewestRig) Record(t *testing.T, check, role, verdict, commit string) string {
	t.Helper()
	return r.rig.Record(t, r.issue, check, role, verdict, commit)
}

func (r branchNewestRig) stands(t *testing.T, check string) branchNewestStands {
	t.Helper()
	read, held := r.rig.Read(t, r.issue)[check]
	if !held {
		t.Fatalf("the read of %s holds no check %s", r.issue, check)
	}
	return read.PassStands
}

func annotateTestResult(t *testing.T, handler http.Handler, later, earlier string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v2/results/"+later+"/supersession",
		apitest.SupersessionBody(earlier, "The second measurement repeats the check after a change to its environment."), "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("annotate the result: %d %s", response.Code, response.Body.String())
	}
}

func TestTheNewestResultDecidesACheckComparedWithABranch(t *testing.T) {
	t.Parallel()
	t.Run("a pass then two fails", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		rig.Record(t, "c9", "tester", "fail", branchNewestC)
		newer := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("the later fail alone leaves the pair unresolved: %+v", got)
		}
		annotateTestResult(t, rig.rig.Handler, newer, pass)
		if got := rig.stands(t, "c9"); got.Answer != "no" || got.Reason != "fail" ||
			!slices.Equal(got.Results, []string{newer}) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want no for the newest failure %s at %s", got, newer, branchNewestC)
		}
	})
	t.Run("the same lane cannot clear its failure by recording a later pass", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		const lane = "ses-same-lane"
		fail := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, lane,
			apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "Run against the original gateway."}))
		if got := rig.stands(t, "c9"); got.Answer != "no" || got.Reason != "fail" {
			t.Fatalf("before the second POST, pass_stands=%s reason=%s, want no/fail", got.Answer, got.Reason)
		}
		pass := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, lane,
			apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run": "A different run at the same commit."}))
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
			len(got.Results) != 2 || !slices.Contains(got.Results, pass.ID) || !slices.Contains(got.Results, fail.ID) ||
			got.Commit != branchNewestC {
			t.Fatalf("after the second POST, pass_stands=%s reason=%s results=%v, want unknown/pass_and_fail naming %s and %s at %s",
				got.Answer, got.Reason, got.Results, fail.ID, pass.ID, branchNewestC)
		}
	})
	t.Run("same recorded time", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		_, err := rig.rig.Database.Pool.Exec(t.Context(), `
			update check_results set recorded_at = (select recorded_at from check_results where id = $1)
			where id = $2`, fail, pass)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{fail, pass}
		slices.Sort(want)
		got := rig.stands(t, "c9")
		slices.Sort(got.Results)
		if got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
			!slices.Equal(got.Results, want) || got.Commit != branchNewestC {
			t.Fatalf("c9 answers %+v, want unknown and both tied results %v", got, want)
		}
		annotation := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession",
			apitest.SupersessionBody(fail, "Same-time records cannot supersede each other."), "alice")
		if annotation.Code != http.StatusBadRequest {
			t.Fatalf("annotate a tied result: status=%d body=%s", annotation.Code, annotation.Body.String())
		}
	})
	t.Run("superseded failure stays readable", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		other := rig.Record(t, "d9", "tester", "pass", branchNewestC)
		fail := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, "ses-failed-run",
			apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "observed": "Gateway returned 403.", "run_branch": "main"}))
		pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"observed": "Gateway returned 429 with Retry-After.", "run_branch": "main"}))
		before := testserver.SettledResultsCut(t, rig.rig.Database, rig.rig.Served)
		invalidID := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/not-a-result/supersession",
			apitest.SupersessionBody(fail.ID, "A valid explanation for a missing result."), "alice")
		if invalidID.Code != http.StatusNotFound {
			t.Errorf("supersede a malformed result ID: status=%d body=%s, want 404", invalidID.Code, invalidID.Body.String())
		}
		const reason = "The gateway was fixed before the isolated replay."
		path := "/api/v2/results/" + pass.ID + "/supersession"
		annotate := func(earlier, why string) int {
			t.Helper()
			response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, apitest.SupersessionBody(earlier, why), "alice")
			t.Logf("annotate as independent person: %d %s", response.Code, response.Body.String())
			return response.Code
		}
		for _, session := range []string{"ses-recovery-run", "ses-asserted-independent-reviewer"} {
			body := apitest.SupersessionBody(fail.ID, reason)
			body["actor"] = map[string]any{"kind": "session", "id": session, "proven": true}
			if rejected := apitest.BearerRequest(t, rig.rig.Handler, http.MethodPut, path, body); rejected.Code != http.StatusForbidden {
				t.Fatalf("an unbound bearer acting as %s annotates the recovery: %d %s, want 403", session, rejected.Code, rejected.Body.String())
			}
		}
		for _, why := range []string{" ", "x"} {
			if got := annotate(fail.ID, why); got != http.StatusBadRequest {
				t.Fatalf("inadequate supersession reason %q: status=%d, want 400", why, got)
			}
		}
		if got := annotate(other, reason); got != http.StatusBadRequest {
			t.Fatalf("another check is accepted as a predecessor: status=%d, want 400", got)
		}
		crossBranch := apitest.SupersessionBody(fail.ID, reason)
		crossBranch["earlier_context"] = map[string]string{"branch": "release", "environment": "Original gateway"}
		if rejected := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, crossBranch, "alice"); rejected.Code != http.StatusBadRequest {
			t.Fatalf("a run on a different branch is accepted: %d %s, want 400", rejected.Code, rejected.Body.String())
		}
		_, err := rig.rig.Database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'production', check_program = 'gateway' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := annotate(fail.ID, reason); got != http.StatusBadRequest {
			t.Fatalf("a different measured subject is accepted as a predecessor: status=%d, want 400", got)
		}
		_, err = rig.rig.Database.Pool.Exec(t.Context(), `
			update check_results set check_subject = 'code', check_program = '' where id = $1`, fail.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("before independent supersession the gateway measurements disagree: %+v", got)
		}
		for range 2 {
			if got := annotate(fail.ID, reason); got != http.StatusOK {
				t.Fatalf("record or retry the supersession: status=%d, want 200", got)
			}
		}
		if got := annotate(fail.ID, "A different reason."); got != http.StatusConflict {
			t.Fatalf("replace the recorded reason: status=%d, want 409", got)
		}
		var events int
		err = rig.rig.Database.Pool.QueryRow(t.Context(), `
			select count(*) from events where issue_key = $1 and type = 'result.superseded'
				and payload->>'result_id' = $2 and payload->>'supersedes' = $3`,
			rig.issue, pass.ID, fail.ID).Scan(&events)
		if err != nil || events != 1 {
			t.Fatalf("supersession wake events = %d, err=%v, want one after the original write and retry", events, err)
		}
		check := apitest.CheckOf(t, apitest.ReadResults(t, rig.rig.Handler, rig.issue), "c9")
		if len(check.Results) != 2 || check.Results[0].ID != pass.ID || check.Results[1].ID != fail.ID {
			t.Fatalf("results = %+v, want both measurements in recorded order", check.Results)
		}
		recovery, original := check.Results[0], check.Results[1]
		if recovery.Retracted != nil || original.Retracted != nil || original.Verdict != "fail" ||
			recovery.Verdict != "pass" || original.Supersession != nil || recovery.Supersession == nil ||
			recovery.Supersession.Supersedes != fail.ID || recovery.Supersession.Reason != reason ||
			recovery.Supersession.Actor.ID != "alice" ||
			recovery.Supersession.EarlierContext.Branch != "main" || recovery.Supersession.LaterContext.Branch != "main" ||
			recovery.Supersession.EarlierContext.Environment != "Original gateway" ||
			recovery.Supersession.LaterContext.Environment != "Repaired gateway" {
			t.Fatalf("the recorded measurements are %+v, want two intact measurements and the reason on the recovery", check.Results)
		}
		if got := rig.stands(t, "c9"); got.Answer != "yes" || !slices.Equal(got.Results, []string{pass.ID}) {
			t.Fatalf("c9 answers %+v after supersession, want the recovery alone", got)
		}
		url := testserver.WithAsOf(t, "/api/v1/issues/"+rig.issue+"/results", before)
		history := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, url, nil, "alice")
		if history.Code != http.StatusOK {
			t.Fatalf("read results at the earlier cut: status=%d body=%s", history.Code, history.Body.String())
		}
		asOf := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, history), "c9")
		if len(asOf.Results) != 2 || asOf.Results[0].ID != pass.ID || asOf.Results[1].ID != fail.ID ||
			asOf.Results[0].Supersession != nil || asOf.Results[1].Retracted != nil {
			t.Fatalf("at the earlier cut both original results should appear without the later annotation: %+v", asOf.Results)
		}
	})
	t.Run("retraction still removes a result from consideration", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		fail := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"})).ID
		pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
			apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"})).ID
		annotateTestResult(t, rig.rig.Handler, pass, fail)
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+pass+"/state",
			map[string]any{"state": "retracted", "reason": "The replay used the wrong input."}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("retract the later pass: status=%d body=%s", response.Code, response.Body.String())
		}
		check := apitest.CheckOf(t, apitest.ReadResults(t, rig.rig.Handler, rig.issue), "c9")
		if len(check.Results) != 2 || check.Results[0].ID != pass || check.Results[0].Retracted == nil ||
			check.PassStands.Answer != "no" || !slices.Equal(check.PassStands.Results, []string{fail}) {
			t.Fatalf("the retracted pass should remain readable and the original fail should count: %+v", check)
		}
	})
	t.Run("three commits", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.Record(t, "c9", "tester", "pass", branchNewestX)
		rig.Record(t, "c9", "tester", "fail", branchNewestY)
		atZ := rig.Record(t, "c9", "tester", "pass", branchNewestZ)
		if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Reason != "" || !slices.Equal(got.Roles, []string{"tester"}) ||
			!slices.Equal(got.Results, []string{atZ}) || got.Commit != branchNewestZ {
			t.Fatalf("c9 answers %+v, want yes from tester, decided by the pass at Z %s", got, atZ)
		}
	})
	t.Run("default_branch", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.Record(t, "d9", "tester", "pass", branchNewestX)
		atY := rig.Record(t, "d9", "tester", "fail", branchNewestY)
		if got := rig.stands(t, "d9"); got.Answer != "no" || got.Reason != "fail" ||
			!slices.Equal(got.Results, []string{atY}) || got.Commit != branchNewestY {
			t.Fatalf("d9 answers %+v, want no for fail, decided by the fail at Y %s", got, atY)
		}
	})
	t.Run("newest not placed", func(t *testing.T) {
		t.Parallel()
		rig := newBranchNewestRig(t)
		rig.Record(t, "c9", "tester", "pass", branchNewestC)
		atW := rig.rig.RecordKeyless(t, rig.issue, "c9", "tester", "fail", branchNewestW)
		rig.rig.Github.Fail(branchNewestW)
		rig.rig.Settle(t, rig.issue)
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "not_placed" ||
			!slices.Equal(got.Results, []string{atW}) || got.Commit != branchNewestW {
			t.Fatalf("c9 answers %+v, want unknown for not_placed, as Dispatch could not place the newest result %s", got, atW)
		}
	})
}

func TestSupersessionRequiresIndependentAuthentication(t *testing.T) {
	t.Parallel()
	options, github := testserver.AfterMergeGitHubOptions(t, nil)
	github.Carry("main", apitest.HeadCommit)
	rig := testserver.NewBrokerTokenRigOn(t, options)
	issue := testserver.IssueInRepository(t, rig.Handler, apitest.BrokerTestProject, "acme/widgets", "Independent result review")
	apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+issue.Key, "verification.md", branchNewestChecks)
	earlier := apitest.RecordResultAsSession(t, rig.Handler, issue.Key, "ses-earlier",
		apitest.ResultBody("c9", "fail", apitest.HeadCommit, map[string]any{"failed": 1, "run_branch": "main"}))

	writer := testserver.NewBrokerCaller(t)
	const writerToken = "result-writer"
	rig.Broker.Says(writerToken, apitest.LiveNamedToken(writer.Jkt))
	recording := rig.Serve(writer.Presenting(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results", writerToken,
		apitest.ResultBody("c9", "pass", apitest.HeadCommit, map[string]any{"run_branch": "main"})))
	if recording.Code != http.StatusCreated {
		t.Fatalf("record the writer's result: %d %s", recording.Code, recording.Body.String())
	}
	later := apitest.DecodeBody[apitest.RecordedResult](t, recording).Result
	apitest.RequireSessionProven(t, "the later result's actor", later.Actor, true)

	const explanation = "The replay used the same branch after the gateway recovered."
	path := "/api/v2/results/" + later.ID + "/supersession"
	response := rig.Serve(writer.Presenting(t, http.MethodPut, path, writerToken, apitest.SupersessionBody(earlier.ID, explanation)))
	if response.Code != http.StatusForbidden {
		t.Fatalf("a proved writer reviewed its own measurement: %d %s, want 403", response.Code, response.Body.String())
	}
	claimed := apitest.SupersessionBody(earlier.ID, explanation)
	claimed["actor"] = map[string]string{"kind": "session", "id": "ses-false-reviewer"}
	response = rig.Serve(writer.Presenting(t, http.MethodPut, path, writerToken, claimed))
	if response.Code != http.StatusForbidden || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("a proved writer asserted another session: %d %s, want 403 ACTOR_SESSION_MISMATCH", response.Code, response.Body.String())
	}
	response = apitest.DispatchRequest(t, rig.Handler, http.MethodPut, path, apitest.SupersessionBody(earlier.ID, explanation), apitest.BrokerTestPerson)
	if response.Code != http.StatusForbidden {
		t.Fatalf("the writer's authenticated owner reviewed its own measurement: %d %s, want 403", response.Code, response.Body.String())
	}

	reviewer := testserver.NewBrokerCaller(t)
	const reviewerToken = "independent-result-reviewer"
	reviewerIdentity := apitest.LiveNamedToken(reviewer.Jkt)
	reviewerIdentity.Session, reviewerIdentity.Person = "ses_0000000000bb", "bob"
	rig.Broker.Says(reviewerToken, reviewerIdentity)
	attestation := apitest.SupersessionBody(earlier.ID, explanation)
	attestation["attest_legacy_branches"] = true
	attestation["actor"] = map[string]any{"kind": "user", "id": "bob", "proven": true}
	response = rig.Serve(reviewer.Presenting(t, http.MethodPut, path, reviewerToken, attestation))
	if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), "only a signed-in person") {
		t.Fatalf("a distinct authenticated session submitted an attestation: %d %s, want 403 for a non-person", response.Code, response.Body.String())
	}
	response = rig.Serve(reviewer.Presenting(t, http.MethodPut, path, reviewerToken, apitest.SupersessionBody(earlier.ID, explanation)))
	if response.Code != http.StatusOK {
		t.Fatalf("the distinct proved reviewer was refused: %d %s", response.Code, response.Body.String())
	}
}

func TestSupersessionRejectsARecorderSwitchingToSharedBearer(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, "ses-gateway-failure",
		apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "git switch main && check-gateway"}))
	posted := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway"}), "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("record the operator's authenticated pass: %d %s", posted.Code, posted.Body.String())
	}
	const reason = "The gateway recovered and the repeated measurement passed."
	authored := apitest.DecodeBody[apitest.RecordedResult](t, posted).Result
	refused := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+authored.ID+"/supersession",
		apitest.SupersessionBody(fail.ID, reason), "alice")
	if refused.Code != http.StatusForbidden {
		t.Fatalf("self-review of the authenticated pass returned %d, want 403", refused.Code)
	}
	shared := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, "ses-alice-shared-bearer",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway --replay"}))
	claimed := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+shared.ID+"/supersession",
		apitest.SupersessionBody(fail.ID, reason), "alice")
	stands := rig.stands(t, "c9")
	if claimed.Code != http.StatusForbidden || stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("after the shared-bearer pass, cookie annotation returned %d and pass_stands=%s/%s, want 403 and unknown/pass_and_fail",
			claimed.Code, stands.Answer, stands.Reason)
	}
}

func TestSupersessionRejectsARelabelledRunBranch(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	rig.rig.Github.Carry("release", branchNewestC)
	post := func(actor, verdict, branch string) string {
		t.Helper()
		fields := map[string]any{"run": "git switch " + branch + " && check-gateway"}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
			apitest.ResultBody("c9", verdict, branchNewestC, fields), actor)
		if response.Code != http.StatusCreated {
			t.Fatalf("record the %s run on %s: %d %s", verdict, branch, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, response).Result.ID
	}
	earlier, later := post("alice", "fail", "main"), post("bob", "pass", "release")
	path := "/api/v2/results/" + later + "/supersession"
	const reason = "The gateway recovered and the repeated measurement passed."
	crossBranch := apitest.SupersessionBody(earlier, reason)
	crossBranch["later_context"] = map[string]string{"branch": "release", "environment": "Repaired gateway"}
	if response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, crossBranch, "alice"); response.Code != http.StatusBadRequest {
		t.Fatalf("the cross-branch declaration returned %d, want 400", response.Code)
	}
	relabelled := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, apitest.SupersessionBody(earlier, reason), "alice")
	stands := rig.stands(t, "c9")
	if relabelled.Code != http.StatusBadRequest || stands.Answer != "unknown" || stands.Reason != "pass_and_fail" {
		t.Fatalf("declaring both runs as main returned %d and pass_stands=%s/%s, want 400 and unknown/pass_and_fail for a recorded release run",
			relabelled.Code, stands.Answer, stands.Reason)
	}
	conflicting := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.issue+"/results",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{
			"run": "git switch release && check-gateway", "run_branch": "main",
		}), "bob")
	if conflicting.Code != http.StatusBadRequest {
		t.Fatalf("recording accepted a branch that disagrees with the run: %d %s", conflicting.Code, conflicting.Body.String())
	}
}

func TestSupersessionCanUseLegacyRecordedBranchWithoutVerifiedWriter(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, "ses-legacy-run",
		apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run": "git switch main && check-gateway"}))
	pass := apitest.RecordResultAsSession(t, rig.rig.Handler, rig.issue, "ses-legacy-run",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run": "git switch main && check-gateway --replay"}))
	if _, err := rig.rig.Database.Pool.Exec(t.Context(), `
		update check_results set recorded_at = null, run_branch = '' where id in ($1, $2)`, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	annotateTestResult(t, rig.rig.Handler, pass.ID, fail.ID)
	if got := rig.stands(t, "c9"); got.Answer != "yes" || !slices.Equal(got.Results, []string{pass.ID}) {
		t.Fatalf("the person-reviewed legacy pair with a recorded run branch answers %+v, want yes", got)
	}
}

func TestBET2750ArchivedResultsRequireSignedInBranchAttestation(t *testing.T) {
	t.Parallel()
	const (
		commit = "cdea829fc8dd3c9639ce3aae01071b29f284c3fe"
		failID = "aa9e1558-8673-4155-8cd3-c091f3956a1d"
		passID = "ce1c4a58-04c0-4f18-856f-a1d26f17f4d1"
		reason = "The gateway repair changed the response from 403 to 429."
	)
	rig := newBranchNewestRigAt(t, commit)
	check := apitest.CheckOf(t, apitest.ReadResults(t, rig.rig.Handler, rig.issue), "c9")
	_, err := rig.rig.Database.Pool.Exec(t.Context(), `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id,
			check_version, check_sha256, role, commit_sha, failed, verdict, session, actor, created_at, recorded_at, run_branch)
		values
			($1, $3, $3, $4, 'c9', $5, $6, '', $7, 1, 'fail', 'ses-archived-failure',
				'{"kind":"session","id":"ses-archived-failure","proven":true}', '2026-12-25T20:41:44.758749Z', null, ''),
			($2, $3, $3, $4, 'c9', $5, $6, '', $7, 0, 'pass', 'ses-archived-recovery',
				'{"kind":"session","id":"ses-archived-recovery","proven":true}', '2026-12-25T21:10:23.008225Z', null, '')`,
		failID, passID, rig.issue, check.ArtifactID, check.Version, check.SHA256, commit)
	if err != nil {
		t.Fatal(err)
	}
	if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" ||
		got.Commit != commit || !slices.Equal(got.Results, []string{passID, failID}) {
		t.Fatalf("the archived pair answers %+v before review, want unknown/pass_and_fail naming both original results", got)
	}
	before := testserver.SettledResultsCut(t, rig.rig.Database, rig.rig.Served)
	path := "/api/v2/results/" + passID + "/supersession"
	t.Run("no explicit attestation", func(t *testing.T) {
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, apitest.SupersessionBody(failID, reason), "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "attest_legacy_branches") {
			t.Errorf("historical branch labels without attestation: %d %s, want 400 naming attest_legacy_branches", response.Code, response.Body.String())
		}
		if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
			t.Fatalf("the unreviewed historical pair answers %+v, want unknown/pass_and_fail", got)
		}
	})
	t.Run("a commit name is not a branch attestation", func(t *testing.T) {
		body := apitest.SupersessionBody(failID, reason)
		body["attest_legacy_branches"] = true
		body["earlier_context"] = map[string]string{"branch": commit, "environment": "Original gateway"}
		body["later_context"] = map[string]string{"branch": commit, "environment": "Repaired gateway"}
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, body, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("the attestation used the commit as a branch: %d %s, want 400", response.Code, response.Body.String())
		}
	})
	t.Run("person attests the archived branches", func(t *testing.T) {
		body := apitest.SupersessionBody(failID, reason)
		body["attest_legacy_branches"] = true
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, body, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("signed-in person's attestation of the historical pair: %d %s, want 200", response.Code, response.Body.String())
		}
		record := apitest.DecodeBody[displaymodel.CheckResultSupersession](t, response)
		if !record.LegacyBranchesAttested {
			t.Fatalf("the write has no recorded branch attestation: %s", response.Body.String())
		}
		read := apitest.CheckOf(t, apitest.ReadResults(t, rig.rig.Handler, rig.issue), "c9")
		if len(read.Results) != 2 || read.Results[0].ID != passID || read.Results[1].ID != failID ||
			read.Results[0].RunBranch != "" || read.Results[1].RunBranch != "" ||
			read.Results[0].Retracted != nil || read.Results[1].Retracted != nil {
			t.Fatalf("the archived rows must keep their IDs, blank branches and unretracted state: %+v", read.Results)
		}
		link := read.Results[0].Supersession
		if link == nil || !link.LegacyBranchesAttested || link.Supersedes != failID || link.Reason != reason ||
			link.Actor.Kind != "user" || link.Actor.ID != "alice" || !link.Actor.Proven ||
			link.EarlierContext.Branch != "main" || link.LaterContext.Branch != "main" {
			t.Fatalf("the recorded attestation does not attribute both branches to alice: %+v", link)
		}
		if got := rig.stands(t, "c9"); got.Answer != "yes" || got.Commit != commit || !slices.Equal(got.Results, []string{passID}) {
			t.Fatalf("the attested archived pair answers %+v, want yes from the original recovery", got)
		}
		history := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet,
			testserver.WithAsOf(t, "/api/v1/issues/"+rig.issue+"/results", before), nil, "alice")
		if history.Code != http.StatusOK {
			t.Fatalf("read the pair before the attestation: %d %s", history.Code, history.Body.String())
		}
		past := apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, history), "c9")
		if len(past.Results) != 2 || past.Results[0].ID != passID || past.Results[1].ID != failID ||
			past.Results[0].Supersession != nil || past.Results[0].Verdict != "pass" ||
			past.Results[1].Verdict != "fail" || past.PassStands.Answer != "" {
			t.Fatalf("before the attestation, want both original verdicts and no current comparison: %+v", past)
		}
	})
}

func TestBranchAttestationCannotFillFreshMeasurementBranches(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"fail", "pass"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			rig := newBranchNewestRig(t)
			record := func(verdict string) string {
				t.Helper()
				fields := map[string]any{"run_branch": "main"}
				if verdict == missing {
					delete(fields, "run_branch")
				}
				if verdict == "fail" {
					fields["failed"] = 1
				}
				return apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
					apitest.ResultBody("c9", verdict, branchNewestC, fields)).ID
			}
			fail, pass := record("fail"), record("pass")
			body := apitest.SupersessionBody(fail, "The gateway repair changed the response from 403 to 429.")
			body["attest_legacy_branches"] = true
			response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+pass+"/supersession", body, "alice")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "newly recorded measurement") {
				t.Fatalf("attest to the fresh %s branch: %d %s, want 400 for missing run branch", missing, response.Code, response.Body.String())
			}
			if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
				t.Fatalf("the fresh pair with a missing branch answers %+v, want unknown/pass_and_fail", got)
			}
		})
	}
}

func TestLegacySupersessionRejectsATagAndPlacesAgainstTheExactBranch(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "pass", branchNewestC, nil))
	if _, err := rig.rig.Database.Pool.Exec(t.Context(), `
		update check_results set recorded_at = null where id in ($1, $2)`, fail.ID, pass.ID); err != nil {
		t.Fatal(err)
	}
	const repo, branch = "acme/widgets", "main"
	database := rig.rig.Database
	apitest.WriteKnownMergeOnBase(t, database, repo, 31, branchNewestH, rig.issue, branch, branchNewestC)
	apitest.WriteResultsDefaultBranch(t, database, repo, branch)
	apitest.WriteResultsBranchMembership(t, database, repo, branch, branchNewestX, []string{branchNewestC}, nil)
	if got := rig.stands(t, "c9"); got.Answer != "unknown" || got.Reason != "pass_and_fail" {
		t.Fatalf("the unannotated pair must be placed on main before it moves: %+v", got)
	}
	rig.rig.Github.ShadowBranchWithTag("main", branchNewestX, branchNewestH)
	path := "/api/v2/results/" + pass.ID + "/supersession"
	const reason = "The gateway repair changed the response from 403 to 429."
	attest := func(branch string) *httptest.ResponseRecorder {
		t.Helper()
		body := apitest.SupersessionBody(fail.ID, reason)
		body["attest_legacy_branches"] = true
		body["earlier_context"] = map[string]string{"branch": branch, "environment": "Original gateway"}
		body["later_context"] = map[string]string{"branch": branch, "environment": "Repaired gateway"}
		return apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, path, body, "alice")
	}
	if reply := attest("refs/tags/main"); reply.Code != http.StatusBadRequest {
		t.Errorf("the tag took the annotation slot: %d %s, want 400", reply.Code, reply.Body.String())
	}
	sentBeforePut := rig.rig.Github.RequestCount()
	reply := attest(branch)
	if reply.Code != http.StatusOK {
		t.Fatalf("correcting the annotation to the branch returned %d %s, want 200", reply.Code, reply.Body.String())
	}
	if rig.rig.Github.RequestCount() <= sentBeforePut || rig.rig.Github.ComparesOf(branchNewestX, branchNewestC) == 0 {
		t.Fatal("the annotation did not check the commit against the exact branch head")
	}
	ctx, pool := t.Context(), database.Pool
	if err := delivery.RecordCommitHolds(ctx, pool, repo, branchNewestX, branchNewestC, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertStoredExactBranchRead(t, rig, pass.ID, "yes", "")
	rig.rig.Github.Mu.Lock()
	rig.rig.Github.Heads[branch] = branchNewestH
	rig.rig.Github.Carries[branch] = []string{branchNewestH}
	rig.rig.Github.Tags[branch] = branchNewestX
	rig.rig.Github.Mu.Unlock()
	intake := startResultsIntake(t, rig.rig.Deps)
	sentBeforePush := rig.rig.Github.RequestCount()
	at := time.Now().Truncate(time.Second).Add(time.Second)
	requireTip := func(want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, "select tip from branch_tips where repo = $1 and branch = $2", repo, branch).Scan(&got); err != nil || got != want {
			t.Fatalf("the tip after delivery = %q, %v, want %q", got, err, want)
		}
	}
	const next = "8686868686868686868686868686868686868686"
	for i, push := range []struct{ before, after string }{
		{branchNewestX, branchNewestY},
		{branchNewestY, next},
	} {
		for _, unrelated := range []string{strings.Repeat("81", 20), strings.Repeat("82", 20), strings.Repeat("83", 20)} {
			if err := delivery.RecordCommitHolds(ctx, pool, repo, push.before, unrelated, true, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
		countPairs := func() int {
			t.Helper()
			var rows int
			if err := pool.QueryRow(ctx, `select count(*) from commit_holds where repo = $1 and commit_sha = $2`,
				repo, push.after).Scan(&rows); err != nil {
				t.Fatal(err)
			}
			return rows
		}
		if got := countPairs(); got != 0 {
			t.Fatalf("new tip %s already has %d pairs before delivery", push.after, got)
		}
		intake.push(t, coldPush{branch: branch, before: push.before, after: push.after, commits: []string{push.after}, at: at.Add(time.Duration(i) * time.Second)})
		requireTip(push.after)
		assertStoredExactBranchRead(t, rig, pass.ID, "yes", "")
		if got := countPairs(); got > 1 {
			t.Fatalf("push to %s wrote %d permanent pairs for one supersession question, want at most 1", push.after, got)
		}
	}
	intake.push(t, coldPush{branch: branch, before: next, after: branchNewestH, commits: []string{branchNewestH}, forced: true, at: at.Add(2 * time.Second)})
	requireTip(branchNewestH)
	if ordinary, _, err := delivery.StoredOnBranch(ctx, pool, repo, branch, branchNewestC); err != nil || ordinary != delivery.OnBranchYes {
		t.Fatalf("the ordinary branch answer must remain yes after the force push: got %v, err=%v", ordinary, err)
	}
	assertStoredExactBranchRead(t, rig, pass.ID, "unknown", "not_recorded")
	if err := delivery.RecordCommitHolds(ctx, pool, repo, branchNewestH, branchNewestC, false, time.Now()); err != nil {
		t.Fatal(err)
	}
	assertStoredExactBranchRead(t, rig, pass.ID, "", "")
	if err := delivery.RecordCommitHolds(ctx, pool, repo, branchNewestZ, branchNewestC, true, time.Now()); err != nil {
		t.Fatal(err)
	}
	if held, found, err := delivery.StoredCommitHolds(ctx, pool, repo, branchNewestZ, branchNewestC); err != nil || !found || held != delivery.Holds {
		t.Fatalf("unrelated before-tip comparison = %v, %t, %v, want a stored yes", held, found, err)
	}
	intake.push(t, coldPush{branch: branch, before: branchNewestZ, after: branchNewestW, commits: []string{branchNewestW}, at: at.Add(3 * time.Second)})
	requireTip(branchNewestW)
	assertStoredExactBranchRead(t, rig, pass.ID, "unknown", "not_recorded")
	if after := rig.rig.Github.RequestCount(); after != sentBeforePush {
		t.Errorf("the pushes and the Results reads sent %d requests, want zero", after-sentBeforePush)
	}
}

func assertStoredExactBranchRead(t *testing.T, rig branchNewestRig, pass, answer, reason string) {
	t.Helper()
	for _, path := range []string{"/api/v1/issues/" + rig.issue + "/results", "/api/v2/issues/" + rig.issue + "/checks"} {
		sent := rig.rig.Github.RequestCount()
		response := apitest.DispatchRequest(t, rig.rig.Handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, response.Code, response.Body.String())
		}
		type responseBody struct {
			Checks []displaymodel.CheckBlock `json:"checks"`
			Items  []displaymodel.CheckBlock `json:"items"`
		}
		body := apitest.DecodeBody[responseBody](t, response)
		read := apitest.IssueResults{Checks: slices.Concat(body.Checks, body.Items)}
		check := apitest.CheckOf(t, read, "c9")
		stands := check.PassStands
		switch answer {
		case "yes":
			if stands.Answer != "yes" || stands.Commit != branchNewestC || !slices.Equal(stands.Results, []string{pass}) {
				t.Errorf("GET %s: the current tip's proof should credit %s alone, got %+v", path, pass, stands)
			}
		case "unknown":
			if stands.Answer != "unknown" || stands.Reason != reason {
				t.Errorf("GET %s: the current tip's missing proof should answer unknown/%s, got %+v", path, reason, stands)
			}
			placement := apitest.ResultRead(t, read, "c9", pass).CommitStands
			if placement == nil || placement.Answer != "unknown" || placement.Reason != reason {
				t.Errorf("GET %s: the result's placement should answer unknown/%s, got %+v", path, reason, placement)
			}
		default:
			if stands.Answer == "yes" || slices.Contains(stands.Results, pass) {
				t.Errorf("GET %s: the pass still stands after the new tip was proved not to hold it: %+v", path, stands)
			}
		}
		if read := rig.rig.Github.RequestCount() - sent; read != 0 {
			t.Errorf("GET %s made %d GitHub requests, want zero", path, read)
		}
	}
}

func TestSupersessionChecksGitHubBeforeTakingTheIssueLock(t *testing.T) {
	t.Parallel()
	rig := newBranchNewestRig(t)
	fail := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "fail", branchNewestC, map[string]any{"failed": 1, "run_branch": "main"}))
	pass := apitest.RecordBranchResultAsPerson(t, rig.rig.Handler, rig.issue, "bob",
		apitest.ResultBody("c9", "pass", branchNewestC, map[string]any{"run_branch": "main"}))

	reachedGitHub := make(chan struct{})
	ctx := testwait.Context(t)
	gate, releaseGitHub := context.WithCancel(ctx)
	defer releaseGitHub()
	rig.rig.Github.Mu.Lock()
	rig.rig.Github.BeforeExactBranch = func() {
		close(reachedGitHub)
		<-gate.Done()
	}
	rig.rig.Github.Mu.Unlock()
	pending := apitest.StartRequest(func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession",
			apitest.SupersessionBody(fail.ID, "The repaired environment passed the same check."), "alice")
	})
	select {
	case <-reachedGitHub:
	case <-pending.Done:
		t.Fatalf("annotation finished before checking GitHub: %s", pending)
	case <-ctx.Done():
		t.Fatal("the annotation did not reach GitHub")
	}

	taken, err := store.TryLockOwners(ctx, rig.rig.Database.Pool, store.IssueOwner(rig.issue))
	if err != nil {
		t.Fatal(err)
	}
	if len(taken) != 1 {
		t.Fatal("the annotation held the issue lock while waiting for GitHub")
	}
	apitest.RequireTaken(t, "retract the earlier result while GitHub is waiting",
		apitest.RetractAsPerson(t, rig.rig.Handler, fail.ID, "The measurement was retracted while review was in progress."), http.StatusCreated)
	releaseGitHub()
	select {
	case <-pending.Done:
	case <-ctx.Done():
		t.Fatal("the annotation did not finish after GitHub answered")
	}
	if code, _ := testserver.RefusalOf(t, pending.Response); pending.Response.Code != http.StatusConflict || code != "RESULT_RETRACTED" {
		t.Fatalf("annotation of a result retracted during branch verification: %s, want 409 RESULT_RETRACTED", pending)
	}
}

func TestDispositionCheckClosesAfterAnIndependentSameHeadRecovery(t *testing.T) {
	t.Parallel()
	const check = "delivery-head"
	const branch = "main"
	rig := testserver.NewAfterMergeRig(t)
	issue := rig.Issue(t, "Disposition leaves its agreed check required", `
:::check{#delivery-head when="default_branch"}
The disposition preserves the original attempt and all agreed verification.
:::

:::check{#other-check when="default_branch"}
A different observation cannot answer the disposition check.
:::
`)
	rig.Github.Carry(branch, branchNewestC)
	rig.Github.SetPull(31, apitest.AfterMergePull(issue, 31, branchNewestH, "legion/work", branch, branchNewestC, "2026-11-20T12:00:00Z"), 0)
	apitest.WriteHeadOnBase(t, rig.Database, "acme/widgets", 31, branchNewestH, "merged", issue, branch)

	record := func(actor, id, verdict string) displaymodel.CheckResult {
		t.Helper()
		fields := map[string]any{"run_branch": branch, "run": "Run the disposition verification at the delivered revision."}
		if verdict == "fail" {
			fields["failed"] = 1
		}
		result := apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, actor, apitest.ResultBody(id, verdict, branchNewestC, fields))
		if result.Actor.Kind != "user" || result.Actor.ID != actor || !result.Actor.Proven {
			t.Fatalf("result %s actor = %+v, want the authenticated writer %s", result.ID, result.Actor, actor)
		}
		t.Logf("result write accepted: %s %s by %s at %s", verdict, result.ID, actor, result.CommitSHA)
		return result
	}
	record("alice", "other-check", "pass")
	close := func() *httptest.ResponseRecorder {
		t.Helper()
		// Read the live checks and settle their document events before taking
		// the sequence used by the status write.
		if _, err := api.ServerReadCloseChecksForTest(rig.Served, t.Context(), issue, nil, false); err != nil {
			t.Fatal(err)
		}
		testserver.SettledResultsCut(t, rig.Database, rig.Served)
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+issue+"/status-writes", map[string]any{
			"status": "done", "expected_sequence": apitest.IssueLastSeq(t, rig.Database, issue), "write_id": uuid.NewString(),
		}, "alice")
	}
	hold := func(reason string) {
		t.Helper()
		reply := close()
		apitest.CloseCheckRefusal(t, reply, http.StatusConflict, apitest.CloseCheckNotPassing, reason)
		apitest.CloseCheckStatus(t, rig.Database, issue, "triage", false)
		t.Logf("close refused: %d %s", reply.Code, reason)
	}
	hold(check + " (no, no_result)")
	fail := record("alice", check, "fail")
	hold(check + " (no, fail)")
	pass := record("bob", check, "pass")
	hold(check + " (unknown, pass_and_fail)")

	annotate := func(actor, earlier string) *httptest.ResponseRecorder {
		t.Helper()
		body := apitest.SupersessionBody(earlier, "The independent rerun passed after the test environment recovered.")
		body["earlier_context"] = map[string]string{"branch": branch, "environment": "Original environment"}
		body["later_context"] = map[string]string{"branch": branch, "environment": "Repaired environment"}
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v2/results/"+pass.ID+"/supersession", body, actor)
	}
	if reply := annotate("bob", fail.ID); reply.Code != http.StatusForbidden {
		t.Fatalf("the recovery writer tried to clear their own result: %d %s, want 403", reply.Code, reply.Body.String())
	}
	t.Log("self-clear refused: 403")
	other := record("alice", "other-check", "pass")
	if reply := annotate("alice", other.ID); reply.Code != http.StatusBadRequest {
		t.Fatalf("a result of another check was accepted as the earlier measurement: %d %s, want 400", reply.Code, reply.Body.String())
	}
	t.Log("different check refused: 400")
	before := testserver.SettledResultsCut(t, rig.Database, rig.Served)
	reply := annotate("alice", fail.ID)
	if reply.Code != http.StatusOK {
		t.Fatalf("independent same-head annotation: %d %s, want 200", reply.Code, reply.Body.String())
	}
	link := apitest.DecodeBody[displaymodel.CheckResultSupersession](t, reply)
	if link.Supersedes != fail.ID || !link.Actor.Proven || link.Actor.ID != "alice" || link.LaterContext.Branch != branch {
		t.Fatalf("annotation = %+v, want independent actor, earlier result and exact branch", link)
	}
	t.Logf("independent annotation accepted: %d, %s replaces %s", reply.Code, pass.ID, fail.ID)
	assertPair := func(results []displaymodel.CheckResult, annotated bool) {
		t.Helper()
		if len(results) != 2 || results[0].ID != pass.ID || results[0].Verdict != "pass" ||
			results[1].ID != fail.ID || results[1].Verdict != "fail" || results[1].Supersession != nil ||
			results[0].Retracted != nil || results[1].Retracted != nil || (results[0].Supersession != nil) != annotated {
			t.Fatalf("result history (annotation expected %t) = %+v, want both original verdicts", annotated, results)
		}
	}
	history := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+issue+"/results", before), nil, "alice")
	apitest.RequireTaken(t, "read the cut before the annotation", history, http.StatusOK)
	assertPair(apitest.CheckOf(t, apitest.DecodeBody[apitest.IssueResults](t, history), check).Results, false)
	current := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, issue), check)
	assertPair(current.Results, true)
	if current.PassStands.Answer != "yes" || current.PassStands.Commit != branchNewestC ||
		!slices.Equal(current.PassStands.Results, []string{pass.ID}) {
		t.Errorf("disposition verdict after annotation: %+v, want yes from the same-head recovery", current.PassStands)
	}
	reply = close()
	if reply.Code != http.StatusOK {
		t.Errorf("verified close after independent same-head recovery: %d %s, want 200", reply.Code, reply.Body.String())
		return
	}
	apitest.CloseCheckStatus(t, rig.Database, issue, "done", true)
	t.Logf("verified close accepted: %d, issue %s is done", reply.Code, issue)
	assertPair(apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, issue), check).Results, true)
	t.Logf("history retained after close: pass %s and failure %s, both unretracted", pass.ID, fail.ID)
}
