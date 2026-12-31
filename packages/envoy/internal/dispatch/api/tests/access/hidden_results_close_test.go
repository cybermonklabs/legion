//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const (
	linkedRepo        = "acme/tools"
	openHiddenCloses  = `update issues set status = 'triage', closed_at = null where key = any($1)`
	storeHiddenResult = `
		insert into check_results (id, issue_key, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, failed, verdict, negative_control, run, actor)
		select $1, $2, check_issue_key, check_artifact_id, check_block_id, check_version, check_sha256,
			role, commit_sha, 1, 'fail', negative_control, $3, actor
		from check_results where id = $4`
	dropHiddenResult = `delete from check_results where id = $1`
)

type hiddenClose struct {
	*testserver.PrivateProjectRig
	above, issue, child string
}

func newHiddenClose(t *testing.T, check string, compared func(base, head string) (int, string)) hiddenClose {
	t.Helper()
	options, _ := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true, linkedRepo: true}, nil, "main", compared)
	rig := hiddenClose{PrivateProjectRig: testserver.NewPrivateProjectRig(t, options)}
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	rig.above = rig.Issue(t, apitest.BrokerTestProject, "Closes with the issue below it", nil)
	rig.issue = rig.Issue(t, apitest.BrokerTestProject, "Holds the checks of its merge", map[string]any{"parent": rig.above})
	rig.child = rig.Issue(t, apitest.PrivateTestProject, "Runs the checks in private", map[string]any{"parent": rig.issue})
	apitest.SeedExec(t, rig.Database, "the project asks for an approved Verification", `update projects set gated_steps = $1 where key = $2`,
		[]string{model.GatedStepCriteria}, apitest.BrokerTestProject)
	apitest.CloseCheckDocument(t, rig.Handler, rig.issue, check)
	apitest.ApproveVersion(t, rig.Handler, apitest.ReadResults(t, rig.Handler, rig.issue).VerificationArtifactID, apitest.BrokerTestPerson, 1)
	apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseCheckRepo, 31, apitest.HeadCommit, rig.issue, "main", apitest.MergeCommit)
	apitest.VerifyFixturePullRepository(t, rig.Database, apitest.CloseCheckRepo, 31)
	return rig
}

func (rig hiddenClose) hide(t *testing.T) {
	t.Helper()
	apitest.RequireTaken(t, "close the private child", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+rig.child, map[string]any{"status": "done"}), http.StatusOK)
	rig.MakePrivate(t)
}

func (rig hiddenClose) record(t *testing.T, issue, verdict, run, commit string) string {
	t.Helper()
	fields := map[string]any{"role": "", "run": run, "run_branch": "main", "surface": "cli"}
	if verdict == "fail" {
		fields["failed"] = 1
	}
	return apitest.RecordBranchResultAsPerson(t, rig.Handler, issue, apitest.BrokerTestPerson,
		apitest.ResultBody("dispatch://"+rig.issue+"/artifact/verification-md#b-k1", verdict, commit, fields)).ID
}

type hiddenCloseWay struct {
	name, refusal string
	send          func(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder
}

func closeByStatusChangeOf(fields map[string]any, on func(rig hiddenClose) string) func(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder {
	return func(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.LegionStatusChangePath(on(rig)), fields, login)
	}
}

func theIssue(rig hiddenClose) string { return rig.issue }

func patchHiddenClose(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/issues/"+rig.issue, map[string]any{"status": "done"}, login)
}

func putHiddenCloseState(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.Handler, http.MethodPut, apitest.IssueStatePath(rig.issue), map[string]any{"state": "done"}, login)
}

var hiddenCloseWays = []hiddenCloseWay{
	{"patch", apitest.CloseCheckNotPassing, patchHiddenClose},
	{"status change", apitest.CloseCheckNotPassing, closeByStatusChangeOf(map[string]any{"status": "done"}, theIssue)},
	{"group", apitest.CloseCheckNotPassing, closeByStatusChangeOf(map[string]any{"status": "done", "include_children": true}, func(rig hiddenClose) string { return rig.above })},
	{"state", apitest.CloseCheckNotPassing, putHiddenCloseState},
	{"verified", "CLOSE_CHECK_PENDING", func(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/close",
			map[string]any{"request_id": uuid.NewString(), "expected_revision": apitest.IssueLastSeq(t, rig.Database, rig.issue)}, login)
	}},
}

var hiddenCloseReaders = []string{apitest.BrokerTestPerson, apitest.UnlistedPerson}

func (rig hiddenClose) wantRefused(t *testing.T, what string, answer *httptest.ResponseRecorder, status int, code, named, result string) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, answer)
	if answer.Code != status || refusal.Code != code || !strings.Contains(refusal.Error, named) {
		t.Errorf("%s: %d %s, want %d %s that names %s", what, answer.Code, answer.Body, status, code, named)
	}
	for _, kept := range []string{rig.child, result, hiddenResultRun} {
		if strings.Contains(answer.Body.String(), kept) {
			t.Errorf("%s names %s of the private project: %s", what, kept, answer.Body)
		}
	}
	apitest.CloseCheckStatus(t, rig.Database, rig.issue, "triage", false)
}

func diverged(string, string) (int, string) { return http.StatusOK, "diverged" }

func TestACloseIsRefusedForAFailureThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	const refused = "k1 (unknown, pass_and_fail)"
	for _, between := range []bool{false, true} {
		t.Run(map[bool]string{false: "stored before the close", true: "stored between its two decisions"}[between], func(t *testing.T) {
			t.Parallel()
			rig := newHiddenClose(t, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary), diverged)
			shown, hidden := rig.record(t, rig.issue, "pass", shownResultRun, apitest.HeadCommit), uuid.NewString()
			rig.hide(t)
			store := func() {
				apitest.SeedExec(t, rig.Database, "the private child's run fails", storeHiddenResult, hidden, rig.child, hiddenResultRun, shown)
			}
			for _, way := range hiddenCloseWays {
				for _, login := range hiddenCloseReaders {
					stored := !between
					if stored {
						store()
					}
					(*api.ServerCloseConfirmingForTest(rig.Served)) = func(_ context.Context, key string) func() {
						if !stored && key == rig.issue {
							stored = true
							store()
						}
						return nil
					}
					named := refused
					if way.name == "verified" {
						named = "k1"
					}
					what := way.name + " by " + login
					rig.wantRefused(t, what, way.send(t, rig, login), http.StatusConflict, way.refusal, named, hidden)
					if !stored {
						t.Fatalf("%s confirmed no read, so no failure was stored between its decisions", what)
					}
					apitest.SeedExec(t, rig.Database, "forget the private child's run", dropHiddenResult, hidden)
				}
			}
			if !between {
				store()
				for _, login := range hiddenCloseReaders {
					preview := closeByStatusChangeOf(map[string]any{"status": "done", "dry_run": true}, theIssue)
					rig.wantRefused(t, "dry run by "+login, preview(t, rig, login), http.StatusConflict, apitest.CloseCheckNotPassing, refused, hidden)
				}
			}
		})
	}
}

func TestACloseCountsAPassThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, login := range hiddenCloseReaders {
		t.Run(login, func(t *testing.T) {
			t.Parallel()
			rig := newHiddenClose(t, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary), diverged)
			rig.record(t, rig.child, "pass", hiddenResultRun, apitest.HeadCommit)
			rig.hide(t)
			for _, way := range hiddenCloseWays {
				answer := way.send(t, rig, login)
				apitest.RequireTaken(t, way.name+" by "+login, answer, http.StatusOK)
				apitest.CloseCheckStatus(t, rig.Database, rig.issue, "done", true)
				if login == apitest.UnlistedPerson && strings.Contains(answer.Body.String(), rig.child) {
					t.Errorf("%s by %s names %s: %s", way.name, login, rig.child, answer.Body)
				}
				apitest.SeedExec(t, rig.Database, "open the issues again", openHiddenCloses, []string{rig.above, rig.issue})
			}
		})
	}
}

func TestACloseSaysThatItCouldNotPlaceAResultThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newHiddenClose(t, apitest.CiCheckBlock("k1", `when="after_merge"`), func(string, string) (int, string) { return http.StatusBadGateway, "" })
	hidden := rig.record(t, rig.child, "pass", hiddenResultRun, apitest.NewHeadCommit)
	rig.hide(t)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.issue), "k1").PassStands; stands.Answer != model.PassStandsUnknown || stands.Reason != model.PassStandsReasonNotPlaced {
		t.Fatalf("before the close k1 stands %+v, want unknown because no read placed its result", stands)
	}
	for name, send := range map[string]func(t *testing.T, rig hiddenClose, login string) *httptest.ResponseRecorder{
		"patch": patchHiddenClose, "state": putHiddenCloseState, "status change": closeByStatusChangeOf(map[string]any{"status": "done"}, theIssue),
		"dry run": closeByStatusChangeOf(map[string]any{"status": "done", "dry_run": true}, theIssue),
	} {
		for _, login := range hiddenCloseReaders {
			rig.wantRefused(t, name+" by "+login, send(t, rig, login), http.StatusServiceUnavailable, apitest.CloseCheckUnreadable, "k1 (unknown, read_failed)", hidden)
		}
	}
}

func TestADryRunOfACloseTellsNothingOfAParentThatItsCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	elsewhere := map[string]any{"repo": "acme/gadgets"}
	seen := rig.Issue(t, apitest.BrokerTestProject, "In another repository", elsewhere)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "In another repository", elsewhere)
	deep := rig.Issue(t, apitest.PrivateTestProject, "The top of a long chain", nil)
	for range refs.IssueDepthCap {
		deep = rig.Issue(t, apitest.PrivateTestProject, "A link of a long chain", map[string]any{"parent": deep})
	}
	issue := rig.Issue(t, apitest.BrokerTestProject, "Closes under a new parent", nil)
	apitest.CloseCheckDocument(t, rig.Handler, issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.LinkPullRequests(t, rig.Handler, issue, "https://github.com/"+apitest.CloseCheckRepo+"/pull/5")
	apitest.WritePullRequestHeads(t, rig.Database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	rig.MakePrivate(t)
	under := func(parent string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.LegionStatusChangePath(issue),
			map[string]any{"status": "done", "dry_run": true, "parent": parent}, apitest.UnlistedPerson)
	}
	apitest.CloseCheckRefusal(t, under(seen), http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED")
	missing := under(apitest.BrokerTestProject + "-9999")
	apitest.RequireTaken(t, "a dry run under a key that no issue has", missing, http.StatusOK)
	for what, parent := range map[string]string{"in another repository": hidden, "with a chain at its limit": deep, "that no issue has": apitest.PrivateTestProject + "-9999"} {
		if answer := under(parent); answer.Code != missing.Code || answer.Body.String() != missing.Body.String() {
			t.Errorf("a dry run under a private key %s: %d %s, want the answer for a key that no issue has: %d %s", what, answer.Code, answer.Body, missing.Code, missing.Body)
		}
	}
}

func TestACloseThatClearsItsParentIsRefusedTheSameWithAnyParent(t *testing.T) {
	t.Parallel()
	const (
		linkedMerge, newMerge = "8181818181818181818181818181818181818181", "8282828282828282828282828282828282828282"
		linked, added         = "https://github.com/" + linkedRepo + "/pull/70", "https://github.com/" + linkedRepo + "/pull/71"
	)
	rig := newHiddenClose(t, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge" ci_repo="`+linkedRepo+`"`), func(base, head string) (int, string) {
		if base == "main" && (head == linkedMerge || head == newMerge) {
			return http.StatusOK, "behind"
		}
		return diverged(base, head)
	})
	apitest.LinkPullRequests(t, rig.Handler, rig.issue, linked)
	apitest.WriteKnownMergeOnBase(t, rig.Database, linkedRepo, 70, linkedMerge, "", "main", linkedMerge)
	apitest.WriteKnownMergeOnBase(t, rig.Database, linkedRepo, 71, newMerge, "", "main", newMerge)
	apitest.SeedExec(t, rig.Database, "the pull request that is not linked merged later, and is read through the issue's repository", `
		update pull_request_heads set read_via = $1, merged_at = merged_at + interval '1 hour' where repo = $2 and number = 71
	`, apitest.CloseCheckRepo, linkedRepo)
	rig.record(t, rig.issue, "pass", shownResultRun, linkedMerge)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "A parent in private", nil)
	rig.hide(t)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, rig.issue), "k1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("before the close k1 stands %+v, want yes", stands)
	}
	closing := map[string]any{"status": "done", "parent": nil, "external_links": []map[string]string{{"url": linked}, {"url": added}}}
	for _, version := range []string{"v1", "v2"} {
		under := func(parent any) *httptest.ResponseRecorder {
			apitest.RequireTaken(t, "move the issue", rig.AsPerson(t, http.MethodPatch, "/api/v2/issues/"+rig.issue, map[string]any{"parent": parent}), http.StatusOK)
			return apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/"+version+"/issues/"+rig.issue, closing, apitest.UnlistedPerson)
		}
		none := under(nil)
		apitest.CloseCheckRefusal(t, none, http.StatusConflict, "ISSUE_CLOSE_BASIS_CHANGED", added+" and the removal of its parent", "k1 (no")
		for what, parent := range map[string]string{"sees": rig.above, "does not see": hidden} {
			if answer := under(parent); answer.Code != none.Code || answer.Body.String() != none.Body.String() {
				t.Errorf("a %s PATCH of an issue whose parent its caller %s: %d %s, want the answer of an issue with no parent: %d %s", version, what, answer.Code, answer.Body, none.Code, none.Body)
			}
		}
	}
}
