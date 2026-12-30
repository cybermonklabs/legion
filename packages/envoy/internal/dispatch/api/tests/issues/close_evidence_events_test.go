//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAVerifiedCloseDefersItsAttributionMoveUntilOrdinaryRefresh(t *testing.T) {
	t.Parallel()
	const elsewhere = "5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
	var armed atomic.Bool
	var pullBody []byte
	rig := testserver.NewCloseRig(t, "VCEF", apitest.GitHubRoute{
		Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == elsewhere {
				fmt.Fprintf(w, "[%s]", pullBody)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, apitest.GitHubRoute{
		Pattern: "GET /repos/{owner}/{repo}/pulls/{number}",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if !armed.Load() || r.PathValue("number") != "91" {
				http.NotFound(w, r)
				return
			}
			_, _ = w.Write(pullBody)
		},
	}, closeCommitList)
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	other := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The issue that now owns the pull request")
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "k1", "fail", elsewhere)
	pull := apitest.AfterMergePull(other, 91, elsewhere, "legion/x", "main", "", "")
	pull["state"], pull["merged"], pull["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(pull, "merged_at")
	var err error
	if pullBody, err = json.Marshal(pull); err != nil {
		t.Fatal(err)
	}
	oldAt, checked := time.Date(2026, 11, 20, 10, 15, 8, 0, time.UTC), time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
		Repo: apitest.CloseRepo, Number: 91, HeadSHA: apitest.NearHeadCommit, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &rig.Issue, AttributionSource: "title_body", AttributionComplete: true,
		Title: rig.Issue + ": the previous credit", URL: "https://github.com/" + apitest.CloseRepo + "/pull/91",
		EventAt: &oldAt, CheckedAt: &checked,
	})); err != nil {
		t.Fatalf("store the previously checked credit: %v", err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, apitest.CloseRepo, rig.Issue, apitest.NearHeadCommit); got != 1 {
		t.Fatalf("premise: %d previously checked rows retain the closing issue's old head, want one", got)
	}
	testserver.ForgetCommitPullReads(t, rig.Served)
	closeUnstoredPredicate(t, rig.Database, apitest.CloseRepo, elsewhere, rig.Issue)
	armed.Store(true)
	expected := rig.Revision(t)
	otherRevision := apitest.ReadMarkedIssueState(t, rig.Database, other).LastSeq
	discovery := "/repos/" + apitest.CloseRepo + "/commits/" + elsewhere + "/pulls"
	discovered := closeRequestGets(rig.Github, discovery)
	before := len(rig.Github.Requests())
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	var captured atomic.Bool
	var fetched delivery.CommitPulls
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
	}, func(ctx context.Context, _ *pgx.Conn) {
		if answer, held := core.CloseRequestPullsAtForTest(core.CloseRequestOfForTest(ctx), apitest.CloseRepo, elsewhere); held && core.CommitPullsAnswerErrForTest(&answer) == nil {
			fetched = core.CommitPullsAnswerPullsForTest(&answer)
			captured.Store(true)
		}
	})

	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected),
		apicode.ClosePullRequestOpen, apitest.CloseRepo+"#91")
	if !captured.Load() {
		t.Fatal("the refused close retained no authenticated answer for its unread mark")
	}
	if rig.Status(t) == "done" || rig.Events(t, "issue.closed") != 0 || rig.CloseRecords(t) != 1 {
		t.Fatalf("the refused close left %s %s with %d close records, want open with one refusal", rig.Issue, rig.Status(t), rig.CloseRecords(t))
	}
	if got := closeRequestGets(rig.Github, discovery) - discovered; got != 1 {
		t.Errorf("the close fetched the moving discovery %d times, want once", got)
	}
	seen := map[string]bool{}
	for _, request := range rig.Github.Requests()[before:] {
		key := request.Method + " " + request.Path + "?" + request.Query
		if seen[key] {
			t.Errorf("the close fetched %s more than once across its attempts", key)
		}
		seen[key] = true
	}
	if len(fetched.Heads) != 1 || fetched.Heads[0].IssueKey == nil || *fetched.Heads[0].IssueKey != other || fetched.Heads[0].HeadSHA != elsewhere {
		t.Fatalf("the close fetched %+v, want the moved head credited to %s", fetched.Heads, other)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3 and head_ref = 'legion/work'
		and state = 'open' and attribution_complete and checked_at is null`, apitest.CloseRepo, rig.Issue, apitest.NearHeadCommit); got != 1 {
		t.Fatalf("the refused close retained %d unread rows with the old credit and head, want one", got)
	}
	stale, err := delivery.ListStalePullRequestHeads(t.Context(), rig.Database.Pool, delivery.PullRequestHeadBatch)
	if err != nil {
		t.Fatal(err)
	}
	recoverable := false
	for _, head := range stale {
		if head.Repo == apitest.CloseRepo && head.Number == 91 {
			recoverable = true
		}
	}
	if !recoverable {
		t.Fatalf("the ordinary recovery writer cannot find the deferred head in %+v", stale)
	}
	if (*api.ServerCommitPullsForTest(rig.Served)).Completions() != 0 || (*api.ServerCommitPullsForTest(rig.Served)).Refuses(apitest.CloseRepo, elsewhere, api.ServerResultsNowForTest(rig.Served)) {
		t.Fatal("the deferred close completed or retained a discovery claim")
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`, apitest.CloseRepo, elsewhere); got != 0 {
		t.Fatalf("the deferred discovery left %d durable claim or answered rows, want none", got)
	}
	for issue, revision := range map[string]int{rig.Issue: expected, other: otherRevision} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Errorf("the deferred close appended %d attribution events to %s, want none", got, issue)
		}
		if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision {
			t.Errorf("the deferred close moved %s's revision from %d to %d", issue, revision, got)
		}
	}
	if accepted, err := delivery.StoreHeadEvidence(t.Context(), rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).Events, fetched, []string{rig.Issue}); err != nil || accepted != 0 {
		t.Fatalf("repeating the close's deferred evidence accepted %d rows, %v; want zero", accepted, err)
	}

	for range 2 {
		if err := (*api.ServerDepsForTest(rig.Served)).Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).ResultsGitHubForAPI(),
			(*api.ServerDepsForTest(rig.Served)).Events, nil, apitest.CloseRepo, 91, time.Now()); err != nil {
			t.Fatalf("ordinary eventful recovery: %v", err)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, apitest.CloseRepo, other, elsewhere); got != 1 {
		t.Fatalf("ordinary recovery stored %d checked rows with the new credit and head, want one", got)
	}
	for issue, revision := range map[string]int{rig.Issue: expected, other: otherRevision} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("ordinary recovery appended %d attribution events to %s, want one", got, issue)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events
			where issue_key = $1 and type = $2 and seq = $3 and not notify
			and actor->>'kind' = 'system' and actor->>'id' = 'delivery-attribution'
			and payload->>'repo' = $4 and payload->>'number' = '91'
			and payload->>'url' = $5 and payload->>'from' = $6 and payload->>'to' = $7
			and payload->>'source' = 'title_body' and coalesce(payload->>'reason', '') <> ''`,
			issue, delivery.AttributionEventType, revision+1, apitest.CloseRepo, "https://github.com/"+apitest.CloseRepo+"/pull/91", rig.Issue, other); got != 1 {
			t.Fatalf("%s has %d ordinary move events with the complete payload at revision %d, want one", issue, got, revision+1)
		}
		if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision+1 {
			t.Fatalf("ordinary recovery left %s at revision %d, want %d", issue, got, revision+1)
		}
	}
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), apicode.CloseRevisionStale)
	state := rig.CloseState(t, rig.Daemon)
	if state.State != "open" || state.Revision != int64(expected+1) || len(state.Blockers) != 0 {
		t.Fatalf("the caller reread %+v after ordinary recovery, want open at revision %d with no blockers", state, expected+1)
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), int(state.Revision)), core.CloseOutcomeClosedForTest)
	if rig.Status(t) != "done" || rig.Events(t, "issue.closed") != 1 || rig.CloseRecords(t) != 3 {
		t.Fatalf("the fresh-revision close left %s %s with %d close records, want done once after two refusals", rig.Issue, rig.Status(t), rig.CloseRecords(t))
	}
	for _, issue := range []string{rig.Issue, other} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Errorf("closing after recovery left %d attribution events on %s, want the one ordinary move", got, issue)
		}
	}
}

func TestAVerifiedCloseLeavesAnIrrelevantMixedDiscoveryUnstored(t *testing.T) {
	t.Parallel()
	const elsewhere = "5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
	var armed atomic.Bool
	var pullsBody []byte
	rig := testserver.NewCloseRig(t, "VCEM", apitest.GitHubRoute{
		Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == elsewhere {
				_, _ = w.Write(pullsBody)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, closeCommitList)
	rig.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	rig.ProtectedMerge(t, 70)
	other := apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The issue that owns the open pull request")
	rig.Record(t, "k1", "pass", apitest.HeadCommit)
	rig.Record(t, "k1", "fail", elsewhere)
	open := apitest.AfterMergePull(other, 92, apitest.NearHeadCommit, "legion/y", "main", "", "")
	open["state"] = "open"
	closed := apitest.AfterMergePull(rig.Issue, 91, elsewhere, "legion/x", "main", "", "")
	for _, pull := range []map[string]any{open, closed} {
		pull["merged"], pull["updated_at"] = false, "2026-11-21T07:15:08Z"
		delete(pull, "merged_at")
	}
	var err error
	if pullsBody, err = json.Marshal([]map[string]any{open, closed}); err != nil {
		t.Fatal(err)
	}
	testserver.ForgetCommitPullReads(t, rig.Served)
	closeUnstoredPredicate(t, rig.Database, apitest.CloseRepo, elsewhere, rig.Issue)
	armed.Store(true)
	expected := rig.Revision(t)
	otherRevision := apitest.ReadMarkedIssueState(t, rig.Database, other).LastSeq
	discovery := "/repos/" + apitest.CloseRepo + "/commits/" + elsewhere + "/pulls"
	fetched := closeRequestGets(rig.Github, discovery)

	record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
	if record.ExpectedRevision != int64(expected) {
		t.Fatalf("the close used revision %d, want the caller's %d", record.ExpectedRevision, expected)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 92`, apitest.CloseRepo); got != 0 {
		t.Errorf("the close stored %d irrelevant open heads, want none", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91`, apitest.CloseRepo); got != 0 {
		t.Errorf("the close stored %d irrelevant closed heads, want none", got)
	}
	if got := closeRequestGets(rig.Github, discovery) - fetched; got != 1 {
		t.Errorf("the close fetched the irrelevant mixed answer %d times, want once", got)
	}
	for _, issue := range []string{rig.Issue, other} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Errorf("the irrelevant answer appended %d attribution events to %s, want none", got, issue)
		}
	}
	if got := apitest.ReadMarkedIssueState(t, rig.Database, other).LastSeq; got != otherRevision {
		t.Errorf("the irrelevant answer moved %s from revision %d to %d", other, otherRevision, got)
	}
}

const closeEvidenceHead = "5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f"

type closeEvidenceRig struct {
	testserver.VerifiedCloseRig
	repo, other     string
	answer          *[]byte
	pullAnswer      *atomic.Pointer[http.HandlerFunc]
	otherPull       *atomic.Pointer[http.HandlerFunc]
	discoveryAnswer *atomic.Pointer[http.HandlerFunc]
}

func newCloseEvidenceRig(t *testing.T, project, stored, fetched string, parent, moves, needed bool, branchChecks ...string) closeEvidenceRig {
	t.Helper()
	repo, readVia := apitest.CloseRepo, ""
	if parent {
		repo, readVia = apitest.ParityParentRepo, apitest.CloseRepo
	}
	var armed atomic.Bool
	var pullBody []byte
	var answer []byte
	var pullAnswer, otherPull, discoveryAnswer atomic.Pointer[http.HandlerFunc]
	routes := []apitest.GitHubRoute{{
		Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if armed.Load() && r.PathValue("sha") == closeEvidenceHead {
				if handler := discoveryAnswer.Load(); handler != nil {
					(*handler)(w, r)
					return
				}
				_, _ = w.Write(answer)
				return
			}
			fmt.Fprint(w, `[]`)
		},
	}, {
		Pattern: "GET /repos/{owner}/{repo}/pulls/{number}",
		Handler: func(w http.ResponseWriter, r *http.Request) {
			if handler := otherPull.Load(); handler != nil && r.PathValue("number") != "91" {
				(*handler)(w, r)
				return
			}
			if !armed.Load() || r.PathValue("owner")+"/"+r.PathValue("repo") != repo || r.PathValue("number") != "91" {
				http.NotFound(w, r)
				return
			}
			if handler := pullAnswer.Load(); handler != nil {
				(*handler)(w, r)
				return
			}
			_, _ = w.Write(pullBody)
		},
	}, closeCommitList}
	if parent {
		routes = append(routes, apitest.GitHubRoute{Pattern: "GET /repos/" + apitest.CloseRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":true,"parent":{"full_name":%q}}`,
				apitest.TestRepositoryIDOf(apitest.CloseRepo), apitest.CloseRepo, apitest.ParityParentRepo)
		}})
	}
	rig := closeEvidenceRig{
		VerifiedCloseRig: testserver.NewCloseRig(t, project, routes...), repo: repo,
		pullAnswer: &pullAnswer, otherPull: &otherPull, discoveryAnswer: &discoveryAnswer,
	}
	checks := apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully.")
	for _, check := range branchChecks {
		checks += "\n" + apitest.CheckStatesBlock(check, apitest.CiCheckOrdinary+` when="default_branch"`, "The merge is on the default branch.")
	}
	rig.ApproveVerification(t, checks)
	rig.ProtectedMerge(t, 70)
	rig.other = apitest.CreateOutcomeIssue(t, rig.Handler, rig.Project, "The other issue involved in the pull request credit")
	storedIssue, fetchedIssue := rig.Issue, rig.Issue
	if needed {
		rig.Record(t, "k1", "pass", closeEvidenceHead)
		if moves {
			storedIssue = rig.other
		}
	} else {
		rig.Record(t, "k1", "pass", apitest.HeadCommit)
		rig.Record(t, "k1", "fail", closeEvidenceHead)
		if moves {
			fetchedIssue = rig.other
		}
	}

	for _, check := range branchChecks {
		rig.Record(t, check, "pass", apitest.MergeCommit)
	}
	pull := apitest.AfterMergePull(fetchedIssue, 91, closeEvidenceHead, fetchedIssue+"-fix", "main",
		"6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f", "2026-11-21T07:10:00Z")
	if fetched != "merged" {
		pull["state"], pull["merged"], pull["merge_commit_sha"] = fetched, false, nil
		delete(pull, "merged_at")
	}
	repositoryID, pullID := apitest.TestPullIDs(repo, 91)
	pull["id"], pull["html_url"], pull["updated_at"] = pullID, "https://github.com/"+repo+"/pull/91", "2026-11-21T07:15:08Z"
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": repo}}
	var err error
	if pullBody, err = json.Marshal(pull); err != nil {
		t.Fatal(err)
	}
	answer = append(append([]byte{'['}, pullBody...), ']')
	rig.answer = &answer
	if stored != "" {
		apitest.SeedExec(t, rig.Database, "the pull request as Dispatch last read it", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source,
				attribution_complete, read_via, event_at, checked_at, pull_repository_id, pull_request_id)
			values ($1, 91, $2, 'legion/work', 'main', $3, $4, 'title_body', true, nullif($5::text, ''),
				'2026-11-20T10:15:08Z', now(), $6, $7)
		`, repo, apitest.NearHeadCommit, stored, storedIssue, readVia, repositoryID, pullID)
		if err := delivery.MarkPullRequestHeadChecked(t.Context(), rig.Database.Pool, repo, 91, 0, time.Now()); err != nil {
			t.Fatalf("settle the stored pull request: %v", err)
		}
	}
	testserver.ForgetCommitPullReads(t, rig.Served)
	closeUnstoredPredicate(t, rig.Database, apitest.CloseRepo, closeEvidenceHead, rig.Issue)
	armed.Store(true)
	return rig
}

func TestAVerifiedCloseAppliesNeededClosedCreditBeforeItsRevisionFence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, stored, fetched string
		parent, needed                 bool
	}{
		{name: "closed then reopened", project: "VCEA", stored: "closed", fetched: "open", needed: true},
		{name: "closed then merged", project: "VCEB", stored: "closed", fetched: "merged", needed: true},
		{name: "closed then merged in the fork's parent", project: "VCED", stored: "closed", fetched: "merged", parent: true, needed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, tc.stored, tc.fetched, tc.parent, true, tc.needed)
			fromIssue, toIssue := rig.Issue, rig.other
			if tc.needed {
				fromIssue, toIssue = rig.other, rig.Issue
			}
			expected := rig.Revision(t)
			otherRevision := apitest.ReadMarkedIssueState(t, rig.Database, rig.other).LastSeq
			discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
			before := closeRequestGets(rig.Github, discovery)
			response := rig.Close(t, rig.Daemon, uuid.NewString(), expected)
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = $2 and head_sha = $3 and issue_key = $4
				and attribution_complete and checked_at is not null`,
				rig.repo, tc.fetched, closeEvidenceHead, toIssue); got != 1 {
				t.Fatalf("the verified POST left %d checked %s rows credited to %s, want one before any refresh", got, tc.fetched, toIssue)
			}
			if got := closeRequestGets(rig.Github, discovery) - before; got != 1 {
				t.Errorf("the verified POST fetched the held discovery %d times, want once", got)
			}
			if got := closeRequestGets(rig.Github, "/repos/"+rig.repo+"/pulls/91"); got != 0 {
				t.Errorf("the verified POST explicitly refreshed the pull request %d times, want none", got)
			}
			wantIssueRevision := expected + 1
			if toIssue == rig.Issue && tc.fetched != "open" {
				wantIssueRevision++
			}
			for issue, revision := range map[string]int{rig.Issue: expected, rig.other: otherRevision} {
				wantRevision := revision + 1
				if issue == toIssue && tc.fetched != "open" {
					wantRevision++
				}
				if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
					t.Fatalf("the verified POST appended %d attribution events to %s, want one", got, issue)
				}
				if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != wantRevision {
					t.Fatalf("the verified POST left %s at revision %d, want %d", issue, got, wantRevision)
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from events
					where issue_key = $1 and type = $2 and seq = $3 and not notify
					and actor->>'kind' = 'system' and actor->>'id' = 'delivery-attribution'
					and payload->>'repo' = $4 and payload->>'number' = '91'
					and payload->>'from' = $5 and payload->>'to' = $6`,
					issue, delivery.AttributionEventType, revision+1, rig.repo, fromIssue, toIssue); got != 1 {
					t.Fatalf("%s has %d ordinary credit move events at revision %d, want one", issue, got, revision+1)
				}
			}
			refused := testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
			if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(wantIssueRevision) {
				t.Fatalf("the stale refusal answered %+v, want the original expected revision %d and current %d", refused, expected, wantIssueRevision)
			}
			if rig.Status(t) == "done" || rig.CloseRecords(t) != 1 || rig.Events(t, "issue.closed") != 0 {
				t.Fatalf("the stale close left %s %s with %d close records, want open with one refusal", rig.Issue, rig.Status(t), rig.CloseRecords(t))
			}
			if (*api.ServerCommitPullsForTest(rig.Served)).Completions() != 0 || (*api.ServerCommitPullsForTest(rig.Served)).Refuses(apitest.CloseRepo, closeEvidenceHead, api.ServerResultsNowForTest(rig.Served)) {
				t.Fatal("the precommit write completed or retained a discovery claim")
			}
			state := rig.CloseState(t, rig.Daemon)
			if tc.fetched == "open" && toIssue == rig.Issue {
				if state.Revision != int64(wantIssueRevision) || len(state.Blockers) != 1 || state.Blockers[0].Rule != apicode.ClosePullRequestOpen.Name() {
					t.Fatalf("the caller reread %+v, want revision %d blocked by the reopened pull request", state, wantIssueRevision)
				}
				testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), int(state.Revision)), apicode.ClosePullRequestOpen)
				if rig.CloseRecords(t) != 2 || rig.Events(t, "issue.closed") != 0 {
					t.Fatalf("the fresh-revision refusal left %d records and %d close events, want two and none", rig.CloseRecords(t), rig.Events(t, "issue.closed"))
				}
			} else {
				if state.Revision != int64(wantIssueRevision) || len(state.Blockers) != 0 {
					t.Fatalf("the caller reread %+v, want revision %d with no blockers", state, wantIssueRevision)
				}
				testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), int(state.Revision)), core.CloseOutcomeClosedForTest)
				if rig.CloseRecords(t) != 2 || rig.Events(t, "issue.closed") != 1 {
					t.Fatalf("the fresh-revision close left %d records and %d close events, want two and one", rig.CloseRecords(t), rig.Events(t, "issue.closed"))
				}
			}
			for _, issue := range []string{rig.Issue, rig.other} {
				if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
					t.Errorf("the fresh-revision retry left %d attribution events on %s, want one", got, issue)
				}
			}
		})
	}
}

func TestAVerifiedCloseTakesANeverStoredClosedOnlyAnswer(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEH", "", "closed", false, false, false)
	expected := rig.Revision(t)
	record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
	if record.ExpectedRevision != int64(expected) {
		t.Fatalf("the close used revision %d, want the caller's %d", record.ExpectedRevision, expected)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91`, rig.repo); got != 0 {
		t.Fatalf("the close stored %d irrelevant new closed rows, want none", got)
	}
	if got := rig.Events(t, delivery.AttributionEventType); got != 0 {
		t.Errorf("the close appended %d attribution events to its own issue, want none", got)
	}
}

func closeEvidenceRow(t *testing.T, rig closeEvidenceRig) string {
	t.Helper()
	var row string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text
		from pull_request_heads h where repo = $1 and number = 91`, rig.repo).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func countCloseEvidenceWrites(t *testing.T, rig closeEvidenceRig, fail bool) {
	t.Helper()
	body := "return new;"
	if fail {
		body = "raise exception 'this test refuses the closed credit write';"
	}
	for _, statement := range []string{
		`create sequence close_evidence_writes`,
		`create function count_close_evidence_write() returns trigger language plpgsql as $$
		begin
			perform nextval('close_evidence_writes');
			` + body + `
		end $$`,
		`create trigger count_close_evidence_write before insert on pull_request_heads
			for each row when (new.number = 91) execute function count_close_evidence_write()`,
	} {
		apitest.SeedExec(t, rig.Database, "count attempted closed credit writes", statement)
	}
}

func closeEvidenceWrites(t *testing.T, rig closeEvidenceRig) int {
	t.Helper()
	var count int
	if err := rig.Database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
		from close_evidence_writes`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestAVerifiedCloseLeavesAnIrrelevantExistingClosedRowUnchanged(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, fetched string
		fail                   bool
	}{
		{name: "closed answer, ordinary write available", project: "VCEI", fetched: "closed"},
		{name: "closed answer, ordinary write would fail", project: "VCEJ", fetched: "closed", fail: true},
		{name: "reopened answer when storage passes alone, ordinary write would fail", project: "VCEO", fetched: "open", fail: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", tc.fetched, false, true, false)
			countCloseEvidenceWrites(t, rig, tc.fail)
			before := closeEvidenceRow(t, rig)
			expected := rig.Revision(t)
			discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
			fetched := closeRequestGets(rig.Github, discovery)
			record := testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), core.CloseOutcomeClosedForTest)
			if after := closeEvidenceRow(t, rig); after != before {
				t.Fatalf("the irrelevant closed row changed:\nbefore %s\nafter  %s", before, after)
			}
			if got := closeEvidenceWrites(t, rig); got != 0 {
				t.Fatalf("the irrelevant closed fact attempted %d ordinary writes, want none", got)
			}
			if got := closeRequestGets(rig.Github, discovery) - fetched; got != 1 {
				t.Fatalf("the close fetched the irrelevant closed answer %d times, want once", got)
			}
			if record.ExpectedRevision != int64(expected) || rig.CloseRecords(t) != 1 {
				t.Fatalf("the first POST answered %+v with %d records, want a close at the caller's revision", record, rig.CloseRecords(t))
			}
			for _, issue := range []string{rig.Issue, rig.other} {
				if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
					t.Errorf("the irrelevant fact appended %d attribution events to %s, want none", got, issue)
				}
			}
		})
	}
}

func TestAVerifiedCloseReleasesEachFailedNeededClosedCreditWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		fail          bool
	}{
		{name: "write fails", project: "VCEK", fail: true},
		{name: "ordinary write accepts no row", project: "VCEL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "closed", "open", false, true, true)
			countCloseEvidenceWrites(t, rig, tc.fail)
			if !tc.fail {
				apitest.SeedExec(t, rig.Database, "reject the needed ordinary write without a database error", `
					create function reject_close_credit() returns trigger language plpgsql as $$
					begin
						return null;
					end $$`)
				apitest.SeedExec(t, rig.Database, "install the non-applying ordinary write", `
					create trigger reject_close_credit before insert on pull_request_heads
					for each row when (new.number = 91) execute function reject_close_credit()`)
			}
			before := closeEvidenceRow(t, rig)
			expected := rig.Revision(t)
			discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
			for attempt := 1; attempt <= 2; attempt++ {
				fetched := closeRequestGets(rig.Github, discovery)
				testserver.WantCloseError(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), apicode.IssueChecksChanged)
				if after := closeEvidenceRow(t, rig); after != before {
					t.Fatalf("failed attempt %d changed the closed row:\nbefore %s\nafter  %s", attempt, before, after)
				}
				if got := closeEvidenceWrites(t, rig); got != attempt {
					t.Fatalf("after request %d the ordinary write was attempted %d times, want once per request", attempt, got)
				}
				if got := closeRequestGets(rig.Github, discovery) - fetched; got != 1 {
					t.Fatalf("failed request %d fetched the held answer %d times, want once", attempt, got)
				}
				if (*api.ServerCommitPullsForTest(rig.Served)).Completions() != 0 || (*api.ServerCommitPullsForTest(rig.Served)).Refuses(apitest.CloseRepo, closeEvidenceHead, api.ServerResultsNowForTest(rig.Served)) {
					t.Fatal("the failed needed write completed or retained its discovery claim")
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from commit_pull_reads where repo = $1 and sha = $2`,
					apitest.CloseRepo, closeEvidenceHead); got != 0 {
					t.Fatalf("the failed needed write left %d durable answered rows, want none", got)
				}
				if rig.Status(t) == "done" || rig.Revision(t) != expected || rig.CloseRecords(t) != 0 {
					t.Fatalf("failed request %d changed the issue or recorded a close: status %s, revision %d, records %d",
						attempt, rig.Status(t), rig.Revision(t), rig.CloseRecords(t))
				}
				for _, issue := range []string{rig.Issue, rig.other} {
					if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
						t.Errorf("failed request %d appended %d attribution events to %s, want none", attempt, got, issue)
					}
				}
			}
		})
	}
}

func TestAVerifiedCloseStateDoesNotApplyNeededClosedCredit(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEN", "closed", "open", false, true, true)
	countCloseEvidenceWrites(t, rig, true)
	before := closeEvidenceRow(t, rig)
	expected := rig.Revision(t)
	rig.CloseState(t, rig.Daemon)
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the dry-run close state changed the needed closed row:\nbefore %s\nafter  %s", before, after)
	}
	if got := closeEvidenceWrites(t, rig); got != 0 {
		t.Fatalf("the dry-run close state attempted %d closed credit writes, want none", got)
	}
	if rig.Revision(t) != expected || rig.CloseRecords(t) != 0 {
		t.Fatalf("the dry-run close state changed revision %d to %d or left %d close records", expected, rig.Revision(t), rig.CloseRecords(t))
	}
}

func closeEvidenceTimerPass(t *testing.T, rig closeEvidenceRig) {
	t.Helper()
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	delivery.NewReconcile(rig.Database.Pool, (*api.ServerDepsForTest(rig.Served)).ResultsGitHubForAPI(), (*api.ServerDepsForTest(rig.Served)).Events, (*api.ServerDepsForTest(rig.Served)).Attributor).
		FirstPassAtStart().TickEvery(time.Millisecond).
		Run(ctx, &apitest.StopAfterSweep{Leases: storetest.Leases(t, rig.Database.Pool), Stop: stop})
}

func closeEvidenceWithoutReadTime(t *testing.T, rig closeEvidenceRig) string {
	t.Helper()
	var row string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select (to_jsonb(h) - 'checked_at' - 'unread_marks')::text
		from pull_request_heads h where repo = $1 and number = 91`, rig.repo).Scan(&row); err != nil {
		t.Fatal(err)
	}
	return row
}

func closeEvidenceMarksMade(t *testing.T, rig closeEvidenceRig) int64 {
	t.Helper()
	var made int64
	if err := rig.Database.Pool.QueryRow(t.Context(), `select case when is_called then last_value else 0 end
		from pull_request_unread_marks`).Scan(&made); err != nil {
		t.Fatal(err)
	}
	return made
}

func TestAVerifiedCloseRefusesAStoredOpenPullBeforeItsTimerRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		moves, parent bool
	}{
		{name: "credit stays", project: "VCEG"},
		{name: "credit moves", project: "VCEC", moves: true},
		{name: "fork parent", project: "VCEP", moves: true, parent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "open", "closed", tc.parent, tc.moves, false)
			apitest.SeedExec(t, rig.Database, "make the open row fully read before the close",
				`update pull_request_heads set base_sha = $2, base_sha_head = head_sha,
					base_sha_unordered = false, read_inputs_digest = 'fully-read'
					where repo = $1 and number = 91`, rig.repo, apitest.HeadCommit)
			before := closeEvidenceWithoutReadTime(t, rig)
			expected, otherRevision := rig.Revision(t), apitest.ReadMarkedIssueState(t, rig.Database, rig.other).LastSeq
			discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
			for range 2 {
				began := closeEvidenceMarksMade(t, rig)
				entered, release := make(chan struct{}), make(chan struct{})
				letGo := sync.OnceFunc(func() { close(release) })
				t.Cleanup(letGo)
				var first sync.Once
				handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					first.Do(func() {
						close(entered)
						<-release
					})
					w.WriteHeader(http.StatusNotFound)
				})
				rig.pullAnswer.Store(&handler)
				done := make(chan error, 1)
				go func() {
					done <- (*api.ServerDepsForTest(rig.Served)).Attributor.RefreshPullRequestHead(t.Context(), rig.Database.Pool,
						(*api.ServerDepsForTest(rig.Served)).ResultsGitHubForAPI(), (*api.ServerDepsForTest(rig.Served)).Events, nil, rig.repo, 91, time.Now())
				}()
				testwait.Receive(t, "the older refresh at GitHub", entered)
				fetched := closeRequestGets(rig.Github, discovery)
				refused := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected),
					apicode.ClosePullRequestOpen, rig.repo+"#91")
				if refused.Reason != rig.Issue+" stays open: its pull requests "+rig.repo+"#91 are still open." {
					t.Fatalf("the refusal changed main's reason: %q", refused.Reason)
				}
				marked := closeEvidenceMarksMade(t, rig)
				letGo()
				if err := testwait.Receive(t, "the older refresh after the refusal mark", done); err != nil {
					t.Fatalf("the older refresh: %v", err)
				}
				rig.pullAnswer.Store(nil)
				if after := closeEvidenceMarksMade(t, rig); after != marked {
					t.Fatalf("the older refresh replaced mark %d with %d", marked, after)
				}
				if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
					where repo = $1 and number = 91 and state = 'open' and attribution_complete
					and checked_at is null and issue_key = $2`, rig.repo, rig.Issue); got != 1 {
					t.Fatalf("the refusal retained %d complete open unread blockers, want one", got)
				}
				if marked <= began {
					t.Fatalf("the refusal left mark %d after read boundary %d, want a newer mark even on the second refusal", marked, began)
				}
				if after := closeEvidenceWithoutReadTime(t, rig); after != before {
					t.Fatalf("refusal changed evidence:\nbefore %s\nafter %s", before, after)
				}
				if got := closeRequestGets(rig.Github, discovery) - fetched; got != 1 {
					t.Fatalf("the refusal fetched its discovery %d times, want once", got)
				}
				for issue, revision := range map[string]int{rig.Issue: expected, rig.other: otherRevision} {
					if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision {
						t.Fatalf("the refusal moved %s's revision from %d to %d", issue, revision, got)
					}
					if got := rig.EventCount(t, issue, delivery.AttributionEventType) + rig.EventCount(t, issue, delivery.FinalizedEventType); got != 0 {
						t.Fatalf("the refusal wrote %d pull request events on %s, want none", got, issue)
					}
				}
				if (*api.ServerCommitPullsForTest(rig.Served)).Completions() != 0 || (*api.ServerCommitPullsForTest(rig.Served)).Refuses(apitest.CloseRepo, closeEvidenceHead, api.ServerResultsNowForTest(rig.Served)) {
					t.Fatal("the refusal completed or retained its discovery claim")
				}
			}
			refreshed := closeRequestGets(rig.Github, "/repos/"+rig.repo+"/pulls/91")
			closeEvidenceTimerPass(t, rig)
			if got := closeRequestGets(rig.Github, "/repos/"+rig.repo+"/pulls/91") - refreshed; got != 1 {
				t.Fatalf("one timer pass read the refused pull request %d times, want once", got)
			}
			credited := rig.Issue
			if tc.moves {
				credited = rig.other
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = 'closed' and attribution_complete
				and checked_at is not null and issue_key = $2`, rig.repo, credited); got != 1 {
				t.Fatalf("the timer stored %d checked closed rows credited to %s, want one", got, credited)
			}
			for _, issue := range []string{rig.Issue, rig.other} {
				want := 0
				if tc.moves {
					want = 1
				}
				if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != want {
					t.Fatalf("the timer wrote %d attribution events on %s, want %d", got, issue, want)
				}
			}
			if got := rig.EventCount(t, credited, delivery.FinalizedEventType); got != 1 {
				t.Fatalf("the timer wrote %d finalization events on %s, want one", got, credited)
			}
			testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		})
	}
}

func TestAVerifiedCloseKeepsANeededAnswerUnreadWhenMarkedDuringItsRead(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCUA", "open", "merged", false, true, true)
	apitest.SeedExec(t, rig.Database, "the fully read donor credit", `update pull_request_heads
		set base_sha = $2, base_sha_head = head_sha, base_sha_unordered = false, read_inputs_digest = 'fully-read'
		where repo = $1 and number = 91`, rig.repo, apitest.HeadCommit)
	before := closeEvidenceWithoutReadTime(t, rig)
	expected, otherRevision := rig.Revision(t), apitest.ReadMarkedIssueState(t, rig.Database, rig.other).LastSeq
	began := closeEvidenceMarksMade(t, rig)
	discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
	discovered := closeRequestGets(rig.Github, discovery)
	entered, release := make(chan struct{}), make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	var first sync.Once
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		first.Do(func() {
			close(entered)
			<-release
		})
		_, _ = w.Write(*rig.answer)
	})
	rig.discoveryAnswer.Store(&handler)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- rig.Close(t, rig.Daemon, uuid.NewString(), expected) }()
	testwait.Receive(t, "the verified close's needed discovery at GitHub", entered)
	if err := (*api.ServerDepsForTest(rig.Served)).Attributor.LeaveLinkedHeadsUnread(t.Context(), rig.Database.Pool,
		[]string{"https://github.com/" + rig.repo + "/pull/91"}); err != nil {
		t.Fatal(err)
	}
	during := closeEvidenceMarksMade(t, rig)
	if during <= began {
		t.Fatalf("the mark during the GitHub read is %d, want newer than %d", during, began)
	}
	letGo()
	testserver.WantCloseError(t, testwait.Receive(t, "the close whose needed answer was marked", done), apicode.IssueChecksChanged)
	rig.discoveryAnswer.Store(nil)
	if after := closeEvidenceWithoutReadTime(t, rig); after != before {
		t.Fatalf("the marked close changed donor evidence:\nbefore %s\nafter %s", before, after)
	}
	if marked := closeEvidenceMarksMade(t, rig); marked <= during {
		t.Fatalf("deferring an already-unread needed answer left mark %d, want newer than %d", marked, during)
	}
	if err := delivery.MarkPullRequestHeadChecked(t.Context(), rig.Database.Pool, rig.repo, 91, during, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'open' and issue_key = $2
			and attribution_complete and checked_at is null`, rig.repo, rig.other); got != 1 {
		t.Fatalf("the older read left %d complete unread donor rows, want one", got)
	}
	for issue, revision := range map[string]int{rig.Issue: expected, rig.other: otherRevision} {
		if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision {
			t.Fatalf("the marked close changed %s's revision from %d to %d", issue, revision, got)
		}
		if got := rig.EventCount(t, issue, delivery.AttributionEventType) + rig.EventCount(t, issue, delivery.FinalizedEventType); got != 0 {
			t.Fatalf("the marked close wrote %d evidence events on %s, want none", got, issue)
		}
	}
	if rig.Status(t) == "done" || rig.CloseRecords(t) != 0 || (*api.ServerCommitPullsForTest(rig.Served)).Completions() != 0 ||
		(*api.ServerCommitPullsForTest(rig.Served)).Refuses(apitest.CloseRepo, closeEvidenceHead, api.ServerResultsNowForTest(rig.Served)) {
		t.Fatal("the unaccepted answer closed the issue, recorded a close, or completed or retained its discovery claim")
	}
	if got := closeRequestGets(rig.Github, discovery) - discovered; got != 1 {
		t.Fatalf("the marked close fetched its needed answer %d times, want once", got)
	}
	fetched := closeRequestGets(rig.Github, "/repos/"+rig.repo+"/pulls/91")
	closeEvidenceTimerPass(t, rig)
	if got := closeRequestGets(rig.Github, "/repos/"+rig.repo+"/pulls/91") - fetched; got != 1 {
		t.Fatalf("the recovery timer made %d fresh authenticated pull reads, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'merged' and issue_key = $2
			and head_sha = $3 and attribution_complete and checked_at is not null`,
		rig.repo, rig.Issue, closeEvidenceHead); got != 1 {
		t.Fatalf("the healthy read stored %d checked needed merged facts, want one", got)
	}
	for _, issue := range []string{rig.Issue, rig.other} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("the healthy read wrote %d attribution events on %s, want one", got, issue)
		}
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

func TestARefusalMarkLeavesAConcurrentlyClosedRowChecked(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEQ", "open", "closed", false, true, false)
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	var fired atomic.Bool
	var closed string
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
	}, func(context.Context, *pgx.Conn) {
		apitest.SeedExec(t, rig.Database, "close immediately before the refusal mark",
			`update pull_request_heads set state = 'closed' where repo = $1 and number = 91`, rig.repo)
		closed = closeEvidenceRow(t, rig)
		fired.Store(true)
	})
	rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t))
	if !fired.Load() {
		t.Fatal("the refusal never reached its unread mark")
	}
	if got := closeEvidenceRow(t, rig); got != closed {
		t.Fatalf("the refusal mark changed a concurrently closed row:\nbefore %s\nafter %s", closed, got)
	}
}

func TestARefusalMarkTakesTheFenceOfItsClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project string
		raised        bool
	}{
		{name: "the fence stands", project: "VCFA"},
		{name: "the fence rises before the mark", project: "VCFB", raised: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, "open", "closed", false, false, false)
			apitest.SeedExec(t, rig.Database, "the project's Legion fence",
				`insert into legion_fences (project_key, epoch, raised_by) values ($1, 2, $2)`, rig.Project, "legion-daemon:"+rig.Project)
			gate := storetest.NewStatementGate()
			(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
			var fired atomic.Bool
			gate.Arm(func(data pgx.TraceQueryStartData) bool {
				return strings.Contains(data.SQL, "update pull_request_heads h set checked_at = null")
			}, func(context.Context, *pgx.Conn) {
				if tc.raised {
					apitest.SeedExec(t, rig.Database, "raise the fence immediately before the refusal mark",
						`update legion_fences set epoch = 3 where project_key = $1`, rig.Project)
				}
				fired.Store(true)
			})
			before := closeEvidenceRow(t, rig)
			request := rig.Daemon.Broker.Presenting(t, http.MethodPost, "/api/v2/issues/"+rig.Issue+"/close", rig.Daemon.Token,
				map[string]any{"request_id": uuid.NewString(), "expected_revision": rig.Revision(t)})
			request.Header.Set(contracts.LegionEpochHeader, rig.Project+"/2")
			response := rig.Serve(request)
			if !fired.Load() {
				t.Fatalf("the close never reached its unread mark: %d %s", response.Code, response.Body.String())
			}
			if tc.raised {
				testserver.WantCloseError(t, response, apicode.StaleEpoch)
				if after := closeEvidenceRow(t, rig); after != before {
					t.Fatalf("the fenced close changed the head row:\nbefore %s\nafter %s", before, after)
				}
				return
			}
			testserver.WantCloseRefused(t, response, apicode.ClosePullRequestOpen, rig.repo+"#91")
			if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
				where repo = $1 and number = 91 and state = 'open' and checked_at is null and unread_marks > 0`, rig.repo); got != 1 {
				t.Fatalf("the refusal under a standing fence left %d unread open rows, want one", got)
			}
		})
	}
}

const (
	owedMergeHead   = "5757575757575757575757575757575757575757"
	owedMergeCommit = "6767676767676767676767676767676767676767"
)

func closeEvidenceOwedMerge(t *testing.T, project string) closeEvidenceRig {
	t.Helper()
	rig := newCloseEvidenceRig(t, project, "closed", "merged", false, true, true)
	var pulls []map[string]any
	if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
		t.Fatal(err)
	}
	owed := apitest.AfterMergePull(rig.other, 92, owedMergeHead, rig.other+"-work", "main", owedMergeCommit, "2026-11-21T07:10:00Z")
	owed["updated_at"] = "2026-11-21T07:15:08Z"
	owedBody, err := json.Marshal(owed)
	if err != nil {
		t.Fatal(err)
	}
	if *rig.answer, err = json.Marshal(append(pulls, owed)); err != nil {
		t.Fatal(err)
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("number") != "92" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(owedBody)
	})
	rig.otherPull.Store(&handler)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), apicode.CloseRevisionStale)
	wantOwedMergeUnread(t, rig)
	return rig
}

func wantOwedMergeUnread(t *testing.T, rig closeEvidenceRig) {
	t.Helper()
	if got := rig.EventCount(t, rig.other, delivery.FinalizedEventType); got != 0 {
		t.Fatalf("before the timer pass %s has %d finalization events, want none", rig.other, got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 92 and state = 'merged' and head_sha = $2 and merge_commit_sha = $3
		and merged_at = '2026-11-21T07:10:00Z' and issue_key = $4 and attribution_complete and checked_at is null`,
		apitest.CloseRepo, owedMergeHead, owedMergeCommit, rig.other); got != 1 {
		t.Fatalf("before the timer pass storage has %d unread rows with the merge of %s#92, want one", got, apitest.CloseRepo)
	}
}

func wantTimerFinalizesOwedMergeOnce(t *testing.T, rig closeEvidenceRig) {
	t.Helper()
	for pass := 1; pass <= 2; pass++ {
		closeEvidenceTimerPass(t, rig)
		if got := rig.EventCount(t, rig.other, delivery.FinalizedEventType); got != 1 {
			t.Fatalf("after timer pass %d %s has %d finalization events, want one", pass, rig.other, got)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = $2
			and payload->>'repository' = $3 and payload->>'number' = '92' and payload->>'state' = 'merged'
			and payload->>'head' = $4 and payload->>'merge' = $5 and payload->>'protected' = 'true'`,
			rig.other, delivery.FinalizedEventType, apitest.CloseRepo, owedMergeHead, owedMergeCommit); got != 1 {
			t.Fatalf("after timer pass %d %d finalization events name the protected merge of %s#92, want one", pass, got, apitest.CloseRepo)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
			where repo = $1 and number = 92 and state = 'merged' and checked_at is not null`, apitest.CloseRepo); got != 1 {
			t.Fatalf("after timer pass %d storage has %d checked rows of %s#92, want one", pass, got, apitest.CloseRepo)
		}
	}
}

func TestTheTimerFinalizesTheMergeThatACloseStoredForAnotherIssue(t *testing.T) {
	t.Parallel()
	t.Run("a task that waits for the merge starts", func(t *testing.T) {
		t.Parallel()
		rig := closeEvidenceOwedMerge(t, "VCFC")
		owner := rig.VerifiedCloseRig
		owner.Issue = rig.other
		apitest.WantStatus(t, "select the task that merges", owner.PutPlan(t, uuid.NewString(), map[string]any{
			"tasks": []any{apitest.CloseTask("work", map[string]any{"merges": true})},
		}), http.StatusOK)
		receipt := uuid.NewString()
		owner.SeedAttempt(t, "work", uuid.NewString(), receipt, fmt.Sprintf(`{"repository":%q,"number":92}`, apitest.CloseRepo))
		apitest.SeedExec(t, rig.Database, "the task's report at the merged head",
			`update workflow_run_reports set commit_id = $2 where id = $1`, receipt, owedMergeHead)
		waiter := testserver.TaskWorkflowRig{RouteTour: rig.RouteTour, Daemon: rig.Daemon, Issue: apitest.TourIssue{
			Key: apitest.CreateAtCutIssue(t, rig.Handler, rig.Project, "The issue that waits for the merge", map[string]any{
				"spec": "A spec\n", "blocked_by": []string{rig.other},
			}),
		}}
		waiter.SetPlan(t, map[string]any{"id": "start", "role": "implementer"})
		if slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, waiter).TaskWorkflow, "start"); slot.Ready {
			t.Fatalf("the waiting task is ready before the merge has its finalization: %+v", slot)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		wantOwedMergeUnread(t, rig)
		wantTimerFinalizesOwedMergeOnce(t, rig)
		slot := apitest.TaskSlotIn(t, *testserver.ReadDependencyWorkflow(t, waiter).TaskWorkflow, "start")
		if !slot.Ready || len(slot.DependencyInputs) != 1 || slot.DependencyInputs[0].Issue != rig.other || slot.DependencyInputs[0].Revision != owedMergeCommit {
			t.Fatalf("after the timer pass the waiting task is %+v, want it ready on %s's merge %s", slot, rig.other, owedMergeCommit)
		}
		take := apitest.TakeTaskBody(uuid.NewString(), uuid.NewString(), slot.ReadinessRevision)
		take["dependency_inputs"] = slot.DependencyInputs
		apitest.WantStatus(t, "start the waiting task", waiter.Call(t, http.MethodPost, "/tasks/start/take", waiter.Daemon, take), http.StatusOK)
	})
	for _, tc := range []struct {
		name, project string
		verified      bool
	}{
		{name: "a verified close reads the unread merge", project: "VCFD", verified: true},
		{name: "an ordinary close reads the unread merge", project: "VCFE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := closeEvidenceOwedMerge(t, tc.project)
			owner := rig.VerifiedCloseRig
			owner.Issue = rig.other
			owner.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
			owner.Record(t, "k1", "pass", owedMergeHead)
			wantOwedMergeUnread(t, rig)
			if tc.verified {
				testserver.WantClosed(t, owner.Close(t, owner.Daemon, uuid.NewString(), owner.Revision(t)), core.CloseOutcomeClosedForTest)
			} else {
				owner.PatchDone(t, owner.Issue)
			}
			wantTimerFinalizesOwedMergeOnce(t, rig)
		})
	}
}

func TestADeferredCreditMoveKeepsTheDonorIssuesOpenPullBlocker(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCER", "open", "open", false, true, true)
	donor := rig.VerifiedCloseRig
	donor.Issue = rig.other
	donor.ApproveVerification(t, apitest.CheckStatesBlock("k1", apitest.CiCheckOrdinary, "The command exits successfully."))
	donor.ProtectedMerge(t, 71)
	donor.Record(t, "k1", "pass", apitest.HeadCommit)
	donor.Record(t, "k1", "pass", apitest.NearHeadCommit)
	apitest.SeedExec(t, rig.Database, "fully read donor credit", `update pull_request_heads
		set base_sha = $2, base_sha_head = head_sha, base_sha_unordered = false, read_inputs_digest = 'fully-read'
		where repo = $1 and number = 91`, rig.repo, apitest.HeadCommit)
	before := closeEvidenceWithoutReadTime(t, rig)
	expected, donorRevision := rig.Revision(t), donor.Revision(t)
	testserver.WantCloseError(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), apicode.IssueChecksChanged)
	testserver.WantCloseRefused(t, donor.Close(t, donor.Daemon, uuid.NewString(), donorRevision),
		apicode.ClosePullRequestOpen, rig.repo+"#91")
	if after := closeEvidenceWithoutReadTime(t, rig); after != before {
		t.Fatalf("deferral changed the donor's evidence:\nbefore %s\nafter %s", before, after)
	}
	for issue, revision := range map[string]int{rig.Issue: expected, rig.other: donorRevision} {
		if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != revision {
			t.Fatalf("deferral moved %s's revision from %d to %d", issue, revision, got)
		}
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
			t.Fatalf("deferral wrote %d attribution events on %s, want none", got, issue)
		}
	}
	closeEvidenceTimerPass(t, rig)
	for _, issue := range []string{rig.Issue, rig.other} {
		if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("the timer wrote %d attribution events on %s, want one", got, issue)
		}
	}
}

func TestANeededMixedDiscoveryKeepsItsOrdinaryAndNeutralWritesSeparate(t *testing.T) {
	t.Parallel()
	for _, parent := range []bool{false, true} {
		name := "own_repository"
		if parent {
			name = "fork_parent_with_foreign_collisions"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			testNeededMixedDiscovery(t, parent)
		})
	}
}

func testNeededMixedDiscovery(t *testing.T, parent bool) {
	t.Helper()
	project := "VCES"
	var branchChecks []string
	if parent {
		project = "VCEZ"
		branchChecks = []string{"k2"}
	}
	rig := newCloseEvidenceRig(t, project, "closed", "merged", parent, true, true, branchChecks...)
	var pulls []map[string]any
	if err := json.Unmarshal(*rig.answer, &pulls); err != nil {
		t.Fatal(err)
	}
	open := apitest.AfterMergePull(rig.other, 92, apitest.NearHeadCommit, rig.other+"-work", "main", "", "")
	open["state"], open["merged"], open["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(open, "merged_at")
	closed := apitest.AfterMergePull(rig.Issue, 93, closeEvidenceHead, "unused", "main", "", "")
	closed["merged"], closed["updated_at"] = false, "2026-11-21T07:15:08Z"
	delete(closed, "merged_at")
	irrelevant := apitest.AfterMergePull(rig.other, 94, apitest.NearHeadCommit, rig.other+"-unused", "main", "", "")
	irrelevant["state"], irrelevant["merged"], irrelevant["updated_at"] = "open", false, "2026-11-21T07:15:08Z"
	delete(irrelevant, "merged_at")
	repositoryID, pullID := apitest.TestPullIDs(apitest.CloseRepo, 94)
	apitest.SeedExec(t, rig.Database, "an irrelevant stored closed row beside the needed one",
		`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
			attribution_source, attribution_complete, checked_at, event_at, pull_repository_id, pull_request_id)
		values ($1, 94, $2, 'old-unused', 'main', 'closed', $3, 'title_body', true, now(),
			'2026-11-20T10:15:08Z', $4, $5)`, apitest.CloseRepo, apitest.HeadCommit, rig.other, repositoryID, pullID)
	var foreignRows []struct {
		repo   string
		number int
		before string
	}
	if parent {
		for _, foreign := range []struct {
			repo, head, merge, readVia string
			number                     int
		}{
			{repo: apitest.CloseRepo, number: 91, head: closeEvidenceHead, merge: "6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f"},
			{repo: apitest.ParityParentRepo, number: 95, head: apitest.NearHeadCommit, merge: apitest.MergeCommit, readVia: apitest.CloseRepo},
		} {
			repositoryID, pullID := apitest.TestPullIDs(foreign.repo, foreign.number)
			pull := apitest.AfterMergePull(rig.other, foreign.number, foreign.head, rig.other+"-foreign", "main",
				foreign.merge, "2026-11-21T07:10:00Z")
			pull["id"], pull["html_url"], pull["updated_at"] = pullID,
				fmt.Sprintf("https://github.com/%s/pull/%d", foreign.repo, foreign.number), "2026-11-21T07:15:08Z"
			pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": foreign.repo}}
			pulls = append(pulls, pull)
			apitest.SeedExec(t, rig.Database, "a stored closed row whose commits belong to another repository's basis", `
				insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key,
					attribution_source, attribution_complete, checked_at, event_at, read_via,
					pull_repository_id, pull_request_id)
				values ($1, $2, $3, 'old-foreign', 'main', 'closed', $4, 'title_body', true, now(),
					'2026-11-20T10:15:08Z', nullif($5::text, ''), $6, $7)`,
				foreign.repo, foreign.number, apitest.HeadCommit, rig.other, foreign.readVia, repositoryID, pullID)
			var row string
			if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
				where repo = $1 and number = $2`, foreign.repo, foreign.number).Scan(&row); err != nil {
				t.Fatal(err)
			}
			foreignRows = append(foreignRows, struct {
				repo   string
				number int
				before string
			}{foreign.repo, foreign.number, row})
		}
	}
	var before string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
		where repo = $1 and number = 94`, apitest.CloseRepo).Scan(&before); err != nil {
		t.Fatal(err)
	}
	answer, err := json.Marshal(append(pulls, open, closed, irrelevant))
	if err != nil {
		t.Fatal(err)
	}
	*rig.answer = answer
	expected := rig.Revision(t)
	discovery := "/repos/" + apitest.CloseRepo + "/commits/" + closeEvidenceHead + "/pulls"
	fetched := closeRequestGets(rig.Github, discovery)
	response := rig.Close(t, rig.Daemon, uuid.NewString(), expected)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where repo = $1
		and number = 92 and state = 'open' and issue_key = $2 and attribution_complete and checked_at is not null`,
		apitest.CloseRepo, rig.other); got != 1 {
		t.Fatalf("needed mixed discovery stored %d checked neutral open rows, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where repo = $1
		and number = 91 and state = 'merged' and issue_key = $2 and head_sha = $3
		and attribution_complete and checked_at is not null`, rig.repo, rig.Issue, closeEvidenceHead); got != 1 {
		t.Fatalf("needed mixed discovery stored %d ordinary needed closed-row moves, want one", got)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads where repo = $1 and number = 93`, apitest.CloseRepo); got != 0 {
		t.Fatalf("needed mixed discovery inserted %d irrelevant new closed rows, want none", got)
	}
	var after string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
		where repo = $1 and number = 94`, apitest.CloseRepo).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after != before {
		t.Fatalf("needed mixed discovery changed an irrelevant stored closed row:\nbefore %s\nafter %s", before, after)
	}
	for _, row := range foreignRows {
		var after string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select to_jsonb(h)::text from pull_request_heads h
			where repo = $1 and number = $2`, row.repo, row.number).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != row.before {
			t.Errorf("needed mixed discovery changed foreign %s#%d:\nbefore %s\nafter %s", row.repo, row.number, row.before, after)
		}
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events where type = $1
			and payload->>'repo' = $2 and payload->>'number' = $3`, delivery.AttributionEventType, row.repo, fmt.Sprint(row.number)); got != 0 {
			t.Errorf("needed mixed discovery appended %d attribution events for foreign %s#%d, want none", got, row.repo, row.number)
		}
	}
	refused := testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
	if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(rig.Revision(t)) {
		t.Fatalf("the mixed write changed the caller's revision fence: %+v", refused)
	}
	if got := closeRequestGets(rig.Github, discovery) - fetched; got != 1 {
		t.Fatalf("needed mixed discovery fetched %d times, want once", got)
	}
	for _, issue := range []string{rig.Issue, rig.other} {
		if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = $2
			and payload->>'number' = '91'`, issue, delivery.AttributionEventType); got != 1 {
			t.Fatalf("needed closed-row move wrote %d attribution events on %s, want one", got, issue)
		}
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = $2
		and payload->>'number' = '92'`, rig.other, delivery.AttributionEventType); got != 1 {
		t.Fatalf("neutral open evidence wrote %d attribution events, want one", got)
	}
	testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
}

func TestAClosedPullApplicationRejectsANewerSameSHAWithAnotherBase(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCET", "closed", "closed", false, false, false)
	ctx := core.WithCloseRequest(t.Context(), rig.Issue)
	pulls, err := (*api.ServerDepsForTest(rig.Served)).Attributor.ReadCommitPulls(ctx, rig.Database.Pool,
		(*api.ServerDepsForTest(rig.Served)).ResultsGitHubForAPI(), nil, apitest.CloseRepo, closeEvidenceHead, time.Now())
	if err != nil || len(pulls.Heads) != 1 {
		t.Fatalf("read the held closed answer: %+v, %v", pulls, err)
	}
	apitest.SeedExec(t, rig.Database, "a newer same-state same-SHA row rejects the held base",
		`update pull_request_heads set head_sha = $2, state = 'closed', base_ref = 'release',
			event_at = '2027-01-01T00:00:00Z', checked_at = now(), attribution_complete = true
			where repo = $1 and number = 91`, rig.repo, closeEvidenceHead)
	before := closeEvidenceRow(t, rig)
	facts := core.NewLiveFactsForTest(core.LiveFactsFieldsForTest{Server: rig.Served.Server, ReadOnly: true})
	for range 2 {
		if accepted, applied := core.LiveFactsApplyClosedPullForTest(facts, ctx, rig.Issue, pulls, pulls.Heads[0]); accepted || applied {
			t.Fatalf("guard-rejected same-SHA row accepted=%t applied=%t; want neither", accepted, applied)
		}
	}
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the rejected answer changed the newer base:\nbefore %s\nafter %s", before, after)
	}
}

func (f foldRig) recordProvenResults(t *testing.T) {
	t.Helper()
	const worker = "ses-implementer"
	f.rig.PublishRoles(t, f.child, api.IssueRoleHolderForTest{Role: "implementer", Session: worker})
	implementer := f.rig.ProvenSession(t, worker)
	for _, result := range []struct{ verdict, commit string }{{"pass", apitest.HeadCommit}, {"fail", closeEvidenceHead}} {
		apitest.RequireTaken(t, "record a "+result.verdict+" of remaining-check at "+result.commit,
			implementer.Send(t, http.MethodPost, "/api/v1/issues/"+f.child+"/results",
				apitest.ResultBody("remaining-check", result.verdict, result.commit, nil)), http.StatusCreated)
	}
}

func TestAReasonedCloseKeepsMainCancellationBeforeStoredProof(t *testing.T) {
	t.Parallel()
	for _, failMark := range []bool{false, true} {
		name := "mark succeeds"
		if failMark {
			name = "mark fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			apitest.SeedExec(t, f.rig.Database, "remove the child blocker from the reasoned-close fixture",
				`update issues set status = 'done' where parent_key = $1`, f.child)
			proof := testserver.VerifiedCloseRig{RouteTour: &testserver.RouteTour{Handler: f.rig.Handler, Database: f.rig.Database, Served: f.rig.Served}, Issue: f.child}
			f.recordProvenResults(t)
			source, fake := closeDiscoveryRig(t, apitest.CloseRepo)
			fake.Answers(func(repo, sha string) string {
				pull := apitest.AfterMergePull(f.child, 91, sha, "work", "main", "", "")
				pull["merged"], pull["updated_at"] = false, "2026-11-21T07:15:08Z"
				delete(pull, "merged_at")
				body, err := json.Marshal([]map[string]any{pull})
				if err != nil {
					t.Error(err)
				}
				return string(body)
			})
			(*api.ServerDepsForTest(f.rig.Served)).ResultsGitHub = (*api.ServerDepsForTest(source.served)).ResultsGitHubForAPI()
			checked, at := time.Now(), time.Date(2026, 11, 20, 10, 15, 8, 0, time.UTC)
			if err := delivery.UpsertPullRequestHead(t.Context(), f.rig.Database.Pool, nil, apitest.WithTestPullIDs(delivery.PullRequestHead{
				Repo: apitest.CloseRepo, Number: 91, HeadSHA: apitest.NearHeadCommit, HeadRef: "work", BaseRef: "main", State: "open",
				IssueKey: &f.child, AttributionSource: "title_body", AttributionComplete: true, EventAt: &at, CheckedAt: &checked,
			})); err != nil {
				t.Fatal(err)
			}
			if failMark {
				apitest.SeedExec(t, f.rig.Database, "refuse the reasoned close recovery mark", `
					create function refuse_close_unread_mark() returns trigger language plpgsql as $$
					begin
						if old.number = 91 and old.checked_at is not null and new.checked_at is null then
							raise exception 'this test refuses the timer mark';
						end if;
						return new;
					end $$`)
				apitest.SeedExec(t, f.rig.Database, "install the recovery-mark failure", `
					create trigger refuse_close_unread_mark before update on pull_request_heads
					for each row execute function refuse_close_unread_mark()`)
			}
			testserver.ForgetCommitPullReads(t, f.rig.Served)
			closeUnstoredPredicate(t, f.rig.Database, apitest.CloseRepo, closeEvidenceHead, f.child)
			testserver.WantClosed(t, f.reasonedClose(t), core.CloseOutcomeClosedForTest)
			if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseCancelled {
				t.Fatalf("the reasoned close recorded %+v, want cancelled", mark)
			}
		})
	}
}

func TestAReasonedCloseCancelsALiveHeldCheckRefusal(t *testing.T) {
	t.Parallel()
	for _, reasoned := range []bool{false, true} {
		name := "without reason"
		if reasoned {
			name = "with reason"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFoldRig(t)
			apitest.SeedExec(t, f.rig.Database, "remove children from the check-refusal case",
				`update issues set status = 'done' where parent_key = $1`, f.child)
			proof := testserver.VerifiedCloseRig{RouteTour: &testserver.RouteTour{Handler: f.rig.Handler, Database: f.rig.Database, Served: f.rig.Served}, Issue: f.child}
			f.recordProvenResults(t)
			source, fake := closeDiscoveryRig(t, apitest.CloseRepo)
			fake.Answers(apitest.OpenPullAt(91, f.child))
			(*api.ServerDepsForTest(f.rig.Served)).ResultsGitHub = (*api.ServerDepsForTest(source.served)).ResultsGitHubForAPI()
			testserver.ForgetCommitPullReads(t, f.rig.Served)
			closeUnstoredPredicate(t, f.rig.Database, apitest.CloseRepo, closeEvidenceHead, f.child)
			finish := closeCheckHoldDiscovery(t, f.rig.Served, f.child, apitest.CloseRepo, closeEvidenceHead)
			defer finish()
			if reasoned {
				testserver.WantClosed(t, f.reasonedClose(t), core.CloseOutcomeClosedForTest)
				if mark := proof.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseCancelled {
					t.Fatalf("the held live refusal recorded %+v, want cancelled", mark)
				}
			} else {
				response := f.rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPost, "/api/v2/issues/"+f.child+"/close", map[string]any{
					"request_id": uuid.NewString(), "expected_revision": proof.Revision(t),
				})
				testserver.WantCloseRefused(t, response, apicode.CloseCheckFailed, "remaining-check")
			}
		})
	}
}

func TestAFailedRefusalMarkDoesNotReplaceTheNamedRefusal(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEU", "open", "closed", false, true, false)
	apitest.SeedExec(t, rig.Database, "refuse only the timer recovery mark", `
		create function refuse_close_unread_mark() returns trigger language plpgsql as $$
		begin
			if old.number = 91 and old.checked_at is not null and new.checked_at is null then
				raise exception 'this test refuses the timer mark';
			end if;
			return new;
		end $$`)
	apitest.SeedExec(t, rig.Database, "install the recovery-mark failure", `
		create trigger refuse_close_unread_mark before update on pull_request_heads
		for each row execute function refuse_close_unread_mark()`)
	before := closeEvidenceRow(t, rig)
	testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)),
		apicode.ClosePullRequestOpen, apitest.CloseRepo+"#91")
	if after := closeEvidenceRow(t, rig); after != before {
		t.Fatalf("the failed mark changed the stored blocker:\nbefore %s\nafter %s", before, after)
	}
}

func TestAStoredDecisionSeparatesAbsentAnswersFromExpiredRows(t *testing.T) {
	t.Parallel()
	now := time.Now()
	key := delivery.CloseBranchQuery{Repo: apitest.CloseRepo, Branch: "main", Commit: closeEvidenceHead}
	for _, tc := range []struct {
		name   string
		before bool
	}{
		{name: "successful unstored branch answer"},
		{name: "existing expired negative row", before: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := core.NewViewFactsForTest(core.ViewFactsFieldsForTest{Now: now, Branches: map[delivery.CloseBranchQuery]delivery.CloseBranchFact{
				key: {Repo: key.Repo, Branch: key.Branch, Commit: key.Commit},
			}, Remote: core.NewCloseRemoteForTest(core.CloseRemoteFieldsForTest{StorageOnly: true,
				Observed:   map[delivery.CloseBranchQuery]delivery.BranchAnswer{key: delivery.BranchUnknown},
				BranchRows: map[delivery.CloseBranchQuery]bool{key: tc.before}})})
			if tc.before {
				no, at := false, now.Add(-10*time.Minute)
				core.ViewFactsBranchesForTest(facts)[key] = delivery.CloseBranchFact{Repo: key.Repo, Branch: key.Branch, Commit: key.Commit,
					OnBranch: &no, CheckedAt: &at}
			}
			if got := facts.OnBranch(t.Context(), key.Repo, key.Branch, key.Commit); got != delivery.BranchUnknown {
				t.Fatalf("storage alone returned %v, want unknown", got)
			}
			if core.CloseMissesStrictForTest((*core.ViewFactsMissesForTest(facts))) != tc.before || (len(core.CloseMissesBranchesForTest(core.ViewFactsUnstoredForTest(facts))) == 1) == tc.before {
				t.Fatalf("strict=%+v unstored=%+v, want strict only for an existing expired row", (*core.ViewFactsMissesForTest(facts)), (*core.ViewFactsUnstoredForTest(facts)))
			}
		})
	}
}

func TestANeededHeldAncestryAnswerIsStoredWithoutAnotherComparison(t *testing.T) {
	t.Parallel()
	for _, fail := range []bool{false, true} {
		name := "stores"
		if fail {
			name = "write fails"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewCloseRig(t, map[bool]string{false: "VCEV", true: "VCEW"}[fail])
			if fail {
				closeCheckRefuseWrites(t, rig.Database, "commit_holds", "true")
			}
			pair := [3]string{apitest.CloseRepo, closeEvidenceHead, apitest.MergeCommit}
			live := core.NewLiveFactsForTest(core.LiveFactsFieldsForTest{Server: rig.Served.Server, ReadOnly: true})
			read := core.NewCloseCheckReadForTest(core.CloseCheckReadFieldsForTest{
				Authorize: func(context.Context) error { return nil },
				Copies:    *core.NewCloseCopiesForTest(core.CloseCopiesFieldsForTest{Holds: map[[3]string]delivery.HoldAnswer{pair: delivery.Holds}}),
				Run:       core.NewCloseRunForTest(core.CloseRunFieldsForTest{Live: live}),
			})
			before := len(rig.Github.Requests())
			misses := *core.NewCloseMissesForTest(core.CloseMissesFieldsForTest{Holds: []delivery.CloseHoldQuery{{Repo: pair[0], Commit: pair[1], Merge: pair[2]}}})
			_, restate, _, err := core.ServerFillCloseMissesForTest(rig.Served.Server, t.Context(), rig.Issue, read, misses)
			if err != nil || restate == fail {
				t.Fatalf("held ancestry fill restate=%t error=%v, want restate=%t", restate, err, !fail)
			}
			if got := len(rig.Github.Requests()) - before; got != 0 {
				t.Fatalf("held ancestry fill made %d GitHub requests, want none", got)
			}
			answer, err := delivery.StoredCommitHold(t.Context(), rig.Database.Pool, pair[0], pair[1], pair[2])
			want := delivery.Holds
			if fail {
				want = delivery.HoldUnknown
			}
			if err != nil || answer != want {
				t.Fatalf("stored ancestry=%v error=%v, want %v", answer, err, want)
			}
		})
	}
}

func TestAVerifiedCloseAtAnotherRevisionWritesNoEvidence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, project, stored, fetched string
		needed                         bool
		ahead                          int
	}{
		{name: "behind the issue with a needed closed row", project: "VCUB", stored: "closed", fetched: "merged", needed: true, ahead: -1},
		{name: "at the revision its own fill would reach", project: "VCUC", stored: "closed", fetched: "merged", needed: true, ahead: 2},
		{name: "behind the issue with an open row to mark", project: "VCUD", stored: "open", fetched: "closed", ahead: -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCloseEvidenceRig(t, tc.project, tc.stored, tc.fetched, false, true, tc.needed)
			before := closeEvidenceRow(t, rig)
			revision, otherRevision := rig.Revision(t), apitest.ReadMarkedIssueState(t, rig.Database, rig.other).LastSeq
			expected := revision + tc.ahead
			refused := testserver.WantCloseRefused(t, rig.Close(t, rig.Daemon, uuid.NewString(), expected), apicode.CloseRevisionStale)
			if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(revision) {
				t.Errorf("the refusal names %+v, want expected revision %d and current %d", refused, expected, revision)
			}
			if after := closeEvidenceRow(t, rig); after != before {
				t.Errorf("the close changed the stored pull request:\nbefore %s\nafter  %s", before, after)
			}
			for issue, want := range map[string]int{rig.Issue: revision, rig.other: otherRevision} {
				if got := apitest.ReadMarkedIssueState(t, rig.Database, issue).LastSeq; got != want {
					t.Errorf("the close moved %s from revision %d to %d", issue, want, got)
				}
				if got := rig.EventCount(t, issue, delivery.AttributionEventType); got != 0 {
					t.Errorf("the close appended %d attribution events to %s, want none", got, issue)
				}
			}
			if rig.Status(t) == "done" || rig.CloseRecords(t) != 1 {
				t.Errorf("the close left %s %s with %d close records, want open with one refusal", rig.Issue, rig.Status(t), rig.CloseRecords(t))
			}
		})
	}
}

func TestAVerifiedCloseProvesItsChecksAfterItsIssueReachesItsRevision(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCUE", "closed", "merged", false, true, true)
	expected := rig.Revision(t) + 1
	var discovered, reached atomic.Bool
	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		discovered.Store(true)
		_, _ = w.Write(*rig.answer)
	})
	rig.discoveryAnswer.Store(&handler)
	gate := storetest.NewStatementGate()
	(*api.ServerDepsForTest(rig.Served)).Store = storetest.TracedStore(t, rig.Database, gate)
	gate.Arm(func(data pgx.TraceQueryStartData) bool {
		return discovered.Load() && data.SQL == "select project_key from issues where key = $1"
	}, func(context.Context, *pgx.Conn) {
		apitest.SeedEvents(t, rig.Database, rig.Issue, 1, 0)
		reached.Store(true)
	})
	response := rig.Close(t, rig.Daemon, uuid.NewString(), expected)
	if !reached.Load() {
		t.Fatalf("the close answered %d %s before its issue reached revision %d", response.Code, response.Body.String(), expected)
	}
	refused := testserver.WantCloseRefused(t, response, apicode.CloseRevisionStale)
	if refused.ExpectedRevision != int64(expected) || refused.Revision != int64(expected+2) {
		t.Errorf("the refusal names %+v, want expected revision %d and current %d after the close's own fill", refused, expected, expected+2)
	}
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'merged' and head_sha = $2 and issue_key = $3
		and attribution_complete and checked_at is not null`, rig.repo, closeEvidenceHead, rig.Issue); got != 1 {
		t.Errorf("the close stored %d merged rows its checks need, want one", got)
	}
	if rig.Status(t) == "done" || rig.CloseRecords(t) != 1 || rig.Events(t, "issue.closed") != 0 {
		t.Errorf("the close left %s %s with %d close records, want open with one refusal", rig.Issue, rig.Status(t), rig.CloseRecords(t))
	}
}

func TestARefusalMarkMatchesRepositorySpellings(t *testing.T) {
	t.Parallel()
	rig := newCloseEvidenceRig(t, "VCEY", "open", "closed", false, true, false)
	ctx := core.WithCloseRequest(t.Context(), rig.Issue)
	core.CloseRequestKeepPullsForTest(core.CloseRequestOfForTest(ctx), strings.ToUpper(rig.repo), closeEvidenceHead, *core.NewCommitPullsAnswerForTest(core.CommitPullsAnswerFieldsForTest{
		Pulls: delivery.CommitPulls{Heads: []delivery.PullRequestHead{{
			Repo: strings.ToUpper(rig.repo), Number: 91, State: "closed", IssueKey: &rig.other,
		}}},
	}))
	facts := core.NewLiveFactsForTest(core.LiveFactsFieldsForTest{Server: rig.Served.Server, ReadOnly: true})
	core.LiveFactsMarkRefusedPullsUnreadForTest(facts, ctx, rig.Issue, []core.CloseBlock{*core.NewCloseBlockForTest(core.CloseBlockFieldsForTest{
		Code: apicode.ClosePullRequestOpen, Keys: []string{rig.repo + "#91"},
	})})
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'open' and attribution_complete
			and checked_at is null and issue_key = $2`, rig.repo, rig.Issue); got != 1 {
		t.Fatalf("the differently spelled held answer left %d unread open blockers, want one", got)
	}
}

func TestABranchFillConfirmsTheAnswerItStored(t *testing.T) {
	t.Parallel()
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind([2]string{"main", closeEvidenceHead}))
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", closeEvidenceHead, false)
	apitest.SeedExec(t, rig.database, "expire the branch answer before the live read", `
		update branch_commits set checked_at = now() - interval '10 minutes'
		where repo = lower($1) and branch = 'main' and sha = $2`, apitest.CloseCheckRepo, closeEvidenceHead)
	ctx := core.WithCloseRequest(t.Context())
	live := core.NewLiveFactsForTest(core.LiveFactsFieldsForTest{Server: rig.served.Server, ReadOnly: true})
	if answer := live.OnBranch(ctx, apitest.CloseCheckRepo, "main", closeEvidenceHead); answer != delivery.BranchCarries {
		t.Fatalf("the live branch answer = %v, want carries", answer)
	}
	if answer, stored := core.LiveFactsFillOnBranchForTest(live, ctx, apitest.CloseCheckRepo, "main", closeEvidenceHead); answer != delivery.BranchCarries || !stored {
		t.Fatalf("the branch fill = %v, stored %t; want carries and stored", answer, stored)
	}
	key := delivery.CloseBranchQuery{Repo: strings.ToLower(apitest.CloseCheckRepo), Branch: "main", Commit: closeEvidenceHead}
	row := delivery.CloseBranchFact{Repo: key.Repo, Branch: key.Branch, Commit: key.Commit}
	if err := rig.database.Pool.QueryRow(ctx, `
		select on_branch, checked_at from branch_commits where repo = $1 and branch = $2 and sha = $3`,
		key.Repo, key.Branch, key.Commit).Scan(&row.OnBranch, &row.CheckedAt); err != nil {
		t.Fatal(err)
	}
	facts := core.NewViewFactsForTest(core.ViewFactsFieldsForTest{Now: api.ServerResultsNowForTest(rig.served), Branches: map[delivery.CloseBranchQuery]delivery.CloseBranchFact{key: row},
		Remote: core.NewCloseRemoteForTest(core.CloseRemoteFieldsForTest{StorageOnly: true, Observed: live.Observed, BranchRows: core.LiveFactsBranchRowsForTest(live)})})
	if answer := facts.OnBranch(ctx, key.Repo, key.Branch, key.Commit); answer != delivery.BranchCarries || core.CloseMissesAnyForTest((*core.ViewFactsMissesForTest(facts))) {
		t.Fatalf("the stored branch decision = %v, misses %+v; want carries with no miss", answer, (*core.ViewFactsMissesForTest(facts)))
	}
}
