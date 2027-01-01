//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

const (
	cutListRepo  = "acme/widgets"
	cutListOther = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
)

func creditedFrom(t *testing.T, database *store.Store, number int, source, listRead string) {
	t.Helper()
	apitest.SeedExec(t, database, "store what credits the pull request and whether its commit list was cut", `
		update pull_request_heads set attribution_source = $3, attribution_complete = true, commit_list_read = $4
		where repo = $1 and number = $2
	`, cutListRepo, number, source, listRead)
}

func checksOf(t *testing.T, handler http.Handler, issue, query string) map[string]displaymodel.CheckBlock {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue+"/results"+query, nil, "alice")
	apitest.RequireTaken(t, "read the results", response, http.StatusOK)
	checks := map[string]displaymodel.CheckBlock{}
	for _, check := range apitest.DecodeBody[apitest.IssueResults](t, response).Checks {
		checks[check.BlockID] = check
	}
	return checks
}

func wantNotKnownFor(t *testing.T, what string, check displaymodel.CheckBlock, issue, pull string) {
	t.Helper()
	stands := check.PassStands
	if stands.Answer != model.PassStandsUnknown || stands.Reason != "" || len(stands.Roles) != 0 || len(stands.Results) != 0 ||
		!strings.Contains(stands.Explanation, pull) || !strings.Contains(stands.Explanation, issue) {
		t.Errorf("%s: %s answers %+v, want not known with a text that names %s and %s", what, check.BlockID, stands, pull, issue)
	}
	for _, subject := range stands.Subjects {
		if subject.Basis.PullRequest != nil && strings.HasSuffix(pull, fmt.Sprintf("#%d", *subject.Basis.PullRequest)) && subject.Answer != model.PassStandsUnknown {
			t.Errorf("%s: %s answers %q at %s, want not known there too", what, check.BlockID, subject.Answer, pull)
		}
	}
}

func wantPassStands(t *testing.T, what string, check displaymodel.CheckBlock) {
	t.Helper()
	if check.PassStands.Answer != model.PassStandsYes || check.PassStands.Explanation != "" {
		t.Errorf("%s: %s answers %+v, want yes with no text", what, check.BlockID, check.PassStands)
	}
}

// TestACheckAtAHeadThatACutCommitListCreditsIsNotKnown: a pass and a fail at the head of an open
// pull request that only a commit message credits to the issue are not known, on the results route
// and in the state the settler publishes, at the head and at the one before its push, while Dispatch
// did not get every commit of it. A whole list, a title and a link each keep the answer.
func TestACheckAtAHeadThatACutCommitListCreditsIsNotKnown(t *testing.T) {
	t.Parallel()
	routeFail, routeUnknown := stateAt{state: "no", reason: "fail"}, stateAt{state: "unknown"}
	for _, row := range []struct {
		name, source, listRead string
		cut                    bool
	}{
		{"a commit of a cut list", "commit_message", "open_cut", true},
		{"a commit of a whole list", "commit_message", "open", false},
		{"a commit of a list cut at a merge since undone", "commit_message", "merged_cut", false},
		{"a title beside a cut list", "title_body", "open_cut", false},
		{"a link beside a cut list", "external_link", "open_cut", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCheckStatesRig(t, apitest.CheckStatesTwoChecks)
			rig.Exec(t, `update projects set default_repo = $1 where key = $2`, cutListRepo, apitest.CiJobProject)
			route := newRouteServer(t, rig)
			pushHead(t, rig.Database, cutListRepo, 70, "", eachHeadH2, rig.Issue, apitest.FormerSecond(0))
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", eachHeadH2)
			testserver.SettleOwed(t, rig)
			pushHead(t, rig.Database, cutListRepo, 70, eachHeadH2, apitest.EachHeadH1, rig.Issue, apitest.FormerSecond(10))
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k1", "tester", "pass", apitest.EachHeadH1)
			testserver.EachHeadResult(t, rig.Handler, rig.Issue, "k2", "tester", "fail", apitest.EachHeadH1)
			creditedFrom(t, rig.Database, 70, row.source, row.listRead)
			testserver.SettleOwed(t, rig)

			checks := checksOf(t, route, rig.Issue, "")
			passed, failed := routeYes, routeFail
			if row.cut {
				passed, failed = routeUnknown, routeUnknown
				for _, id := range []string{"k1", "k2"} {
					wantNotKnownFor(t, row.name, checks[id], rig.Issue, cutListRepo+"#70")
				}
			} else {
				wantPassStands(t, row.name, checks["k1"])
			}
			wantBoth(t, row.name, rig, route, "k1", cutListRepo, apitest.EachHeadH1, cutListRepo, passed)
			wantBoth(t, row.name, rig, route, "k2", cutListRepo, apitest.EachHeadH1, cutListRepo, failed)
			wantPublished(t, "the head before the push", rig, "k1", cutListRepo, eachHeadH2, passed)
			if !row.cut {
				return
			}
			for _, step := range []struct {
				listRead string
				want     stateAt
			}{{"open", routeYes}, {row.listRead, routeUnknown}} {
				creditedFrom(t, rig.Database, 70, row.source, step.listRead)
				testserver.SettleOwed(t, rig)
				wantPublished(t, "once a read stores "+step.listRead, rig, "k1", cutListRepo, apitest.EachHeadH1, step.want)
			}
			creditedFrom(t, rig.Database, 70, "external_link", row.listRead)
			testserver.SettleOwed(t, rig)
			wantBoth(t, "once a link credits it", rig, route, "k1", cutListRepo, apitest.EachHeadH1, cutListRepo, routeYes)
			wantPublished(t, "once a link credits it", rig, "k1", cutListRepo, eachHeadH2, routeYes)
		})
	}
}

// TestACutCommitListDecidesOnlyTheChecksThatNeedItsMerge: while only a commit message credits a
// merged pull request to the issue and Dispatch did not get every commit of it, the checks that need
// its head or its merge are not known, a close names them, and a link gives their answers back. An
// answer that another pull request decides, and one at a commit the read names, stay as they are.
func TestACutCommitListDecidesOnlyTheChecksThatNeedItsMerge(t *testing.T) {
	t.Parallel()
	verification := apitest.CiCheckBlock("k4", apitest.CiCheckOrdinary) + "\n" + apitest.AfterMergeChecks
	merged := func(t *testing.T, base, merge string) (*testserver.AfterMergeRig, string) {
		t.Helper()
		rig := testserver.NewAfterMergeRig(t)
		issue := rig.Issue(t, "Work that only a commit message names", verification)
		apitest.WriteKnownMergeOnBase(t, rig.Database, cutListRepo, 70, afterMergeH1, issue, base, merge)
		creditedFrom(t, rig.Database, 70, "commit_message", "merged_cut")
		return rig, issue
	}
	onMain := func(t *testing.T) (*testserver.AfterMergeRig, string) {
		t.Helper()
		rig, issue := merged(t, "main", apitest.AfterMergeM)
		rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1, apitest.AfterMergeC2)
		rig.Record(t, issue, "k4", "tester", "pass", afterMergeH1)
		rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
		rig.Record(t, issue, "k6", "tester", "pass", apitest.AfterMergeC1)
		return rig, issue
	}

	t.Run("its own merge is the newest", func(t *testing.T) {
		t.Parallel()
		rig, issue := onMain(t)
		checks := checksOf(t, rig.Handler, issue, "")
		for _, id := range []string{"k4", "k5", "k6"} {
			wantNotKnownFor(t, "the cut merge", checks[id], issue, cutListRepo+"#70")
		}
		wantPassStands(t, "the head the read names", checksOf(t, rig.Handler, issue, "?at="+afterMergeH1)["k4"])
		wantPassStands(t, "the commit the read names", checksOf(t, rig.Handler, issue, "?at="+apitest.AfterMergeC1)["k5"])
		refused := apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "done"}, "alice")
		apitest.CloseCheckRefusal(t, refused, http.StatusConflict, apitest.CloseCheckNotPassing, "k4 (unknown)", "k5 (unknown)", "k6 (unknown)")

		creditedFrom(t, rig.Database, 70, "external_link", "merged_cut")
		for id, check := range checksOf(t, rig.Handler, issue, "") {
			wantPassStands(t, "once a link credits it, "+id, check)
		}
	})

	t.Run("a newer merge of the issue decides", func(t *testing.T) {
		t.Parallel()
		rig, issue := onMain(t)
		apitest.WriteKnownMergeOnBase(t, rig.Database, cutListRepo, 72, cutListOther, issue, "main", apitest.AfterMergeC2)
		apitest.SeedExec(t, rig.Database, "the second pull request merged last", `
			update pull_request_heads set merged_at = merged_at + interval '1 hour' where repo = $1 and number = 72
		`, cutListRepo)
		rig.Record(t, issue, "k4", "tester", "pass", cutListOther)
		rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC2)
		rig.Record(t, issue, "k6", "tester", "pass", apitest.AfterMergeC2)
		for id, check := range checksOf(t, rig.Handler, issue, "") {
			wantPassStands(t, "the newer merge, "+id, check)
		}
	})

	t.Run("an open pull request decides the check before the merge", func(t *testing.T) {
		t.Parallel()
		rig, issue := onMain(t)
		apitest.WriteHead(t, rig.Database, cutListRepo, 73, cutListOther, "open", issue)
		rig.Record(t, issue, "k4", "tester", "pass", cutListOther)
		checks := checksOf(t, rig.Handler, issue, "")
		wantPassStands(t, "the open head", checks["k4"])
		wantNotKnownFor(t, "the cut merge", checks["k5"], issue, cutListRepo+"#70")
	})

	t.Run("it lands on the default branch through another pull request", func(t *testing.T) {
		t.Parallel()
		const (
			integration = "legion/ACME-0"
			side        = "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1"
			landingHead = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
			wholeHead   = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
			whole       = "b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5"
		)
		rig, issue := merged(t, integration, side)
		rig.Github.Carry(integration, side, whole, landingHead)
		rig.Github.Carry("main", apitest.AfterMergeM, apitest.AfterMergeC1)
		rig.Github.Hold(side, whole, landingHead, apitest.AfterMergeM, apitest.AfterMergeC1)
		rig.Github.Hold(whole, landingHead, apitest.AfterMergeM, apitest.AfterMergeC1)
		rig.Github.Hold(apitest.AfterMergeM, apitest.AfterMergeC1)
		apitest.WriteKnownMergeOnBase(t, rig.Database, cutListRepo, 5, landingHead, "", "main", apitest.AfterMergeM)
		apitest.SeedExec(t, rig.Database, "the landing merged last, from the integration branch", `
			update pull_request_heads set merged_at = merged_at + interval '1 hour', head_ref = $2 where repo = $1 and number = 5
		`, cutListRepo, integration)
		rig.Record(t, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
		wantNotKnownFor(t, "the landing of the cut merge", checksOf(t, rig.Handler, issue, "")["k5"], issue, cutListRepo+"#70")

		apitest.WriteKnownMergeOnBase(t, rig.Database, cutListRepo, 71, wholeHead, issue, integration, whole)
		wantPassStands(t, "the same landing carries a merge that a title credits", checksOf(t, rig.Handler, issue, "")["k5"])
	})

	t.Run("a linked repository's newest result decides", func(t *testing.T) {
		t.Parallel()
		const linked = "acme/tools"
		handler, database := testserver.LinkedRepositoriesGitHub(t, &apitest.LinkedGitHub{
			Held:     map[string][]string{linked: {apitest.AfterMergeM, cutListOther}, cutListRepo: {apitest.AfterMergeC1, afterMergeH1}},
			Pulls:    map[string]string{linked + "#9": "merged"},
			Branches: map[string][]string{linked + ":main": {apitest.AfterMergeM}, cutListRepo + ":main": {apitest.AfterMergeC1}},
		})
		issue := testserver.IssueInRepository(t, handler, "REL", cutListRepo, "Work merged into two repositories").Key
		apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue, "verification.md", apitest.AfterMergeChecks)
		apitest.LinkPullRequests(t, handler, issue, "https://github.com/"+linked+"/pull/9")
		apitest.WriteKnownMergeOnBase(t, database, cutListRepo, 70, afterMergeH1, issue, "main", apitest.AfterMergeC1)
		apitest.WriteKnownMergeOnBase(t, database, linked, 9, cutListOther, "", "main", apitest.AfterMergeM)
		testserver.RecordAfterMerge(t, handler, issue, "k6", "tester", "pass", apitest.AfterMergeC1)
		for _, id := range []string{"k5", "k6"} {
			testserver.RecordAfterMerge(t, handler, issue, id, "tester", "pass", apitest.AfterMergeM)
		}
		testserver.RecordAfterMerge(t, handler, issue, "k5", "tester", "pass", apitest.AfterMergeC1)
		creditedFrom(t, database, 70, "title_body", "merged_cut")
		whole := checksOf(t, handler, issue, "")
		wantPassStands(t, "a title credits it", whole["k5"])
		wantPassStands(t, "a title credits it", whole["k6"])
		creditedFrom(t, database, 70, "commit_message", "merged_cut")
		cut := checksOf(t, handler, issue, "")
		if !reflect.DeepEqual(cut["k6"].PassStands, whole["k6"].PassStands) {
			t.Errorf("k6, whose newest result is at the linked merge, answers %+v once a cut list credits the own merge, want %+v still",
				cut["k6"].PassStands, whole["k6"].PassStands)
		}
		wantNotKnownFor(t, "the newest result is at the own cut merge", cut["k5"], issue, cutListRepo+"#70")
	})
}

// TestAResultsReadThatLearnsACutCommitListAnswersNotKnown: the read itself learns the merged pull
// request at the result's commit, which only a commit message credits, and gets the commits that
// GitHub lists of it. A writer stores what it learned, a read-only caller stores nothing, and both
// answer alike. The list of 249 commits is whole.
func TestAResultsReadThatLearnsACutCommitListAnswersNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	const number = 60
	for _, row := range []struct {
		name    string
		commits int
		read    string
	}{
		{"as many commits as GitHub lists", 250, "merged_cut"},
		{"one commit fewer", 249, "merged"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, appKey)
			issue := pair.Issue(t, "RCL", parityBeforeMergeCheck)
			pair.Record(t, issue, "k1", apitest.HeadCommit)
			repoID, pullID := apitest.TestPullIDs(parityRepo, number)
			pull := fmt.Sprintf(`[{"id":%d,"number":%d,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/%d",
				"state":"closed","merged_at":"2026-11-14T00:00:00Z","merge_commit_sha":%q,"updated_at":"2026-11-14T00:00:00Z",
				"head":{"ref":"topic","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
				pullID, number, parityRepo, number, apitest.MergeCommit, apitest.HeadCommit, repoID, parityRepo, repoID, parityRepo)
			pair.github.answersPulls(func(sha string) string {
				if sha != apitest.HeadCommit {
					return ""
				}
				return pull
			})
			commits := make([]map[string]any, row.commits)
			for i := range commits {
				message := "feat: a step"
				if i == 0 {
					message += "\n\nDispatch: " + issue
				}
				commits[i] = map[string]any{"sha": fmt.Sprintf("%040x", i+1),
					"commit": map[string]any{"message": message, "author": map[string]any{"date": "2026-11-13T00:00:00Z"}}}
			}
			commits[row.commits-1]["sha"] = apitest.HeadCommit
			pair.each(func(stack *parityStack) {
				stack.github.intercepts(func(w http.ResponseWriter, r *http.Request, route string) bool {
					if route != parityPullCommits {
						return false
					}
					page, _ := strconv.Atoi(r.URL.Query().Get("page"))
					page = max(page, 1)
					last := min(page*100, len(commits))
					if last < len(commits) {
						githubtest.LinkNextPage(w, r, page+1)
					}
					if err := json.NewEncoder(w).Encode(commits[(page-1)*100 : last]); err != nil {
						t.Errorf("answer page %d of the commits: %v", page, err)
					}
					return true
				})
			})

			read := pair.Read(t, issue, "the read that learns the pull request")
			read.Calls(t, parityPullCommits, 3)
			check := apitest.CheckOf(t, read.writer, "k1")
			if row.read == "merged_cut" {
				wantNotKnownFor(t, row.name, check, issue, fmt.Sprintf("%s#%d", parityRepo, number))
			} else {
				wantPassStands(t, row.name, check)
			}
			var stored string
			if err := pair.writer.rig.Database.Pool.QueryRow(context.Background(),
				`select coalesce(commit_list_read, 'unread') from pull_request_heads where repo = $1 and number = $2`, parityRepo, number).Scan(&stored); err != nil {
				t.Fatalf("read what the writer stored of #%d: %v", number, err)
			}
			if stored != row.read {
				t.Errorf("the writer stored the commit list of #%d as %s, want %s", number, stored, row.read)
			}
		})
	}
}
