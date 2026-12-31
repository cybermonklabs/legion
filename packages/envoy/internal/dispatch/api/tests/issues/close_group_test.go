//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAGroupClosesRetryChecksTheCallersAuthorityBeforeItReadsOrSettlesAgain(t *testing.T) {
	t.Parallel()
	rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	root := rig.Issue(t, []string{"legion"}, "", "in_progress")
	child := rig.Issue(t, nil, root, "todo")
	grandchild := rig.PersonIssue(t, map[string]any{"parent": child, "spec": "Context\n"})
	apitest.CloseCheckDocument(t, rig.Handler, grandchild.Key, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, rig.Database, grandchild.Key)
	pass := apitest.ResultBody("k1", "pass", head, nil)
	delete(pass, "role")
	apitest.RequireTaken(t, "record a person's pass", testserver.RecordResult(t, rig.Handler, grandchild.Key, pass), http.StatusCreated)
	controller := rig.ProvenSession(t, apitest.ChildStatusController)

	var mu sync.Mutex
	confirmed := map[string]int{}
	var before []childStatusSnapshot
	versions := 0
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		switch {
		case key == child && n == 1:
			apitest.RequireTaken(t, "record another pass", testserver.RecordResult(t, rig.Handler, grandchild.Key, pass), http.StatusCreated)
			if _, err := apitest.ReplaceDocumentText(rig.Database, (*api.ServerDepsForTest(rig.Served)).Docs, grandchild.PrimaryArtifactID,
				"Context\n\nAn edit made after the group was read.\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
				t.Errorf("edit the grandchild's spec: %v", err)
			}
		case key == grandchild.Key && n == 2:
			apitest.SeedExec(t, rig.Database, "unbind the project's status controller", `
				update project_controllers set status_session = null where project_key = $1
			`, apitest.BrokerTestProject)
			before = childStatusSnapshotOf(t, rig, root, child, grandchild.Key)
			versions = apitest.UploadedVersionCount(t, rig.Database, grandchild.PrimaryArtifactID)
		}
		return nil
	}

	answer := controller.Send(t, http.MethodPost, apitest.LegionStatusChangePath(child), map[string]any{"status": "done", "include_children": true})
	if before == nil {
		t.Fatalf("the group close never reached its first write's confirmation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	apitest.RequireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	requireChildStatusUnchanged(t, rig, before, root, child, grandchild.Key)
	if after := apitest.UploadedVersionCount(t, rig.Database, grandchild.PrimaryArtifactID); after != versions {
		t.Errorf("the refused retry left the grandchild's spec %d versions, want %d: it settled the pending edit", after, versions)
	}
}

func TestAGroupClosesRetryChecksTheCallersAuthorityForEachIssueItReadsAgain(t *testing.T) {
	t.Parallel()
	const (
		firstMerge = "6a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		firstOld   = "6a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		childMerge = "6a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
		childOld   = "6a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
	)
	rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged))
	testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
	named := rig.Issue(t, nil, "", "todo")
	middle := rig.Issue(t, nil, named, "todo")
	first := rig.Issue(t, nil, middle, "todo")
	child := rig.PersonIssue(t, map[string]any{"parent": named, "labels": []string{"legion"}, "spec": "Context\n"})
	retracted := map[string]string{}
	for _, member := range []struct {
		key, merge, old string
		number          int
	}{{first, firstMerge, firstOld, 81}, {child.Key, childMerge, childOld, 82}} {
		apitest.CloseCheckDocument(t, rig.Handler, member.key, apitest.CiCheckBlock("k1", `when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseCheckRepo, member.number, member.merge, member.key, "main", member.merge)
		apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseCheckRepo, "main", member.merge, true)
		apitest.WriteBranchAnswer(t, rig.Database, apitest.CloseCheckRepo, "main", member.old, false)
		recordPersonResult(t, rig.Handler, member.key, "k1", "pass", member.old)
		retracted[member.key] = recordPersonResult(t, rig.Handler, member.key, "k1", "pass", member.merge)
		recordPersonResult(t, rig.Handler, member.key, "k1", "pass", member.merge)
	}
	childBranchAnswer := func() string {
		t.Helper()
		var row string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(format('%s %s %s %s', repo, branch, on_branch, checked_at), ';'), '') from branch_commits where sha = $1
		`, childOld).Scan(&row); err != nil {
			t.Fatalf("read the child's stored branch answer: %v", err)
		}
		return row
	}
	storedHeads := func() string {
		t.Helper()
		var heads string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(format('%s#%s %s %s %s', repo, number, head_sha, state, issue_key), ';' order by repo, number), '') from pull_request_heads
		`).Scan(&heads); err != nil {
			t.Fatalf("read the stored heads: %v", err)
		}
		return heads
	}
	controller := rig.ProvenSession(t, apitest.ChildStatusController)

	var mu sync.Mutex
	confirmed := map[string]int{}
	var before []childStatusSnapshot
	var branchBefore, headsBefore string
	versions := 0
	(*api.ServerCloseConfirmingForTest(rig.Served)) = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		n := confirmed[key]
		mu.Unlock()
		if key != first || n != 2 {
			return nil
		}
		apitest.SeedExec(t, rig.Database, "unbind the project's status controller", `
			update project_controllers set status_session = null where project_key = $1
		`, apitest.BrokerTestProject)
		apitest.SeedExec(t, rig.Database, "the stored answers that the older passes are off main expire", `
			update branch_commits set checked_at = now() - interval '1 hour' where repo = $1 and branch = 'main' and sha = any($2)
		`, apitest.CloseCheckRepo, []string{firstOld, childOld})
		apitest.SeedExec(t, rig.Database, "another request retracts a pass of each issue", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where id::text = any($1)
		`, []string{retracted[first], retracted[child.Key]})
		before = childStatusSnapshotOf(t, rig, named, middle, first, child.Key)
		branchBefore, headsBefore = childBranchAnswer(), storedHeads()
		versions = apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID)
		return nil
	}

	answer := controller.Send(t, http.MethodPost, apitest.LegionStatusChangePath(named), map[string]any{"status": "done", "include_children": true})
	if before == nil {
		t.Fatalf("the group close never reached its first write's confirmation: status=%d body=%s", answer.Code, answer.Body.String())
	}
	apitest.RequireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
	mu.Lock()
	childConfirmed := confirmed[child.Key]
	mu.Unlock()
	if childConfirmed < 2 {
		t.Errorf("the group confirmed the child %d times, want it confirmed again after the first issue's read again", childConfirmed)
	}
	requireChildStatusUnchanged(t, rig, before, named, middle, first, child.Key)
	if after := childBranchAnswer(); after != branchBefore {
		t.Errorf("the refused close changed the child's stored branch answer from %q to %q: it read the child again before checking the caller", branchBefore, after)
	}
	if after := storedHeads(); after != headsBefore {
		t.Errorf("the refused close changed the stored heads from %q to %q", headsBefore, after)
	}
	if after := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID); after != versions {
		t.Errorf("the refused close left the child's spec %d versions, want %d", after, versions)
	}
}

func recordPersonResult(t *testing.T, handler http.Handler, issue, check, verdict, commit string) string {
	t.Helper()
	body := apitest.ResultBody(check, verdict, commit, nil)
	delete(body, "role")
	recorded := testserver.RecordResult(t, handler, issue, body)
	apitest.RequireTaken(t, "record a person's "+verdict+" of "+check, recorded, http.StatusCreated)
	return apitest.DecodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID
}

func TestAGroupCloseConfirmsEveryIssueAgainAfterAReadStoresAHold(t *testing.T) {
	t.Parallel()
	const (
		childHead   = "9d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
		childMerge  = "9d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
		parentHead  = "9d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		parentMerge = "9d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
		toolsHead   = "9d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
		toolsMerge  = "9d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d"
		shared      = "9d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d"
		toolsRetry  = "9d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d"
	)
	for _, path := range closeRequestPaths[1:] {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			var holdAsks atomic.Int32
			handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, nil, "main", func(base, head string) (int, string) {
				if base == shared && head == toolsMerge {
					holdAsks.Add(1)
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			})
			parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A group close whose parent's read stores a hold").Key
			child := closeGroupMember(t, handler, parent, "The child whose linked failure a stored hold places")
			grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
			members := []string{grandchild, child, parent}
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 41, childHead, child, "main", childMerge)
			apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 42, parentHead, parent, "main", parentMerge)
			apitest.WriteKnownMergeOnBase(t, database, closeTools, 70, toolsHead, "", "main", toolsMerge)
			apitest.WriteKnownMergeOnBase(t, database, closeTools, 71, toolsRetry, "", "main", toolsMerge)
			for _, commit := range []string{childMerge, parentMerge, shared} {
				apitest.WriteBranchAnswer(t, database, apitest.CloseCheckRepo, "main", commit, true)
			}
			apitest.WriteBranchAnswer(t, database, closeTools, "main", toolsMerge, true)
			apitest.WriteBranchAnswer(t, database, closeTools, "main", shared, false)
			closeHolds(t, database, apitest.CloseCheckRepo, shared, childMerge, true)
			closeHolds(t, database, apitest.CloseCheckRepo, shared, parentMerge, true)
			for _, member := range []struct {
				key, verdict string
				link         int
			}{{child, "fail", 70}, {parent, "pass", 71}} {
				apitest.CloseCheckDocument(t, handler, member.key, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
				apitest.LinkPullRequests(t, handler, member.key, fmt.Sprintf("https://github.com/acme/tools/pull/%d", member.link))
				recorded := closeRig{handler: handler, database: database, issue: member.key}
				recorded.record(t, "k1", member.verdict, shared, closeTools)
				recorded.record(t, "k1", "pass", shared, apitest.CloseCheckRepo)
				if stands := apitest.CheckOf(t, apitest.ReadResults(t, handler, member.key), "k1").PassStands; stands.Answer != model.PassStandsYes {
					t.Fatalf("before the close k1 of %s stands %+v, want yes", member.key, stands)
				}
			}
			if asked := holdAsks.Load(); asked != 0 {
				t.Fatalf("the reads before the close asked GitHub %d times whether %s holds %s, want none while acme/tools' main does not hold it", asked, shared, toolsMerge)
			}

			var mu sync.Mutex
			confirmed := map[string]int{}
			(*api.ServerCloseConfirmingForTest(served)) = func(_ context.Context, key string) func() {
				mu.Lock()
				confirmed[key]++
				turn := key == parent && confirmed[key] == 1
				mu.Unlock()
				if turn {
					apitest.WriteBranchAnswer(t, database, closeTools, "main", shared, true)
					if !path.projects {
						testserver.CloseCheckResult(t, handler, parent, "k1", "pass", shared)
					}
				}
				return nil
			}
			answer := apitest.DispatchRequest(t, handler, path.method, path.path(parent),
				map[string]any{path.field: "done", "include_children": true}, "alice")
			apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, child, "k1 (unknown, pass_and_fail)")
			if !path.projects {
				closeCheckNoChanges(t, answer)
			}
			if holdAsks.Load() == 0 {
				t.Errorf("no read asked GitHub whether %s holds %s", shared, toolsMerge)
			}
			for _, key := range members {
				apitest.CloseCheckStatus(t, database, key, "triage", false)
			}
		})
	}
}

func TestAGroupCloseConfirmsEveryIssueAgainAfterAStaleReadStoresAPullRequest(t *testing.T) {
	t.Parallel()
	const (
		childHead  = "9f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
		childMerge = "9f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
	)
	rig := newCloseEvidenceRig(t, "CLOSE", "closed", "merged", false, true, true)
	child := closeGroupMember(t, rig.Handler, rig.Issue, "The child whose pass another request retracts")
	grandchild := closeGroupMember(t, rig.Handler, child, "The grandchild the group writes first")
	apitest.CloseCheckDocument(t, rig.Handler, child, apitest.CiCheckBlock("c1", apitest.CiCheckOrdinary))
	apitest.WriteKnownMergeOnBase(t, rig.Database, rig.repo, 31, childHead, child, "main", childMerge)
	testserver.CloseCheckResult(t, rig.Handler, child, "c1", "pass", childHead)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.Handler, child), "c1").PassStands; stands.Answer != model.PassStandsYes {
		t.Fatalf("before the close c1 of %s stands %+v, want yes", child, stands)
	}
	discovery := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := rig.Database.Pool.Exec(t.Context(), `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where issue_key = $1
		`, child); err != nil {
			t.Errorf("retract the child's pass while the parent asks GitHub: %v", err)
		}
		_, _ = w.Write(*rig.answer)
	})
	rig.discoveryAnswer.Store(&discovery)
	answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, apitest.LegionStatusChangePath(rig.Issue),
		map[string]any{"status": "done", "include_children": true}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, child, "c1 (")
	closeCheckNoChanges(t, answer)
	if got := apitest.CountRows(t, rig.Database, `select count(*) from pull_request_heads
		where repo = $1 and number = 91 and state = 'merged' and issue_key = $2`, rig.repo, rig.Issue); got != 1 {
		t.Errorf("the group stored %d merges of pull request 91 for %s, want one", got, rig.Issue)
	}
	for _, key := range []string{grandchild, child, rig.Issue} {
		apitest.CloseCheckStatus(t, rig.Database, key, "triage", false)
	}
}

func TestAGroupCloseReadsAnIssueItDidNotReadBeforeItsFirstWrite(t *testing.T) {
	t.Parallel()
	const grandchildMerge = "9e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	var armed, closedByOther atomic.Bool
	var child string
	var database *store.Store
	failures := make(chan error, 1)
	handler, stored, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base != "main" || head != grandchildMerge {
			return http.StatusOK, "diverged"
		}
		if armed.CompareAndSwap(true, false) {
			_, err := database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = $1`, child)
			if err != nil {
				failures <- err
			}
			closedByOther.Store(err == nil)
		}
		return http.StatusOK, "behind"
	})
	database = stored
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A group close one of whose issues another caller closes and opens").Key
	child = closeGroupMember(t, handler, parent, "The child another caller closes and opens")
	grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
	members := []string{grandchild, child, parent}
	apitest.CloseCheckDocument(t, handler, grandchild, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 51, grandchildMerge, grandchild, "main", grandchildMerge)
	testserver.CloseCheckResult(t, handler, grandchild, "k9", "pass", grandchildMerge)
	apitest.CloseCheckDocument(t, handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 52, State: "merged", Issue: child, MergedAt: &apitest.MergedHeadsAt})
	testserver.CloseCheckResult(t, handler, child, "k1", "fail", fmt.Sprintf("%040d", 52))

	var mu sync.Mutex
	confirmed := map[string]int{}
	(*api.ServerCloseConfirmingForTest(served)) = func(_ context.Context, key string) func() {
		mu.Lock()
		confirmed[key]++
		reopen := key == parent && confirmed[key] == 1
		mu.Unlock()
		if reopen {
			apitest.SeedExec(t, database, "another caller opens the child again", `
				update issues set status = 'triage', closed_at = null where key = $1
			`, child)
		}
		return nil
	}
	armed.Store(true)
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	select {
	case err := <-failures:
		t.Fatalf("close the child as another caller: %v", err)
	default:
	}
	if !closedByOther.Load() {
		t.Fatal("the change never read the grandchild's merge from GitHub, so no other caller closed the child")
	}
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, child, "k1 (no, fail)")
	closeCheckNoChanges(t, answer)
	for _, key := range members {
		apitest.CloseCheckStatus(t, database, key, "triage", false)
	}
}

func TestAGroupCloseCountsAnIssuesStaleWindowsAcrossItsReturnToConfirmation(t *testing.T) {
	t.Parallel()
	handler, database, served := testserver.ResultsGitHubServed(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged)
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A group close whose child is stale in four windows").Key
	child := closeGroupMember(t, handler, parent, "The child the group writes first")
	apitest.CloseCheckDocument(t, handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 61, State: "merged", Issue: child, MergedAt: &apitest.MergedHeadsAt})
	head := fmt.Sprintf("%040d", 61)
	recorded := testserver.RecordResult(t, handler, child, apitest.ResultBody("k1", "pass", head, nil))
	apitest.RequireTaken(t, "record the child's pass", recorded, http.StatusCreated)
	first := apitest.DecodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, recorded).Result.ID

	var mu sync.Mutex
	confirmed := 0
	(*api.ServerCloseConfirmingForTest(served)) = func(_ context.Context, key string) func() {
		if key != child {
			return nil
		}
		mu.Lock()
		confirmed++
		n := confirmed
		mu.Unlock()
		switch n {
		case 1, 2, 3, 6:
			testserver.CloseCheckResult(t, handler, child, "k1", "pass", head)
		case 5:
			apitest.SeedExec(t, database, "another request retracts the child's first pass, inside the write's transaction", `
				insert into check_result_retractions (result_id, reason, actor)
				select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}' from check_results where id::text = $1
			`, first)
		}
		return nil
	}
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	apitest.CloseCheckRefusal(t, answer, http.StatusServiceUnavailable, "ISSUE_CHECKS_CHANGED", child)
	closeCheckNoChanges(t, answer)
	mu.Lock()
	got := confirmed
	mu.Unlock()
	if got != 6 {
		t.Errorf("the close confirmed the child %d times, want 6: four windows before any write, its first write, and one window after it", got)
	}
	apitest.CloseCheckStatus(t, database, child, "triage", false)
	apitest.CloseCheckStatus(t, database, parent, "triage", false)
}

func TestAGroupRetryChecksTheCallersAuthorityBeforeEachRound(t *testing.T) {
	t.Parallel()
	for _, round := range []string{"refusal_round", "settlement_round"} {
		t.Run(round, func(t *testing.T) {
			t.Parallel()
			rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeRequestDiverged))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
			root := rig.Issue(t, []string{"legion"}, "", "in_progress")
			child := rig.Issue(t, nil, root, "todo")
			grandchild := rig.PersonIssue(t, map[string]any{"parent": child, "spec": "Context\n"})
			apitest.CloseCheckDocument(t, rig.Handler, grandchild.Key, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			head := apitest.CloseCheckStoredMerge(t, rig.Database, grandchild.Key)
			pass := apitest.ResultBody("k1", "pass", head, nil)
			delete(pass, "role")
			fail := apitest.ResultBody("k1", "fail", head, nil)
			delete(fail, "role")
			apitest.RequireTaken(t, "record a person's pass", testserver.RecordResult(t, rig.Handler, grandchild.Key, pass), http.StatusCreated)
			var failure string
			if round == "refusal_round" {
				failed := testserver.RecordResult(t, rig.Handler, grandchild.Key, fail)
				apitest.RequireTaken(t, "record a failure", failed, http.StatusCreated)
				failure = apitest.DecodeBody[apitest.RecordedResult](t, failed).Result.ID
			}
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			var mu sync.Mutex
			changed := false
			var before []childStatusSnapshot
			var readsAtRevocation int64
			versions := apitest.UploadedVersionCount(t, rig.Database, grandchild.PrimaryArtifactID)
			reads := closeRequestLiveReads(rig.Served)
			(*api.ServerCloseConfirmingForTest(rig.Served)) = func(_ context.Context, key string) func() {
				mu.Lock()
				first := key == grandchild.Key && !changed
				changed = changed || first
				mu.Unlock()
				if !first {
					return nil
				}
				if round == "refusal_round" {
					if retracted := apitest.RetractAsPerson(t, rig.Handler, failure, "The failure was recorded against the wrong run."); retracted.Code/100 != 2 {
						t.Errorf("retract the failure: %d %s", retracted.Code, retracted.Body.String())
					}
				} else if failed := testserver.RecordResult(t, rig.Handler, grandchild.Key, fail); failed.Code != http.StatusCreated {
					t.Errorf("record a failure: %d %s", failed.Code, failed.Body.String())
				}
				if _, err := apitest.ReplaceDocumentText(rig.Database, (*api.ServerDepsForTest(rig.Served)).Docs, grandchild.PrimaryArtifactID,
					"Context\n\nAn edit made after the group was read.\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
					t.Errorf("edit the grandchild's spec: %v", err)
				}
				apitest.SeedExec(t, rig.Database, "unbind the project's status controller",
					`update project_controllers set status_session = null where project_key = $1`, apitest.BrokerTestProject)
				snapshot, count := childStatusSnapshotOf(t, rig, root, child, grandchild.Key), apitest.UploadedVersionCount(t, rig.Database, grandchild.PrimaryArtifactID)
				mu.Lock()
				before, versions, readsAtRevocation = snapshot, count, reads.Load()
				mu.Unlock()
				return nil
			}
			answer := controller.Send(t, http.MethodPost, apitest.LegionStatusChangePath(child), map[string]any{"status": "done", "include_children": true})
			mu.Lock()
			defer mu.Unlock()
			if !changed {
				t.Fatalf("the close never confirmed the grandchild: %d %s", answer.Code, answer.Body.String())
			}
			apitest.RequireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
			requireChildStatusUnchanged(t, rig, before, root, child, grandchild.Key)
			if after := apitest.UploadedVersionCount(t, rig.Database, grandchild.PrimaryArtifactID); after != versions {
				t.Errorf("the refused close left the grandchild's spec %d versions, not %d: it settled the pending edit", after, versions)
			}
			if got := reads.Load(); got != readsAtRevocation {
				t.Errorf("the close read its issues %d more times after its caller lost authority, want none", got-readsAtRevocation)
			}
		})
	}
}

type closeStatusReadHook struct {
	armed    atomic.Bool
	reads    atomic.Int32
	members  []string
	database *store.Store
	failures chan error
}

func (h *closeStatusReadHook) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !h.armed.Load() || data.SQL != core.IssueStatusReadForTest || len(data.Args) != 1 {
		return ctx
	}
	key, _ := data.Args[0].(string)
	member := false
	for _, held := range h.members {
		member = member || held == key
	}
	if !member {
		return ctx
	}
	statement := ""
	switch h.reads.Add(1) {
	case 1:
		statement = `update issues set status = 'done', closed_at = now() where key = any($1)`
	case int32(len(h.members)) + 1:
		statement = `update issues set status = 'triage', closed_at = null where key = any($1)`
	default:
		return ctx
	}
	if _, err := h.database.Pool.Exec(context.WithoutCancel(ctx), statement, h.members); err != nil {
		h.failures <- err
	}
	return ctx
}

func (h *closeStatusReadHook) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAGroupCloseConfirmsItsIssuesBeforeItsFirstWriteWhenItReadNoneOfThem(t *testing.T) {
	t.Parallel()
	const grandchildMerge = "9e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
	hook := &closeStatusReadHook{failures: make(chan error, 2)}
	options := testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
		if base == "main" && head == grandchildMerge {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	options.Store, options.Tracer = storetest.Open(t), hook
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	database := options.Store
	hook.database = database
	parent := testserver.IssueInRepository(t, handler, "CLOSE", apitest.CloseCheckRepo, "A group close whose issues another caller closes and opens").Key
	child := closeGroupMember(t, handler, parent, "The child whose check fails")
	grandchild := closeGroupMember(t, handler, child, "The grandchild the group writes first")
	hook.members = []string{grandchild, child, parent}
	apitest.CloseCheckDocument(t, handler, grandchild, apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, database, apitest.CloseCheckRepo, 51, grandchildMerge, grandchild, "main", grandchildMerge)
	testserver.CloseCheckResult(t, handler, grandchild, "k9", "pass", grandchildMerge)
	apitest.CloseCheckDocument(t, handler, child, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WritePullRequestHeads(t, database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 52, State: "merged", Issue: child, MergedAt: &apitest.MergedHeadsAt})
	testserver.CloseCheckResult(t, handler, child, "k1", "fail", fmt.Sprintf("%040d", 52))

	hook.armed.Store(true)
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, apitest.LegionStatusChangePath(parent),
		map[string]any{"status": "done", "include_children": true}, "alice")
	hook.armed.Store(false)
	select {
	case err := <-hook.failures:
		t.Fatalf("close or open the group's issues as another caller: %v", err)
	default:
	}
	if got, want := hook.reads.Load(), int32(len(hook.members))+1; got < want {
		t.Fatalf("the change read whether its issues are open %d times, want at least %d: one closed read of each issue and one read after they opened again", got, want)
	}
	apitest.CloseCheckRefusal(t, answer, http.StatusConflict, apitest.CloseCheckNotPassing, child, "k1 (no, fail)")
	closeCheckNoChanges(t, answer)
	for _, key := range hook.members {
		apitest.CloseCheckStatus(t, database, key, "triage", false)
	}
}

func TestAPatchCloseChecksTheCallersAuthorityAgainBeforeItSettles(t *testing.T) {
	t.Parallel()
	const (
		merge      = "4e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		descendant = "4e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
	)
	for _, name := range []string{"authorized", "revoked_during_the_read"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			revoked := name == "revoked_during_the_read"
			var during atomic.Pointer[func()]
			var compared atomic.Bool
			rig := childStatusRigOn(t, testserver.ResultsGitHubOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", func(base, head string) (int, string) {
				switch {
				case base == "main" && head == descendant:
					if change := during.Load(); change != nil && compared.CompareAndSwap(false, true) {
						(*change)()
					}
					return http.StatusOK, "behind"
				case base == descendant && head == merge:
					return http.StatusOK, "behind"
				}
				return http.StatusOK, "diverged"
			}))
			testserver.SetDefaultRepository(t, rig.Handler, apitest.BrokerTestProject, apitest.CloseCheckRepo)
			root := rig.Issue(t, []string{"legion"}, "", "in_progress")
			child := rig.PersonIssue(t, map[string]any{"parent": root, "spec": "Context\n"})
			apitest.CloseCheckDocument(t, rig.Handler, child.Key, apitest.CiCheckBlock("k9", `when="after_merge"`))
			apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseCheckRepo, 12, merge, child.Key, "main", merge)
			pass := apitest.ResultBody("k9", "pass", descendant, nil)
			delete(pass, "role")
			apitest.RequireTaken(t, "record a person's pass", testserver.RecordResult(t, rig.Handler, child.Key, pass), http.StatusCreated)
			apitest.SeedExec(t, rig.Database, "forget the branch answer the record learned",
				`delete from branch_commits where repo = lower($1) and branch = 'main' and sha = $2`, apitest.CloseCheckRepo, descendant)
			controller := rig.ProvenSession(t, apitest.ChildStatusController)
			var mu sync.Mutex
			var before []childStatusSnapshot
			var versions int
			if revoked {
				change := func() {
					if _, err := apitest.ReplaceDocumentText(rig.Database, (*api.ServerDepsForTest(rig.Served)).Docs, child.PrimaryArtifactID,
						"Context\n\nAn edit made while the close read.\n", model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}); err != nil {
						t.Errorf("edit the spec: %v", err)
					}
					apitest.SeedExec(t, rig.Database, "unbind the project's status controller",
						`update project_controllers set status_session = null where project_key = $1`, apitest.BrokerTestProject)
					snapshot, count := childStatusSnapshotOf(t, rig, root, child.Key), apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID)
					mu.Lock()
					before, versions = snapshot, count
					mu.Unlock()
				}
				during.Store(&change)
			}
			answer := controller.Send(t, http.MethodPatch, "/api/v1/issues/"+child.Key, map[string]any{"status": "done"})
			if !revoked {
				apitest.RequireTaken(t, "the authorized close", answer, http.StatusOK)
				apitest.CloseCheckStatus(t, rig.Database, child.Key, "done", true)
				return
			}
			if !compared.Load() {
				t.Fatalf("premise: the close never compared %s with main: %d %s", descendant, answer.Code, answer.Body.String())
			}
			apitest.RequireRefused(t, answer, http.StatusForbidden, "STATUS_WRITE_NOT_PERMITTED")
			mu.Lock()
			defer mu.Unlock()
			if after := apitest.UploadedVersionCount(t, rig.Database, child.PrimaryArtifactID); after != versions {
				t.Errorf("the refused close left the spec %d versions, not %d: it settled the pending edit", after, versions)
			}
			requireChildStatusUnchanged(t, rig, before, root, child.Key)
		})
	}
}
