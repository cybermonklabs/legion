//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	closeTools   = "acme/tools"
	closeGadgets = "acme/gadgets"
	closeHidden  = "acme/hidden"
)

func closeDiscoveryRig(t *testing.T, repos ...string) (closeRig, *apitest.CommitPullsFake) {
	t.Helper()
	handler, database, served, fake := testserver.ReadThroughGitHub(t, repos...)
	return closeRig{handler: handler, database: database, served: served, sent: fake.Sent}, fake
}

func closeCompareRig(t *testing.T, repos map[string]bool, answer func(base, head string) (int, string), routes ...apitest.GitHubRoute) closeRig {
	t.Helper()
	options, counter := testserver.ResultsGitHubCountedOptions(t, repos, nil, "main", answer, routes...)
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.repositoryReads = func(repo string) int {
		reads := 0
		for _, request := range counter.Requests() {
			if request.Method == http.MethodGet && strings.EqualFold(request.Path, "/repos/"+repo) {
				reads++
			}
		}
		return reads
	}
	return rig
}

func (rig closeRig) readsRepositoryAtMostOnce(repo string) closeRig {
	before := rig.repositoryReads(repo)
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := rig.repositoryReads(repo) - before; got > 1 {
			t.Errorf("the close on the %s read %s from GitHub %d times, want at most once", path, repo, got)
		}
	}
	return rig
}

func closeServedRig(t *testing.T, options testserver.TestServerOptions, sent func() int) closeRig {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, options)
	if options.Store != nil {
		database = options.Store
	}
	return closeRig{handler: handler, database: database, served: served, sent: sent}
}

func closeBehind(pairs ...[2]string) func(base, head string) (int, string) {
	return func(base, head string) (int, string) {
		for _, pair := range pairs {
			if pair[0] == base && pair[1] == head {
				return http.StatusOK, "behind"
			}
		}
		return http.StatusOK, "diverged"
	}
}

func (rig *closeRig) open(t *testing.T, title, document string) {
	t.Helper()
	rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, title).Key
	apitest.CloseCheckDocument(t, rig.handler, rig.issue, document)
}

func (rig closeRig) record(t *testing.T, check, verdict, commit, repo string) {
	t.Helper()
	response := testserver.RecordResult(t, rig.handler, rig.issue, apitest.ResultBody(check, verdict, commit, nil))
	apitest.RequireTaken(t, "record "+verdict+" of "+check, response, http.StatusCreated)
	id := apitest.DecodeBody[struct {
		Result struct {
			ID string `json:"id"`
		} `json:"result"`
	}](t, response).Result.ID
	var named any = repo
	if repo == "-" {
		named = nil
	}
	apitest.SeedExec(t, rig.database, "name the repository of the result's commit", `
		update check_results set commit_repo = $1 where id::text = $2
	`, named, id)
}

func (rig closeRig) expect(t *testing.T, want map[string]string) {
	t.Helper()
	read := apitest.ReadResults(t, rig.handler, rig.issue)
	for id, answer := range want {
		if stands := apitest.CheckOf(t, read, id).PassStands; stands.Answer != answer {
			t.Fatalf("before the close %s stands %+v, want %s", id, stands, answer)
		}
	}
}

func (rig closeRig) expectEvery(t *testing.T, answer string) {
	t.Helper()
	for _, check := range apitest.ReadResults(t, rig.handler, rig.issue).Checks {
		if check.PassStands.Answer != answer {
			t.Fatalf("before the close %s stands %+v, want %s", check.BlockID, check.PassStands, answer)
		}
	}
}

func closeUnstoredPredicate(t *testing.T, database *store.Store, repo, sha, issue string) {
	t.Helper()
	if stored, unattributed, err := delivery.HeadStoredAt(t.Context(), database.Pool, repo, sha, issue, delivery.HeadAnswers{}); err != nil || stored || len(unattributed) > 0 {
		t.Fatalf("durable discovery predicate at %s = %t, %+v, %v; want false, none, nil", sha, stored, unattributed, err)
	}
}

func (rig closeRig) eachConfirmation(change func(n int)) {
	rig.aroundEachConfirmation(func(n int) func() {
		change(n)
		return nil
	})
}

func (rig closeRig) aroundEachConfirmation(change func(n int) (after func())) {
	var mu sync.Mutex
	n := 0
	issue := rig.issue
	(*api.ServerCloseConfirmingForTest(rig.served)) = func(_ context.Context, key string) func() {
		if key != issue {
			return nil
		}
		mu.Lock()
		n++
		at := n
		mu.Unlock()
		return change(at)
	}
}

func (rig closeRig) atFirstConfirmation(change func()) {
	rig.eachConfirmation(func(n int) {
		if n == 1 {
			change()
		}
	})
}

func (rig closeRig) beforeEachClose(change func()) {
	issue := rig.issue
	(*api.ServerDepsForTest(rig.served)).Docs = closeCheckBeforeSettlementDocs{API: (*api.ServerDepsForTest(rig.served)).Docs, before: func(key string) {
		if key == issue {
			change()
		}
	}}
}

func closeMergedPull(repo string, number int, title, headRef, head, merge, mergedAt string) string {
	repositoryID, pullID := apitest.TestPullIDs(repo, number)
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":%q,"body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"closed","merged":true,"merged_at":%q,"merge_commit_sha":%q,"updated_at":%q,
		"head":{"ref":%q,"sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, title, repo, number, mergedAt, merge, mergedAt, headRef, head, repositoryID, repo, repositoryID, repo)
}

func closeAnswerAt(sha, body string) func(repo, at string) string {
	return func(_, at string) string {
		if at == sha {
			return body
		}
		return "[]"
	}
}

func closeRouteAnswer(armed *atomic.Bool, sha string, body func() string) apitest.GitHubRoute {
	return apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
		if armed.Load() && r.PathValue("sha") == sha {
			fmt.Fprint(w, body())
			return
		}
		fmt.Fprint(w, `[]`)
	}}
}

var closeCommitList = apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
	fmt.Fprint(w, `[]`)
}}

func closeHolds(t *testing.T, database *store.Store, repo, commit, merge string, holds bool) {
	t.Helper()
	apitest.SeedExec(t, database, "store whether a commit holds a merge", `
		insert into commit_holds (repo, commit_sha, merge_sha, holds, checked_at) values (lower($1), $2, $3, $4, now())
	`, repo, commit, merge, holds)
}

func closeCreditedHead(t *testing.T, database *store.Store) string {
	t.Helper()
	var credited string
	if err := database.Pool.QueryRow(t.Context(), `
		select coalesce(issue_key, '') from pull_request_heads where repo = $1 and number = 91
	`, apitest.CloseCheckRepo).Scan(&credited); err != nil {
		t.Fatal(err)
	}
	return credited
}

func closeRequiredHeadsCase(name string, storeFails, heldClaim, namesMoved bool, want map[closePath]closeWant) closeCase {
	return closeCase{name: name, want: want, build: func(t *testing.T, _ closePath) closeRig {
		const oldPass = "abababababababababababababababababababab"
		rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
		rig.open(t, "An unstored answer moves a required head", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		other := apitest.CreateOutcomeIssue(t, rig.handler, "CLOSE", "Another issue the answer credits")
		merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 91, apitest.HeadCommit, "open", rig.issue)
		apitest.SeedExec(t, rig.database, "allow the fetched pull request answer to overlay the stored head", `
			update pull_request_heads set event_at = null where repo = $1 and number = 91
		`, apitest.CloseCheckRepo)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", apitest.HeadCommit)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", oldPass)
		fake.Answers(func(repo, sha string) string {
			if !namesMoved || sha != oldPass {
				return "[]"
			}
			return apitest.OpenPullAt(91, other)(repo, apitest.HeadCommit)
		})
		testserver.ForgetCommitPullReads(t, rig.served)
		if storeFails {
			apitest.RefuseHeadWrites(t, rig.database, 91)
		}
		if heldClaim {
			rig.finish = closeCheckHoldDiscovery(t, rig.served, rig.issue, apitest.CloseCheckRepo, oldPass)
		}
		wantRead := model.PassStandsYes
		if !namesMoved {
			wantRead = "no"
		}
		rig.expect(t, map[string]string{"k1": wantRead})
		closeUnstoredPredicate(t, rig.database, apitest.CloseCheckRepo, oldPass, rig.issue)
		if !heldClaim {
			testserver.ForgetCommitPullReads(t, rig.served)
		}
		if storeFails || heldClaim || !namesMoved {
			rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
				if got := closeCreditedHead(t, rig.database); got != rig.issue {
					t.Errorf("storage credits pull request 91 to %q, want %s", got, rig.issue)
				}
			}
		}
		return rig
	}}
}

func closeBranchFromAnswerRig(t *testing.T, _ closePath) closeRig {
	const (
		discovery = "9191919191919191919191919191919191919191"
		fetched   = "9292929292929292929292929292929292929292"
		passed    = "9393939393939393939393939393939393939393"
	)
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
	rig.open(t, "An unstored merge supplies branch membership",
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="after_merge"`))
	other := apitest.CreateOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the discovered merge")
	merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, merged, rig.issue, "main", merged)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", discovery)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", passed)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", passed, false)
	closeHolds(t, rig.database, apitest.CloseCheckRepo, passed, merged, true)
	pull := apitest.AfterMergePull(other, 91, fetched, "legion/other", "main", passed, "2026-11-21T12:00:00Z")
	repositoryID, _ := apitest.TestPullIDs(apitest.CloseCheckRepo, 91)
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"id": repositoryID, "full_name": apitest.CloseCheckRepo}}
	body, err := json.Marshal([]map[string]any{pull})
	if err != nil {
		t.Fatal(err)
	}
	fake.Answers(closeAnswerAt(discovery, string(body)))
	apitest.RefuseHeadWrites(t, rig.database, 91)
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	closeUnstoredPredicate(t, rig.database, apitest.CloseCheckRepo, discovery, rig.issue)
	if got := apitest.CountRows(t, rig.database, `select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and not on_branch`, apitest.CloseCheckRepo, passed); got != 1 {
		t.Fatalf("durable branch membership of %s holds %d negative rows, want one", passed, got)
	}
	if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, apitest.CloseCheckRepo); got != 0 {
		t.Fatalf("the ordinary read stored %d discovered merges, want none", got)
	}
	testserver.ForgetCommitPullReads(t, rig.served)
	return rig
}

type closeHeadMove struct {
	armed         atomic.Bool
	fired         atomic.Int32
	first, second string
	before, after func(string)
}

type closeHeadMoveKey struct{}

func (m *closeHeadMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !m.armed.Load() {
		return ctx
	}
	var sha string
	for _, arg := range data.Args {
		switch value := arg.(type) {
		case string:
			if value == m.first || value == m.second {
				sha = value
			}
		case []string:
			for _, commit := range value {
				if commit == m.first || commit == m.second {
					sha = commit
					break
				}
			}
		}
		if sha != "" {
			break
		}
	}
	if sha == "" || !m.armed.CompareAndSwap(true, false) {
		return ctx
	}
	m.fired.Add(1)
	m.before(sha)
	return context.WithValue(ctx, closeHeadMoveKey{}, sha)
}

func (m *closeHeadMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if sha, held := ctx.Value(closeHeadMoveKey{}).(string); held && data.Err == nil {
		m.after(sha)
	}
}

func closeOneSnapshotRig(t *testing.T, _ closePath) closeRig {
	const (
		first  = "9494949494949494949494949494949494949494"
		second = "9595959595959595959595959595959595959595"
	)
	database := storetest.Open(t)
	moving := &closeHeadMove{first: first, second: second}
	options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind())
	options.Store, options.Tracer = database, moving
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "An unresolved head moves between excluded commits", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", first)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", second)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	testserver.ForgetCommitPullReads(t, rig.served)
	move := func(sha string) {
		apitest.SeedExec(t, rig.database, "move the unresolved head", `
			update pull_request_heads set head_sha = $1 where repo = $2 and number = 91
		`, sha, apitest.CloseCheckRepo)
	}
	moving.before = func(sha string) {
		if sha == first {
			move(second)
		} else {
			move(first)
		}
	}
	moving.after = move
	var armings atomic.Int32
	rig.aroundEachConfirmation(func(int) func() {
		armings.Add(1)
		apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 91, first, "open", "")
		apitest.SeedExec(t, rig.database, "leave the concurrent head unresolved", `
			update pull_request_heads set attribution_complete = false, event_at = null where repo = $1 and number = 91
		`, apitest.CloseCheckRepo)
		moving.armed.Store(true)
		return func() {
			moving.armed.Store(false)
			if got := apitest.CountRows(t, rig.database, `
				select count(*) from pull_request_heads
				where repo = $1 and number = 91 and head_sha in ($2, $3)
					and state = 'open' and not attribution_complete and issue_key is null
			`, apitest.CloseCheckRepo, first, second); got != 1 {
				t.Errorf("concurrent unresolved heads = %d, want one at one of the excluded commits", got)
			}
			apitest.SeedExec(t, rig.database, "the concurrent head is gone before the next attempt reads", `
				delete from pull_request_heads where repo = $1 and number = 91
			`, apitest.CloseCheckRepo)
		}
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if fired, armed := moving.fired.Load(), armings.Load(); path != closeByDryRun && (armed == 0 || fired != armed) {
			t.Errorf("the move hook fired in %d of the %s's %d confirmations, want each: a statement of each confirmation reads the excluded commits", fired, path, armed)
		}
	}
	return rig
}

func closeRefreshedLandingRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1"
		landingHead = "a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2"
		passed      = "a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3"
		refreshed   = "a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4"
		unrelated   = "a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5"
	)
	github := &apitest.AfterMergeGitHub{Pulls: map[int]map[string]any{}, PullStatus: map[int]int{}, PullReads: map[int]int{}}
	var database *store.Store
	var inserted atomic.Bool
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true},
		closeBehind([2]string{"main", passed}, [2]string{"main", refreshed}, [2]string{landingHead, side}),
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("number") == "7" && inserted.CompareAndSwap(false, true) {
				if _, err := database.Pool.Exec(r.Context(), `
					insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state,
						merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
					values ($1, 6, $2, $3, 'main', 'merged', $4, '2026-11-21T12:00:00Z', $5, now(), now())
				`, apitest.CloseCheckRepo, landingHead, integration, refreshed, delivery.AttributionRuleVersion); err != nil {
					t.Errorf("store the newer landing during the later check's refresh: %v", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
			github.Pull(w, r)
		}},
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}})
	database = rig.database
	rig.open(t, "A later check refreshes an earlier check's selected landing",
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
	apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
	apitest.WriteKnownBranchLanding(t, rig.database, 7, integration, "main", unrelated, unrelated)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", refreshed)
	github.SetPull(7, apitest.AfterMergePull("", 7, unrelated, integration, "main", unrelated, "2026-11-19T12:00:00Z"), 0)
	apitest.SeedExec(t, rig.database, "only the later check orders the unrelated landing's unread time", `
		update pull_request_heads set merged_at = null, attribution_rule = 0, event_at = null where repo = $1 and number = 7
	`, apitest.CloseCheckRepo)
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if !inserted.Load() || github.PullReadsOf(7) == 0 {
			t.Errorf("the later check did not refresh and discover the newer landing: inserted=%t, refreshes=%d", inserted.Load(), github.PullReadsOf(7))
		}
		fresh := apitest.ReadResults(t, rig.handler, rig.issue)
		if stands := apitest.CheckOf(t, fresh, "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh first check stands %+v, want no at the refreshed landing", stands)
		}
		if stands := apitest.CheckOf(t, fresh, "k2").PassStands; stands.Answer != model.PassStandsYes {
			t.Errorf("fresh later check stands %+v, want yes at the refreshed landing", stands)
		}
	}
	return rig
}

func closeLinkedNewerMerge(t *testing.T, oldMerge, newMerge string, routes ...apitest.GitHubRoute) closeRig {
	t.Helper()
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true},
		closeBehind([2]string{"main", oldMerge}, [2]string{"main", newMerge}), routes...)
	rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "A closing write adds a newer read-via merge").Key
	apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k9", apitest.CiCheckOrdinary+` when="after_merge" ci_repo="`+closeTools+`"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, oldMerge, "", "main", oldMerge)
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 71, newMerge, "", "main", newMerge)
	apitest.SeedExec(t, rig.database, "the unlinked merge is newer and read through the issue's repository", `
		update pull_request_heads set read_via = $1, merged_at = merged_at + interval '1 hour' where repo = $2 and number = 71
	`, apitest.CloseCheckRepo, closeTools)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.fields = map[string]any{"external_links": []map[string]string{
		{"url": "https://github.com/acme/tools/pull/70"}, {"url": "https://github.com/acme/tools/pull/71"},
	}}
	return rig
}

func closeNoNewLink(rig closeRig, url string) func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
	return func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := apitest.CountRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, rig.issue, url); got != 0 {
			t.Errorf("the refused close stored %d copies of %s, want none", got, url)
		}
	}
}

func closeOwnPatchLinkRig(t *testing.T, _ closePath) closeRig {
	const (
		newURL     = "https://github.com/acme/tools/pull/71"
		unknownURL = "https://github.com/acme/nobody/pull/9"
	)
	rig := closeLinkedNewerMerge(t, "b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1", "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2")
	noLink := closeNoNewLink(rig, newURL)
	rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
		noLink(t, path, answer)
		if path == closeByPatch {
			refused := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/issues/"+rig.issue, map[string]any{
				"status": "done", "external_links": []map[string]string{{"url": "https://github.com/acme/tools/pull/70"}, {"url": newURL}, {"url": unknownURL}},
			}, "alice")
			if said := apitest.DecodeBody[apitest.RefusalAnswer](t, refused).Error; refused.Code != http.StatusConflict ||
				!strings.Contains(said, "the same write that saves "+newURL+" and "+unknownURL+": with it") {
				t.Errorf("a close that also adds a link to an unknown pull request: %d %s, want 409 that names the two links it adds", refused.Code, refused.Body)
			}
		}
		apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", newURL)
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after saving the link stands %+v, want no", stands)
		}
	}
	return rig
}

func closeSameLinksRig(newUnread bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			oldMerge = "b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3"
			newMerge = "b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4"
			oldURL   = "https://github.com/acme/tools/pull/70"
			newURL   = "https://github.com/acme/tools/pull/71"
		)
		github := &apitest.AfterMergeGitHub{Pulls: map[int]map[string]any{}, PullStatus: map[int]int{}, PullReads: map[int]int{}}
		rig := closeLinkedNewerMerge(t, oldMerge, newMerge,
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: github.Pull},
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			}})
		pull := apitest.AfterMergePull("", 70, oldMerge, "legion/work", "main", oldMerge, "2026-11-20T12:00:00Z")
		pull["html_url"] = oldURL
		pull["head"] = map[string]any{"ref": "legion/work", "sha": oldMerge, "repo": map[string]any{"full_name": closeTools}}
		pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeTools}}
		github.SetPull(70, pull, 0)
		apitest.SeedExec(t, rig.database, "pull request 70's merge commit is unread in storage", `
			update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 70
		`, closeTools)
		if newUnread {
			newer := apitest.AfterMergePull("", 71, newMerge, "legion/next", "main", newMerge, "2026-11-20T13:00:00Z")
			newer["html_url"] = newURL
			newer["head"] = map[string]any{"ref": "legion/next", "sha": newMerge, "repo": map[string]any{"full_name": closeTools}}
			newer["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeTools}}
			github.SetPull(71, newer, 0)
			apitest.SeedExec(t, rig.database, "the newly linked pull request's merge commit is unread in storage", `
				update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 71
			`, closeTools)
		}
		before, beforeNewer := github.PullReadsOf(70), github.PullReadsOf(71)
		noLink := closeNoNewLink(rig, newURL)
		rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
			if path == closeByStatusChange {
				return
			}
			noLink(t, path, answer)
			if github.PullReadsOf(70) == before {
				t.Errorf("the request read %s#70 from GitHub no time; the fixture does not reach the unread merge", closeTools)
			}
			wantNewer := 0
			if newUnread && path == closeByPatch {
				wantNewer = 1
				apitest.CloseCheckRefusal(t, rig.close(t, path), closeMoved.status, closeMoved.code, closeMoved.names...)
			}
			if got := github.PullReadsOf(71) - beforeNewer; got != wantNewer {
				t.Errorf("the request read %s#71 from GitHub %d times, want %d", closeTools, got, wantNewer)
			}
			held := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 70 and merge_commit_sha = $2`, closeTools, oldMerge)
			if path == closeByDryRun && held != 0 {
				t.Errorf("the dry run stored %s#70's merge commit in %d rows, want nothing stored", closeTools, held)
			}
			if path == closeByPatch && held != 1 {
				t.Errorf("the close stored the merge commit it read in %d rows, want 1", held)
			}
		}
		return rig
	}
}

func closeNewLinkLookupFailsRig(t *testing.T, _ closePath) closeRig {
	const (
		oldMerge = "b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6"
		newMerge = "b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7b7"
		newURL   = "https://github.com/acme/tools/pull/71"
	)
	github := &apitest.AfterMergeGitHub{Pulls: map[int]map[string]any{}, PullStatus: map[int]int{}, PullReads: map[int]int{}}
	rig := closeLinkedNewerMerge(t, oldMerge, newMerge,
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: github.Pull}, closeCommitList)
	closeHolds(t, rig.database, closeTools, newMerge, oldMerge, true)
	rig.record(t, "k9", "pass", newMerge, closeTools)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != model.PassStandsYes || stands.Commit != newMerge {
		t.Fatalf("before the close k9 stands %+v, want yes at %s", stands, newMerge)
	}
	pull := apitest.AfterMergePull("", 71, newMerge, "legion/next", "main", newMerge, "2026-11-20T13:00:00Z")
	pull["html_url"] = newURL
	pull["head"] = map[string]any{"ref": "legion/next", "sha": newMerge, "repo": map[string]any{"full_name": closeTools}}
	pull["base"] = map[string]any{"ref": "main", "repo": map[string]any{"full_name": closeTools}}
	github.SetPull(71, pull, http.StatusBadGateway)
	apitest.SeedExec(t, rig.database, "the newly linked pull request's merge commit is unread in storage", `
		update pull_request_heads set merge_commit_sha = default where repo = $1 and number = 71
	`, closeTools)
	noLink := closeNoNewLink(rig, newURL)
	rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
		if path != closeByPatch {
			return
		}
		noLink(t, path, answer)
		if github.PullReadsOf(71) == 0 {
			t.Errorf("the request read %s#71 from GitHub no time; the fixture does not reach the failed lookup", closeTools)
		}
		github.Mu.Lock()
		delete(github.PullStatus, 71)
		github.Mu.Unlock()
		apitest.RequireTaken(t, "the retry once GitHub answers", rig.close(t, path), http.StatusOK)
	}
	return rig
}

func closeHeldOtherIssueRig(scoped bool, verdict string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo, closeTools)
		attributes, answer := apitest.CiCheckOrdinary, model.PassStandsNo
		if scoped {
			attributes += ` ci_repo="` + apitest.CloseCheckRepo + `"`
		}
		if verdict == "pass" {
			answer = model.PassStandsYes
		}
		rig.open(t, "An unused repository's discovery changes no check", apitest.CiCheckBlock("k1", attributes))
		other := testserver.IssueInRepository(t, rig.handler, "TOOLS", closeTools, "Another issue owns the unrelated pull request").Key
		merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", verdict, merged)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", apitest.HeadCommit)
		apitest.SeedExec(t, rig.database, "the old result belongs to the other repository", `
			update check_results set commit_repo = $1 where commit_sha = $2
		`, closeTools, apitest.HeadCommit)
		apitest.CloseCheckDocument(t, rig.handler, other, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		testserver.CloseCheckResult(t, rig.handler, other, "k1", "pass", apitest.HeadCommit)
		fake.Answers(func(repo, sha string) string {
			if repo == closeTools && sha == apitest.HeadCommit {
				return apitest.OpenPullAt(91, other)(repo, sha)
			}
			return "[]"
		})
		testserver.ForgetCommitPullReads(t, rig.served)
		rig.finish = closeCheckHoldDiscovery(t, rig.served, other, closeTools, apitest.HeadCommit)
		closeUnstoredPredicate(t, rig.database, closeTools, apitest.HeadCommit, rig.issue)
		if check := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k1"); check.PassStands.Answer != answer ||
			len(check.PassStands.Subjects) != 1 || check.PassStands.Subjects[0].Basis.Commit != merged {
			t.Fatalf("the check consumed the unrelated head: %+v", check)
		}
		if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeTools); got != 0 {
			t.Fatalf("held discovery stored %d unrelated heads, want none", got)
		}
		return rig
	}
}

func closeSpelledLandingRig(t *testing.T, _ closePath) closeRig {
	const (
		spelled     = "Acme/Tools"
		integration = "integration/work"
		current     = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
		side        = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		landingHead = "c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4"
		passed      = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
		unrelated   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true, spelled: true},
		closeBehind([2]string{"main", passed}, [2]string{landingHead, side}))
	rig.open(t, "A carried repository spelling survives a linked landing recheck",
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="after_merge"`))
	merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, merged, rig.issue, "main", merged)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
	apitest.WriteHead(t, rig.database, spelled, 70, current, "open", "")
	apitest.WriteKnownMergeOnBase(t, rig.database, spelled, 71, side, "", integration, side)
	apitest.WriteKnownMergeOnBase(t, rig.database, spelled, 5, landingHead, "", "main", passed)
	apitest.SeedExec(t, rig.database, "the linked merge landed from the integration branch", `
		update pull_request_heads set head_ref = $1 where repo = $2 and number = 5
	`, integration, spelled)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", current)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", passed)
	apitest.SeedExec(t, rig.database, "the stored results preserve the repository spelling that a carry reads", `
		update check_results set commit_repo = $1 where commit_sha in ($2, $3)
	`, spelled, current, passed)
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	var landings atomic.Int32
	rig.eachConfirmation(func(n int) {
		landings.Add(1)
		apitest.WriteKnownMergeOnBase(t, rig.database, spelled, 100+n, unrelated, "", "main", unrelated)
		apitest.SeedExec(t, rig.database, "an unrelated landing changes no selected merge", `
			update pull_request_heads set head_ref = $1, merged_at = merged_at + interval '1 hour' where repo = $2 and number = $3
		`, integration, spelled, 100+n)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if landings.Load() == 0 && path != closeByDryRun {
			t.Error("the close did not reach the unrelated landing")
		}
		fresh := apitest.ReadResults(t, rig.handler, rig.issue)
		for _, id := range []string{"k1", "k2"} {
			if stands := apitest.CheckOf(t, fresh, id).PassStands; stands.Answer != model.PassStandsYes {
				t.Errorf("comparison after the unrelated landing of %s stands %+v, want yes", id, stands)
			}
		}
	}
	return rig
}

const closeParentHead = "e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6e6"

type closeParityRig struct {
	closeRig
	armed      *atomic.Bool
	asked      *atomic.Int32
	discovered string
}

func closeParity(t *testing.T, answer func(issue string) string, repos map[string]bool, compare func(base, head string) (int, string), routes ...apitest.GitHubRoute) closeParityRig {
	t.Helper()
	const discovered = "e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5"
	var armed atomic.Bool
	var asked atomic.Int32
	var issue string
	rig := closeCompareRig(t, repos, compare, append([]apitest.GitHubRoute{
		{Pattern: "GET /repos/" + apitest.CloseCheckRepo, Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprintf(w, `{"id":%d,"full_name":%q,"default_branch":"main","fork":true,"parent":{"full_name":%q}}`,
				apitest.TestRepositoryIDOf(apitest.CloseCheckRepo), apitest.CloseCheckRepo, apitest.ParityParentRepo)
		}},
		{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/pulls", Handler: func(w http.ResponseWriter, r *http.Request) {
			if r.PathValue("owner")+"/"+r.PathValue("repo") != apitest.CloseCheckRepo || r.PathValue("sha") != discovered {
				fmt.Fprint(w, `[]`)
				return
			}
			asked.Add(1)
			if !armed.Load() {
				fmt.Fprint(w, `[]`)
				return
			}
			fmt.Fprint(w, answer(issue))
		}},
		{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
	}, routes...)...)
	rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "A result placed through a fork parent's pull request").Key
	issue = rig.issue
	return closeParityRig{closeRig: rig, armed: &armed, asked: &asked, discovered: discovered}
}

func (p closeParityRig) arm(t *testing.T, storeFails bool, want map[string]string) closeRig {
	t.Helper()
	p.armed.Store(true)
	p.finish = closeCheckArmOverlay(t, p.database, p.served, storeFails, p.issue, apitest.CloseCheckRepo, p.discovered, 91)
	if want == nil {
		return p.closeRig
	}
	p.expect(t, want)
	if got := apitest.CountRows(t, p.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, apitest.ParityParentRepo); got != 0 {
		t.Fatalf("storage holds %d rows of %s#91, want none", got, apitest.ParityParentRepo)
	}
	if storeFails {
		testserver.ForgetCommitPullReads(t, p.served)
	}
	return p.closeRig
}

func closeParentTrigger() string {
	return "\n" + apitest.CiCheckBlock("k3", apitest.CiCheckOrdinary+` ci_repo="`+apitest.CloseCheckRepo+`" branches="feat/a"`)
}

func (p closeParityRig) recordParentTrigger(t *testing.T, ownHead string) {
	t.Helper()
	apitest.SeedExec(t, p.database, "the merged pull request is on the trigger's branch", `
		update pull_request_heads set head_ref = 'feat/a' where repo = $1 and number = 12
	`, apitest.CloseCheckRepo)
	for _, commit := range []string{p.discovered, ownHead} {
		p.record(t, "k3", "pass", commit, "-")
	}
}

func closePlacedThroughParent(t *testing.T, when string) closeParityRig {
	t.Helper()
	const (
		ownHead     = "e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1"
		ownMerge    = "e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2"
		linkedHead  = "e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3"
		linkedMerge = "e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4"
	)
	p := closeParity(t, func(issue string) string { return apitest.ParityParentPull(91, closeParentHead, issue) },
		map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
	apitest.CloseCheckDocument(t, p.handler, p.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="`+when+`"`)+closeParentTrigger())
	apitest.WriteKnownMergeOnBase(t, p.database, apitest.CloseCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	apitest.WriteKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	apitest.LinkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "pass", ownMerge, apitest.ParityParentRepo)
	p.recordParentTrigger(t, ownHead)
	if stands := apitest.CheckOf(t, apitest.ReadResults(t, p.handler, p.issue), "k2").PassStands; stands.Answer == model.PassStandsYes {
		t.Fatalf("from stored rows alone k2 stands %+v, want it placed in %s and not passing", stands, apitest.ParityParentRepo)
	}
	return p
}

func closeStoredPlacementCases() []closeCase {
	var cases []closeCase
	for _, when := range []string{core.CheckWhenAfterMergeForTest, core.CheckWhenDefaultBranchForTest} {
		for _, mode := range closeCheckOverlays {
			cases = append(cases, closeCase{
				name: when + "/" + strings.ReplaceAll(mode.name, " ", "_"),
				want: byPath(closeChanged, closeChanged, closeTaken),
				build: func(t *testing.T, _ closePath) closeRig {
					p := closePlacedThroughParent(t, when)
					return p.arm(t, mode.storeFails, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
				},
			})
		}
		cases = append(cases, closeCase{
			name: when + "/stored",
			want: onEveryPath(closeTaken),
			build: func(t *testing.T, _ closePath) closeRig {
				p := closePlacedThroughParent(t, when)
				p.armed.Store(true)
				testserver.ForgetCommitPullReads(t, p.served)
				p.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
				if got := apitest.CountRows(t, p.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, apitest.ParityParentRepo); got != 1 {
					t.Fatalf("storage holds %d rows of %s#91, want the read to have stored it", got, apitest.ParityParentRepo)
				}
				return p.closeRig
			},
		})
	}
	return cases
}

func closeRemoveOnlyMergeRig(t *testing.T, _ closePath) closeRig {
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Unlink the only merged pull request and close", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WritePullRequestHeads(t, rig.database, apitest.PullRequestHead{Repo: closeGadgets, Number: 5, State: "merged", MergedAt: &apitest.MergedHeadsAt})
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/gadgets/pull/5")
	head := fmt.Sprintf("%040d", 5)
	rig.record(t, "k1", "pass", head, closeGadgets)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	rig.fields = map[string]any{"external_links": []map[string]string{}}
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		want := int64(1)
		if path == closeByPatch {
			want = 0
		}
		if got := apitest.CountRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1`, rig.issue); got != want {
			t.Errorf("the issue keeps %d links after the %s, want %d", got, path, want)
		}
	}
	return rig
}

type closeLocalHeadShape struct {
	name  string
	repos []string
	arm   func(t *testing.T, rig closeRig, fake *apitest.CommitPullsFake) (leader, repo string, number int)
}

const (
	closeOlder      = "f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1"
	closeMergedHead = "f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2"
	closeMerge      = "f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3"
)

func closeLocalHeadShapes() []closeLocalHeadShape {
	const (
		openHead    = "f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4f4"
		movedHead   = "f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5f5"
		toolsHead   = "f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6f6"
		toolsMerge  = "f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7f7"
		gadgetsHead = "f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8f8"
	)
	return []closeLocalHeadShape{
		{
			name: "branch_filtered_head", repos: []string{apitest.CloseCheckRepo},
			arm: func(t *testing.T, rig closeRig, fake *apitest.CommitPullsFake) (string, string, int) {
				apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` branches="feat/a"`))
				apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
				apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 12, openHead, "open", rig.issue)
				apitest.SeedExec(t, rig.database, "the merged pull request is on the check's branch", `
					update pull_request_heads set head_ref = 'feat/a' where repo = $1 and number = 10
				`, apitest.CloseCheckRepo)
				apitest.SeedExec(t, rig.database, "the read may lay its answer on the open pull request outside the check's branch", `
					update pull_request_heads set event_at = null where repo = $1 and number = 12
				`, apitest.CloseCheckRepo)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				issue := rig.issue
				fake.Answers(func(repo, sha string) string {
					if repo != apitest.CloseCheckRepo || sha != closeOlder {
						return "[]"
					}
					return apitest.OpenPullAt(12, issue)(repo, movedHead)
				})
				return rig.issue, apitest.CloseCheckRepo, 12
			},
		},
		{
			name: "older_attribution_rule", repos: []string{apitest.CloseCheckRepo},
			arm: func(t *testing.T, rig closeRig, fake *apitest.CommitPullsFake) (string, string, int) {
				apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
				apitest.SeedExec(t, rig.database, "an older rule judged the merged pull request, and the read may lay its answer on it", `
					update pull_request_heads set attribution_rule = 0, event_at = null where repo = $1 and number = 10
				`, apitest.CloseCheckRepo)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				fake.Answers(closeAnswerAt(closeOlder, closeMergedPull(apitest.CloseCheckRepo, 10, rig.issue+" the work", "legion/work",
					closeMergedHead, closeMerge, "2026-11-20T12:00:00Z")))
				return rig.issue, apitest.CloseCheckRepo, 10
			},
		},
		{
			name: "another_linked_merge", repos: []string{apitest.CloseCheckRepo, closeTools, closeGadgets},
			arm: func(t *testing.T, rig closeRig, fake *apitest.CommitPullsFake) (string, string, int) {
				other := testserver.IssueInRepository(t, rig.handler, "GADGETS", closeGadgets, "Another issue owns the linked pull request").Key
				apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+apitest.CloseCheckRepo+`"`)+"\n"+
					apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+closeTools+`"`))
				own := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
				apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
				apitest.WriteHead(t, rig.database, closeGadgets, 5, gadgetsHead, "open", other)
				apitest.SeedExec(t, rig.database, "the read may lay its answer on the linked open pull request", `
					update pull_request_heads set event_at = null where repo = $1 and number = 5
				`, closeGadgets)
				apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", toolsMerge, true)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", own)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", toolsMerge)
				apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/gadgets/pull/5")
				apitest.SeedExec(t, rig.database, "k1's older result is of the linked open pull request's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, closeGadgets, closeOlder)
				apitest.SeedExec(t, rig.database, "k2's pass is of the linked merge's repository", `
					update check_results set commit_repo = $1 where commit_sha = $2
				`, closeTools, toolsMerge)
				apitest.CloseCheckDocument(t, rig.handler, other, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
				testserver.CloseCheckResult(t, rig.handler, other, "k1", "fail", closeOlder)
				fake.Answers(func(repo, sha string) string {
					if repo != closeGadgets || sha != closeOlder {
						return "[]"
					}
					return closeMergedPull(repo, 5, other+" the work", "legion/x", closeOlder, closeMerge, "2026-11-21T12:00:00Z")
				})
				return other, closeGadgets, 5
			},
		},
	}
}

func closeRequestLocalHeadCases() []closeCase {
	var cases []closeCase
	for _, shape := range closeLocalHeadShapes() {
		for _, mode := range closeCheckOverlays {
			cases = append(cases, closeCase{
				name: shape.name + "/" + strings.ReplaceAll(mode.name, " ", "_"),
				want: onEveryPath(closeTaken.atOnce()),
				build: func(t *testing.T, _ closePath) closeRig {
					rig, fake := closeDiscoveryRig(t, shape.repos...)
					rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "A request-local head fact that no passing check uses").Key
					leader, repo, number := shape.arm(t, rig, fake)
					rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, mode.storeFails, leader, repo, closeOlder, number)
					if mode.storeFails && leader != rig.issue {
						asked := fake.Asks(repo)
						apitest.ReadResults(t, rig.handler, leader)
						if fake.Asks(repo) == asked {
							t.Fatalf("the read of %s asked GitHub nothing about %s at %s, want it to reach the discovery whose store fails", leader, repo, closeOlder)
						}
					}
					rig.expectEvery(t, model.PassStandsYes)
					closeUnstoredPredicate(t, rig.database, repo, closeOlder, rig.issue)
					if mode.storeFails {
						testserver.ForgetCommitPullReads(t, rig.served)
					}
					if leader != rig.issue {
						before := fake.Asks(repo)
						rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
							if got := fake.Asks(repo) - before; got != 1 {
								t.Errorf("the %s asked GitHub %d times which pull requests hold commits of %s, want once: its read asks for %s, and no check of %s rests on it", path, got, repo, closeOlder, rig.issue)
							}
							if !mode.storeFails {
								if held := (*api.ServerCommitPullsForTest(rig.served)).Held(repo, closeOlder, api.ServerResultsNowForTest(rig.served)); held != delivery.CommitPullInFlight {
									t.Errorf("the discovery claim of %s = %s, want in flight", leader, held)
								}
							}
							closeUnstoredPredicate(t, rig.database, repo, closeOlder, rig.issue)
							if got := apitest.CountRows(t, rig.database, `
								select count(*) from pull_request_heads where repo = $1 and number = $2 and state = 'open'
							`, repo, number); got != 1 {
								t.Errorf("storage holds %d open rows of %s#%d, want the discovery the close ignores to leave it open", got, repo, number)
							}
						}
					}
					return rig
				},
			})
		}
	}
	return cases
}

func closeUnusedLinkedBasisRig(t *testing.T, _ closePath) closeRig {
	const (
		integration = "integration/work"
		side        = "8181818181818181818181818181818181818181"
		landingHead = "8282828282828282828282828282828282828282"
		otherHead   = "8383838383838383838383838383838383838383"
		passed      = "8484848484848484848484848484848484848484"
		otherMerge  = "8686868686868686868686868686868686868686"
		linkedMerge = "8787878787878787878787878787878787878787"
		linkedURL   = "https://github.com/acme/tools/pull/71"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true},
		closeBehind([2]string{"main", passed}, [2]string{landingHead, side}))
	rig.open(t, "A proposed link adds a linked basis no result rests on", apitest.CiCheckBlock("k9", `when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
	apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
	apitest.WriteKnownBranchLanding(t, rig.database, 6, integration, "main", otherHead, otherMerge)
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 71, linkedMerge, "", "main", linkedMerge)
	apitest.SeedExec(t, rig.database, "the linked merge is read through the issue's repository, so it adds no head", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 71
	`, apitest.CloseCheckRepo, closeTools)
	branchRows := func() int64 {
		return apitest.CountRows(t, rig.database, `
			select count(*) from branch_commits where repo = lower($1) and branch = 'main' and sha = $2
		`, apitest.CloseCheckRepo, passed)
	}
	if got := branchRows(); got != 0 {
		t.Fatalf("storage holds %d answers of whether %s is on main before the request, want none", got, passed)
	}
	rig.fields = map[string]any{"external_links": []map[string]string{{"url": linkedURL}}}
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByPatch {
			if got := apitest.CountRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1 and url = $2`, rig.issue, linkedURL); got != 1 {
				t.Errorf("the close stored %d copies of %s, want one", got, linkedURL)
			}
			return
		}
		if path != closeByDryRun {
			return
		}
		if got := branchRows(); got != 0 {
			t.Errorf("the dry run stored %d answers of whether %s is on main, want the read to hold it in memory", got, passed)
		}
	}
	return rig
}

func closeSoleMergeTimeRig(t *testing.T, _ closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
	rig.open(t, "A held answer carries the merge time of the only merged pull request", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, closeMergedHead, rig.issue, "main", closeMerge)
	apitest.SeedExec(t, rig.database, "storage holds no time of the only merge, and the read may lay its answer on it", `
		update pull_request_heads set merged_at = null, event_at = null where repo = $1 and number = 10
	`, apitest.CloseCheckRepo)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", closeMergedHead)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
	fake.Answers(closeAnswerAt(closeOlder, closeMergedPull(apitest.CloseCheckRepo, 10, rig.issue+" the work", "legion/work",
		closeMergedHead, closeMerge, "2026-11-20T12:00:00Z")))
	rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, false, rig.issue, apitest.CloseCheckRepo, closeOlder, 10)
	rig.expectEvery(t, model.PassStandsYes)
	return rig
}

func closeParentPlacedFailRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead     = "d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1"
		ownMerge    = "d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2"
		linkedHead  = "d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3"
		linkedMerge = "d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4"
	)
	p := closeParity(t, func(issue string) string {
		return strings.Replace(apitest.ParityParentPull(91, closeParentHead, issue), `"state":"open"`, `"state":"closed"`, 1)
	}, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
	apitest.CloseCheckDocument(t, p.handler, p.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="after_merge" ci_repo="`+apitest.CloseCheckRepo+`"`)+closeParentTrigger())
	apitest.WriteKnownMergeOnBase(t, p.database, apitest.CloseCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	apitest.WriteKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	apitest.LinkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	apitest.SeedExec(t, p.database, "the parent's open pull request is stored, credited through the fork", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			attribution_rule, checked_at)
		values ($1, 91, $2, 'legion/fix', 'main', 'open', $3, $4, $5, now())
	`, apitest.ParityParentRepo, closeParentHead, p.issue, apitest.CloseCheckRepo, delivery.AttributionRuleVersion)
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "fail", ownMerge, apitest.ParityParentRepo)
	p.record(t, "k2", "pass", ownMerge, apitest.CloseCheckRepo)
	p.recordParentTrigger(t, ownHead)
	return p.arm(t, false, nil)
}

func closeLinkedBranchTurnsRig(storedHold bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead    = "d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5"
			ownMerge   = "d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6d6"
			toolsHead  = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
			toolsMerge = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
			shared     = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
		)
		answer := closeBehind()
		if !storedHold {
			answer = closeBehind([2]string{shared, toolsMerge})
		}
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, answer)
		rig.open(t, "A linked repository's branch takes a failed commit after the read", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
		apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
		apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
		rig.record(t, "k1", "fail", shared, closeTools)
		rig.record(t, "k1", "pass", shared, apitest.CloseCheckRepo)
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", shared, true)
		closeHolds(t, rig.database, apitest.CloseCheckRepo, shared, ownMerge, true)
		apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", shared, false)
		if storedHold {
			closeHolds(t, rig.database, closeTools, shared, toolsMerge, true)
		}
		rig.atFirstConfirmation(func() { apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", shared, true) })
		return rig
	}
}

func closeScopedRoutingRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead     = "da1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		ownMerge    = "da2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
		linkedHead  = "da3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
		linkedMerge = "da4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
		failed      = "da5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
	)
	p := closeParity(t, func(issue string) string { return apitest.ParityParentPull(91, closeParentHead, issue) },
		map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", linkedMerge}))
	apitest.CloseCheckDocument(t, p.handler, p.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
		apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+closeTools+`"`))
	apitest.WriteKnownMergeOnBase(t, p.database, apitest.CloseCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
	apitest.WriteKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
	apitest.LinkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
	p.record(t, "k1", "pass", p.discovered, "-")
	p.record(t, "k1", "pass", linkedHead, closeTools)
	p.record(t, "k2", "pass", linkedMerge, closeTools)
	p.record(t, "k1", "fail", failed, apitest.ParityParentRepo)
	p.record(t, "k2", "fail", failed, apitest.ParityParentRepo)
	leader := apitest.CreateOutcomeIssue(t, p.handler, "CLOSE", "Another issue of the fork reads the parent's pull request")
	apitest.CloseCheckDocument(t, p.handler, leader, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.CloseCheckResult(t, p.handler, leader, "k1", "pass", p.discovered)
	p.armed.Store(true)
	p.finish = closeCheckArmOverlay(t, p.database, p.served, false, leader, apitest.CloseCheckRepo, p.discovered, 91)
	closeUnstoredPredicate(t, p.database, apitest.CloseCheckRepo, p.discovered, p.issue)
	p.expect(t, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	before := p.asked.Load()
	rig := p.closeRig
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := p.asked.Load() - before; got != 1 {
			t.Errorf("the %s asked GitHub %d times which pull requests hold %s, want once: its read asks for it, and no check of %s rests on it", path, got, p.discovered, rig.issue)
		}
		if held := (*api.ServerCommitPullsForTest(rig.served)).Held(apitest.CloseCheckRepo, p.discovered, api.ServerResultsNowForTest(rig.served)); held != delivery.CommitPullInFlight {
			t.Errorf("the discovery claim of %s = %s, want in flight", leader, held)
		}
		closeUnstoredPredicate(t, rig.database, apitest.CloseCheckRepo, p.discovered, rig.issue)
		if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, apitest.ParityParentRepo); got != 0 {
			t.Errorf("the held discovery stored %d rows of %s#91, want none", got, apitest.ParityParentRepo)
		}
	}
	return rig
}

func closeRecordDeploy(t *testing.T, database *store.Store, commit string, at time.Time) {
	t.Helper()
	if _, created, err := delivery.RecordDeploy(t.Context(), database.Pool, events.NewBroker(), model.Deploy{
		Repo: apitest.CloseCheckRepo, Program: "worker", Commit: commit, DeployedAt: at,
		Source: "route", RecordedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil || !created {
		t.Fatalf("record a deploy of the worker at %s: %v, created %t", commit, err, created)
	}
}

const closeLiveCheck = apitest.CiCheckOrdinary + ` when="after_merge" subject="production" program="worker"`

func closeLiveParentPlacementRig(storeFails bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead     = "db1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
			ownMerge    = "db2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
			linkedHead  = "db3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
			linkedMerge = "db4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
		)
		p := closeParity(t, func(issue string) string { return apitest.ParityParentPull(91, closeParentHead, issue) },
			map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", ownMerge}))
		apitest.CloseCheckDocument(t, p.handler, p.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
			apitest.CiCheckBlock("k2", closeLiveCheck)+closeParentTrigger())
		apitest.WriteKnownMergeOnBase(t, p.database, apitest.CloseCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		apitest.WriteKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		apitest.LinkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		closeRecordDeploy(t, p.database, ownMerge, time.Now().Add(-time.Hour))
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", ownMerge, apitest.ParityParentRepo)
		p.record(t, "k2", "pass", ownMerge, closeHidden)
		p.recordParentTrigger(t, ownHead)
		return p.arm(t, storeFails, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	}
}

func closeLiveUnseenBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead    = "dc1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		ownMerge   = "dc2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		toolsHead  = "dc3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c"
		toolsMerge = "dc4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c4c"
		deployed   = "dc5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, func(base, head string) (int, string) {
		if base == "main" && head == deployed {
			return http.StatusNotFound, ""
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "A linked result's branch is unseen", apitest.CiCheckBlock("k1", closeLiveCheck))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	closeRecordDeploy(t, rig.database, deployed, time.Now().Add(-time.Hour))
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", deployed, true)
	closeHolds(t, rig.database, apitest.CloseCheckRepo, deployed, ownMerge, true)
	rig.record(t, "k1", "pass", deployed, "-")
	rig.record(t, "k1", "pass", deployed, closeTools)
	return rig
}

type closeRepositoryMove struct {
	armed  atomic.Bool
	move   func()
	back   func()
	stays  bool
	reaped atomic.Bool
}

type closeRepositoryMoveKey struct{}

func (m *closeRepositoryMove) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if !strings.Contains(data.SQL, "issue_repo (own, resolved, too_deep)") || !m.armed.CompareAndSwap(true, false) {
		return ctx
	}
	m.move()
	return context.WithValue(ctx, closeRepositoryMoveKey{}, true)
}

func (m *closeRepositoryMove) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if moved, _ := ctx.Value(closeRepositoryMoveKey{}).(bool); moved && !m.stays {
		m.back()
		m.reaped.Store(true)
	}
}

func closeRepositoryMovesRig(stays bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			parentHead  = "dd1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			parentMerge = "dd2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			passed      = "dd3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
		)
		database := storetest.Open(t)
		moving := &closeRepositoryMove{stays: stays}
		options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true, closeGadgets: true, apitest.ParityParentRepo: true},
			nil, "main", closeBehind())
		options.Store, options.Tracer = database, moving
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "The issue's repository moves while the close reads", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch"`))
		apitest.SeedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
				merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
			values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
		`, apitest.ParityParentRepo, parentHead, rig.issue, apitest.CloseCheckRepo, parentMerge, delivery.AttributionRuleVersion)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
		apitest.SeedExec(t, rig.database, "the pass names no repository", `update check_results set commit_repo = null where commit_sha = $1`, passed)
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", passed, false)
		apitest.WriteBranchAnswer(t, rig.database, closeGadgets, "main", passed, true)
		moving.move = func() {
			apitest.SeedExec(t, rig.database, "move the project's default repository", `update projects set default_repo = $1 where key = 'CLOSE'`, closeGadgets)
		}
		moving.back = func() {
			apitest.SeedExec(t, rig.database, "move the project's default repository back", `update projects set default_repo = $1 where key = 'CLOSE'`, apitest.CloseCheckRepo)
		}
		moving.armed.Store(true)
		return rig
	}
}

func closeHeldLinkProposedRig(t *testing.T, _ closePath) closeRig {
	const (
		ownHead   = "de1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		merge     = "de2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		elsewhere = "de3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
		gadgetHd  = "de4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
		gadgetMrg = "de5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e5e"
		linkedURL = "https://github.com/acme/gadgets/pull/91"
	)
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo, closeGadgets)
	rig.open(t, "A held answer names the pull request the close would link",
		apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch"`)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` ci_repo="`+apitest.CloseCheckRepo+`"`))
	other := testserver.IssueInRepository(t, rig.handler, "GADGETS", closeGadgets, "Another issue owns the linked merge").Key
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, ownHead, rig.issue, "main", merge)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", merge, true)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", ownHead)
	rig.record(t, "k2", "fail", elsewhere, closeGadgets)
	apitest.CloseCheckDocument(t, rig.handler, other, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	testserver.CloseCheckResult(t, rig.handler, other, "k1", "pass", elsewhere)
	fake.Answers(func(repo, sha string) string {
		if repo != closeGadgets || sha != elsewhere {
			return "[]"
		}
		return closeMergedPull(repo, 91, other+" the work", "legion/y", gadgetHd, gadgetMrg, "2026-11-21T12:00:00Z")
	})
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.served, other, closeGadgets, elsewhere)
	closeUnstoredPredicate(t, rig.database, closeGadgets, elsewhere, rig.issue)
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if held := (*api.ServerCommitPullsForTest(rig.served)).Held(closeGadgets, elsewhere, api.ServerResultsNowForTest(rig.served)); held != delivery.CommitPullInFlight {
			t.Errorf("gadgets discovery claim = %s, want in flight", held)
		}
		closeUnstoredPredicate(t, rig.database, closeGadgets, elsewhere, rig.issue)
		if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 91`, closeGadgets); got != 0 {
			t.Errorf("held discovery stored %d linked heads, want none", got)
		}
	}
	rig.fields = map[string]any{"external_links": []map[string]string{{"url": linkedURL}}}
	return rig
}

func closeLinkedHeldRig(t *testing.T, path closePath) closeRig {
	const (
		ownHead    = "e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7"
		ownMerge   = "e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8e8"
		toolsHead  = "e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9e9"
		toolsMerge = "eaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaeaea"
		shared     = "ebebebebebebebebebebebebebebebebebebebeb"
		discovered = "ecececececececececececececececececececec"
	)
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo, closeTools)
	rig.open(t, "A held answer merges a linked pull request in the request alone",
		apitest.CiCheckBlock("k0", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, ownHead, rig.issue, "main", ownMerge)
	apitest.WriteHead(t, rig.database, closeTools, 5, toolsHead, "open", "")
	apitest.SeedExec(t, rig.database, "the read may lay its answer on the linked merge", `
		update pull_request_heads set event_at = null where repo = $1 and number = 5
	`, closeTools)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/5")
	rig.record(t, "k0", "pass", ownHead, apitest.CloseCheckRepo)
	rig.record(t, "k0", "pass", toolsHead, closeTools)
	rig.record(t, "k0", "fail", discovered, closeTools)
	rig.record(t, "k1", "pass", shared, closeTools)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", shared, true)
	closeHolds(t, rig.database, apitest.CloseCheckRepo, shared, ownMerge, true)
	apitest.WriteBranchAnswer(t, rig.database, closeTools, "main", shared, true)
	closeHolds(t, rig.database, closeTools, shared, toolsMerge, true)
	fake.Answers(closeAnswerAt(discovered, closeMergedPull(closeTools, 5, "Tools work", "legion/tools", toolsHead, toolsMerge, "2026-11-22T12:00:00Z")))
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.served, rig.issue, closeTools, discovered)
	rig.expectEvery(t, model.PassStandsYes)
	if path == closeByDryRun {
		rig.fields = map[string]any{"external_links": []map[string]string{{"url": "https://github.com/acme/tools/pull/5"}}}
	}
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if held := (*api.ServerCommitPullsForTest(rig.served)).Held(closeTools, discovered, api.ServerResultsNowForTest(rig.served)); held != delivery.CommitPullInFlight {
			t.Errorf("linked discovery claim = %s, want in flight", held)
		}
		closeUnstoredPredicate(t, rig.database, closeTools, discovered, rig.issue)
		if got := apitest.CountRows(t, rig.database, `select count(*) from pull_request_heads where repo = $1 and number = 5 and state = 'open'`, closeTools); got != 1 {
			t.Errorf("the held answer changed the stored linked pull request: %d open rows, want 1", got)
		}
	}
	return rig
}

func closeConsumedRefreshRig(when string, proposedRepository bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "8181818181818181818181818181818181818181"
			landingHead = "8282828282828282828282828282828282828282"
			otherHead   = "8383838383838383838383838383838383838383"
			passed      = "8484848484848484848484848484848484848484"
			restored    = "8585858585858585858585858585858585858585"
			otherMerge  = "8686868686868686868686868686868686868686"
		)
		github := &apitest.AfterMergeGitHub{Pulls: map[int]map[string]any{}, PullStatus: map[int]int{}, PullReads: map[int]int{}}
		github.SetPull(5, apitest.AfterMergePull("", 5, landingHead, integration, "main", passed, "2026-11-21T12:00:00Z"), 0)
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true},
			closeBehind([2]string{"main", passed}, [2]string{landingHead, side}),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}", Handler: github.Pull},
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, `[]`)
			}})
		rig.open(t, "Close confirms the landing read after its refresh", apitest.CiCheckBlock("k9", `when="`+when+`"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
		apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, "")
		apitest.WriteKnownBranchLanding(t, rig.database, 6, integration, "main", otherHead, otherMerge)
		unreadLanding := func() {
			apitest.SeedExec(t, rig.database, "leave the landing's merge unread in storage", `
				update pull_request_heads set merge_commit_sha = '', merged_at = null, attribution_rule = 0, event_at = null
				where repo = $1 and number = 5
			`, apitest.CloseCheckRepo)
		}
		unreadLanding()
		if proposedRepository {
			rig.fields = map[string]any{"repo": apitest.CloseCheckRepo}
		}
		var raced atomic.Bool
		rig.atFirstConfirmation(func() {
			var commit string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select merge_commit_sha from pull_request_heads where repo = $1 and number = 5
			`, apitest.CloseCheckRepo).Scan(&commit); err != nil {
				t.Error(err)
			} else if commit != passed || github.PullReadsOf(5) == 0 {
				t.Errorf("the %s's read left merge %q stored after %d detail reads, want %q from its own refresh", path, commit, github.PullReadsOf(5), passed)
			}
			unreadLanding()
			github.SetPull(5, apitest.AfterMergePull("", 5, landingHead, integration, "main", restored, "2026-11-21T12:00:00Z"), 0)
			raced.Store(true)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			switch {
			case proposedRepository && path == closeByStatusChange:
				return
			case path == closeByDryRun:
				var commit string
				var rule int
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select merge_commit_sha, attribution_rule from pull_request_heads where repo = $1 and number = 5
				`, apitest.CloseCheckRepo).Scan(&commit, &rule); err != nil {
					t.Fatal(err)
				}
				if commit != "" || rule != 0 {
					t.Errorf("the dry run stored merge %q under rule %d for pull request 5, want it unread", commit, rule)
				}
				return
			}
			if !raced.Load() {
				t.Errorf("the %s confirmed no read: the landing never changed after its refresh", path)
			}
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
				t.Errorf("fresh comparison stands %+v, want no at the restored landing", stands)
			}
		}
		return rig
	}
}

type closeLandings struct {
	side, preSeed, older, noAncestry bool
	landings, cached                 int
}

func closeLandingCases(spec closeLandings, want map[closePath]closeWant) []closeCase {
	var cases []closeCase
	for _, when := range []string{core.CheckWhenAfterMergeForTest, core.CheckWhenDefaultBranchForTest} {
		cases = append(cases, closeCase{name: when, want: want, build: closeLandingRig(when, spec)})
	}
	return cases
}

func closeLandingRig(when string, spec closeLandings) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "1111111111111111111111111111111111111111"
			oldHead     = "2222222222222222222222222222222222222222"
			oldMerge    = "3333333333333333333333333333333333333333"
		)
		landingHead := func(n int) string { return fmt.Sprintf("8%039x", n) }
		landingMerge := func(n int) string { return fmt.Sprintf("9%039x", n) }
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, head string) (int, string) {
			if base == "main" && (head == oldMerge || strings.HasPrefix(head, "9")) || head == side && (base == oldHead || base == oldMerge) {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		})
		rig.open(t, "Close beside concurrent landings", apitest.CiCheckBlock("k9", `when="`+when+`"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
		apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", oldHead, oldMerge)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		if spec.preSeed {
			for n := 1; n <= spec.landings; n++ {
				closeHolds(t, rig.database, apitest.CloseCheckRepo, landingHead(n), side, false)
			}
		}
		from := integration
		if spec.side {
			from = "side/work"
		}
		var landings atomic.Int32
		rig.eachConfirmation(func(int) {
			if int(landings.Load()) >= spec.landings {
				return
			}
			n := int(landings.Add(1))
			apitest.WriteKnownBranchLanding(t, rig.database, 100+n, from, "main", landingHead(n), landingMerge(n))
			statement := `update pull_request_heads set merged_at = merged_at + make_interval(hours => $3) where repo = $1 and number = $2`
			if spec.older {
				statement = `update pull_request_heads set merged_at = merged_at - make_interval(hours => $3) where repo = $1 and number = $2`
			}
			apitest.SeedExec(t, rig.database, "move the landing's time of merge", statement, apitest.CloseCheckRepo, 100+n, n)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if spec.landings > 0 && landings.Load() == 0 && path != closeByDryRun {
				t.Error("the close did not reach a concurrent landing")
			}
			for n := 1; n <= spec.cached && path != closeByDryRun; n++ {
				if got := apitest.CountRows(t, rig.database, `
					select count(*) from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3 and not holds
				`, apitest.CloseCheckRepo, landingHead(n), side); got != 1 {
					t.Errorf("stored ancestry rows for landing %d = %d, want one", n, got)
				}
			}
			if spec.noAncestry {
				if got := apitest.CountRows(t, rig.database, `
					select count(*) from commit_holds where repo = $1 and commit_sha = $2 and merge_sha = $3
				`, apitest.CloseCheckRepo, landingHead(1), side); got != 0 {
					t.Errorf("ancestry rows stored for a landing needing none = %d, want none", got)
				}
			}
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != model.PassStandsYes {
				t.Errorf("fresh comparison stands %+v, want yes", stands)
			}
		}
		return rig
	}
}

func closeHeadExclusionCase(mode string, want map[closePath]closeWant) closeCase {
	return closeCase{name: mode, want: want, build: func(t *testing.T, _ closePath) closeRig {
		absent := strings.HasPrefix(mode, "absent_")
		storeFails := strings.HasSuffix(mode, "store_fails")
		rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
		rig.open(t, "Close needs a durable exclusion", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		other := apitest.CreateOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the discovered head")
		merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", apitest.HeadCommit)
		state := "open"
		if mode == "unrelated_held_claim" {
			state = "closed"
		}
		if !absent {
			apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 91, apitest.HeadCommit, state, "")
			apitest.SeedExec(t, rig.database, "leave the stored head unresolved", `
				update pull_request_heads set attribution_complete = false, event_at = null where repo = $1 and number = 91
			`, apitest.CloseCheckRepo)
		}
		fake.Answers(func(repo, sha string) string {
			if mode == "absent_empty_answer" {
				return "[]"
			}
			return strings.Replace(apitest.OpenPullAt(91, other)(repo, sha), `"state":"open"`, `"state":"`+state+`"`, 1)
		})
		testserver.ForgetCommitPullReads(t, rig.served)
		if storeFails {
			apitest.RefuseHeadWrites(t, rig.database, 91)
		}
		if strings.HasSuffix(mode, "held_claim") {
			rig.finish = closeCheckHoldDiscovery(t, rig.served, rig.issue, apitest.CloseCheckRepo, apitest.HeadCommit)
		}
		if !storeFails && mode != "held_claim" && mode != "absent_held_claim" {
			return rig
		}
		stored := apitest.ParityStored(t, rig.database)
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if path == closeByDryRun {
				if got := apitest.ParityStored(t, rig.database); got != stored {
					t.Errorf("the dry run changed storage:\n%s\nwant:\n%s", got, stored)
				}
				return
			}
			wantStored := int64(1)
			if absent {
				wantStored = 0
			}
			if got := apitest.CountRows(t, rig.database, `
				select count(*) from pull_request_heads
				where repo = $1 and number = 91 and not attribution_complete and issue_key is null
			`, apitest.CloseCheckRepo); got != wantStored {
				t.Errorf("stored unresolved heads = %d, want %d", got, wantStored)
			}
		}
		return rig
	}}
}

type closeHoldCause int

const (
	closeHeld closeHoldCause = iota
	closeStoreFails
)

type closeYHolds int

const (
	closeHoldsYes closeYHolds = iota
	closeHoldsNo
	closeHoldsUnstoredYes
	closeHoldsUnstoredNo
)

func closeOptionBRig(cause closeHoldCause, holds closeYHolds) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			older  = "0b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
			headY  = "0b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
			mergeY = "0b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
			headX  = "0b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
			mergeX = "0b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b"
			placed = "0b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b6b"
		)
		var issue string
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, head string) (int, string) {
			if base == placed && head == mergeY && holds == closeHoldsUnstoredYes {
				return http.StatusOK, "behind"
			}
			return http.StatusOK, "diverged"
		}, closeRouteAnswer(&armed, older, func() string {
			return closeMergedPull(apitest.CloseCheckRepo, 11, issue+" the work", "legion/work-2", headX, mergeX, "2026-11-21T12:00:00Z")
		}), closeCommitList)
		rig.open(t, "The live read follows a merge storage does not hold",
			apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch"`))
		issue = rig.issue
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, headY, rig.issue, "main", mergeY)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", older)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", headY)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", placed, true)
		closeHolds(t, rig.database, apitest.CloseCheckRepo, placed, mergeX, true)
		switch holds {
		case closeHoldsYes:
			closeHolds(t, rig.database, apitest.CloseCheckRepo, placed, mergeY, true)
		case closeHoldsNo:
			closeHolds(t, rig.database, apitest.CloseCheckRepo, placed, mergeY, false)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, cause == closeStoreFails, rig.issue, apitest.CloseCheckRepo, older, 11)
		if holds == closeHoldsUnstoredYes || holds == closeHoldsUnstoredNo {
			rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
				want := int64(1)
				if path == closeByDryRun {
					want = 0
				}
				if got := apitest.CountRows(t, rig.database, `
					select count(*) from commit_holds where repo = lower($1) and commit_sha = $2 and merge_sha = $3
				`, apitest.CloseCheckRepo, placed, mergeY); got != want {
					t.Errorf("the %s stored %d answers of whether %s holds %s, want %d", path, got, placed, mergeY, want)
				}
			}
		}
		return rig
	}
}

func closeCIFillRig(conclusion string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			headY = "0c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
			headX = "0c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
		)
		merged := fmt.Sprintf("%040d", 12)
		runs := apitest.NewCheckRunsFake()
		runs.Record = apitest.NewListenerCIRig(t)
		runs.Set(merged, apitest.CompletedRun(20, apitest.CiCheckRun, "success"))
		runs.Set(headX, apitest.CompletedRun(21, apitest.CiCheckRun, "success"))
		runs.Set(headY, apitest.CompletedRun(22, apitest.CiCheckRun, conclusion))
		var armed atomic.Bool
		var issue string
		options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind(),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: runs.Serve},
			closeRouteAnswer(&armed, headX, func() string { return apitest.OpenPullAt(13, issue)(apitest.CloseCheckRepo, headX) }), closeCommitList)
		options.StagedCI, options.CiRecords = true, runs.Record.Reader
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "A held answer moves the head CI is read at", apitest.CiCheckBlock("k0", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		issue = rig.issue
		apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 13, headY, "open", rig.issue)
		apitest.SeedExec(t, rig.database, "the read may lay its answer on the open pull request", `
			update pull_request_heads set event_at = null where repo = $1 and number = 13
		`, apitest.CloseCheckRepo)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k0", "pass", merged)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k0", "pass", headY)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k0", "pass", headX)
		runs.Deliver(t, 13, headY)
		runs.Deliver(t, 13, headX)
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, false, rig.issue, apitest.CloseCheckRepo, headX, 13)
		rig.expectEvery(t, model.PassStandsYes)
		return rig
	}
}

func closeParentDefaultBranchFillRig(yPasses bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			ownHead     = "0d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			ownMerge    = "0d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			linkedHead  = "0d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
			linkedMerge = "0d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
			parentPass  = "0d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d5d"
		)
		repos := map[string]bool{apitest.CloseCheckRepo: true, closeTools: true, apitest.ParityParentRepo: yPasses}
		p := closeParity(t, func(issue string) string { return apitest.ParityParentPull(91, closeParentHead, issue) },
			repos, closeBehind([2]string{"main", ownMerge}))
		apitest.CloseCheckDocument(t, p.handler, p.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeTools+`"`)+"\n"+
			apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch"`)+closeParentTrigger())
		apitest.WriteKnownMergeOnBase(t, p.database, apitest.CloseCheckRepo, 12, ownHead, p.issue, "main", ownMerge)
		apitest.WriteKnownMergeOnBase(t, p.database, closeTools, 70, linkedHead, "", "main", linkedMerge)
		apitest.LinkPullRequests(t, p.handler, p.issue, "https://github.com/acme/tools/pull/70")
		p.record(t, "k1", "pass", p.discovered, "-")
		p.record(t, "k1", "pass", linkedHead, closeTools)
		p.record(t, "k2", "pass", parentPass, apitest.ParityParentRepo)
		p.recordParentTrigger(t, ownHead)
		if yPasses {
			p.record(t, "k2", "pass", ownMerge, "-")
			return p.arm(t, false, nil).readsRepositoryAtMostOnce(apitest.ParityParentRepo)
		}
		p.record(t, "k2", "pass", ownMerge, apitest.ParityParentRepo)
		return p.arm(t, false, map[string]string{"k1": model.PassStandsYes, "k2": model.PassStandsYes})
	}
}

func closeColdDefaultBranchRig(t *testing.T, _ closePath) closeRig {
	const head = "0e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind([2]string{"main", head}))
	rig.open(t, "A default-branch check the process has not read the repository of", apitest.CiCheckBlock("k9", `when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, head, rig.issue, "main", head)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", head)
	return rig.readsRepositoryAtMostOnce(apitest.CloseCheckRepo)
}

func closeLiveRefusesRig(t *testing.T, _ closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
	rig.open(t, "A held answer opens a pull request at a failed commit", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", apitest.HeadCommit)
	fake.Answers(apitest.OpenPullAt(13, rig.issue))
	testserver.ForgetCommitPullReads(t, rig.served)
	rig.finish = closeCheckHoldDiscovery(t, rig.served, rig.issue, apitest.CloseCheckRepo, apitest.HeadCommit)
	return rig
}

func closeStoredMergePresenceRig(t *testing.T, _ closePath) closeRig {
	const (
		head   = "0f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
		merge  = "0f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
		placed = "0f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f3f"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind())
	rig.open(t, "A stored own merge decides a default-branch check", apitest.CiCheckBlock("k2", apitest.CiCheckOrdinary+` when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, head, rig.issue, "main", merge)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k2", "pass", placed)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", placed, true)
	closeHolds(t, rig.database, apitest.CloseCheckRepo, placed, merge, true)
	return rig
}

func closeLinkedMergeLandsRig(t *testing.T, _ closePath) closeRig {
	const (
		parentHead  = "a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6a6"
		parentMerge = "a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7a7"
		toolsHead   = "a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8a8"
		toolsMerge  = "a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9a9"
		passed      = "abababababababababababababababababababab"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind())
	rig.open(t, "A linked merge lands while the close reads no merge", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch"`))
	apitest.SeedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
		values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
	`, apitest.ParityParentRepo, parentHead, rig.issue, apitest.CloseCheckRepo, parentMerge, delivery.AttributionRuleVersion)
	apitest.WriteHead(t, rig.database, closeTools, 71, toolsHead, "closed", "")
	apitest.SeedExec(t, rig.database, "the linked pull request is read through the issue's repository", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 71
	`, apitest.CloseCheckRepo, closeTools)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/71")
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", passed)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", passed, true)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	rig.atFirstConfirmation(func() {
		apitest.SeedExec(t, rig.database, "merge the linked pull request while the close reads", `
			update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
				merged_at = '2026-11-21T12:00:00Z', attribution_rule = $2
			where repo = $3 and number = 71
		`, toolsMerge, delivery.AttributionRuleVersion, closeTools)
	})
	return rig
}

func closeNoMergeCases() []closeCase {
	var cases []closeCase
	for _, row := range []struct{ name, state string }{{"no_pull_request", ""}, {"open_pull_request", "open"}, {"closed_unmerged_pull_request", "closed"}} {
		cases = append(cases, closeCase{name: row.name, want: onEveryPath(closeTaken), build: func(t *testing.T, _ closePath) closeRig {
			rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind())
			rig.open(t, "No merged pull request", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
			if row.state != "" {
				apitest.WritePullRequestHeads(t, rig.database, apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 12, State: row.state, Issue: rig.issue})
			}
			testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", fmt.Sprintf("%040d", 12))
			return rig
		}})
	}
	return cases
}

func closeStoredLinkedRig(t *testing.T, _ closePath) closeRig {
	const (
		toolsHead  = "1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
		toolsMerge = "1a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", toolsMerge}))
	rig.open(t, "A linked merge alone decides an after-merge check", apitest.CiCheckBlock("k9", apitest.CiCheckOrdinary+` when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, toolsHead, "", "main", toolsMerge)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70")
	rig.record(t, "k9", "pass", toolsMerge, closeTools)
	return rig
}

func closeLinkAddedRig(t *testing.T, path closePath) closeRig {
	const (
		ownHead   = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		ownMerge  = "1b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		openHead  = "1b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
		linkedURL = "https://github.com/acme/gadgets/pull/5"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Another request links an open pull request a scoped check fails at", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` ci_repo="`+closeGadgets+`"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, closeGadgets, 4, ownHead, rig.issue, "main", ownMerge)
	apitest.WriteHead(t, rig.database, closeGadgets, 5, openHead, "open", "")
	rig.record(t, "k1", "pass", ownHead, closeGadgets)
	rig.record(t, "k1", "fail", openHead, closeGadgets)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	if path == closeByDryRun {
		return rig
	}
	if got := apitest.CountRows(t, rig.database, `select count(*) from issue_external_links where issue_key = $1`, rig.issue); got != 0 {
		t.Fatalf("the issue links %d pull requests before the close, want none", got)
	}
	var once sync.Once
	issue := rig.issue
	rig.beforeEachClose(func() {
		once.Do(func() {
			apitest.SeedExec(t, rig.database, "another request links the open gadgets pull request", `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
			`, issue, linkedURL)
		})
	})
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after the link stands %+v, want no at the linked open head", stands)
		}
	}
	return rig
}

func closeLinkedMergeWithoutHeadRig(t *testing.T, path closePath) closeRig {
	const (
		parentHead  = "1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b1b"
		parentMerge = "1b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b"
		gadgetHead  = "1b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b3b"
		gadgetMerge = "1b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b4b"
		passed      = "1b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b5b"
		linkedURL   = "https://github.com/acme/gadgets/pull/5"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "Another request links a merge that ends a check", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch" ci_repo="`+closeGadgets+`"`))
	apitest.SeedExec(t, rig.database, "the issue's only merged pull request is its fork parent's, read through the issue's repository", `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, read_via,
			merge_commit_sha, merged_at, attribution_rule, event_at, checked_at)
		values ($1, 12, $2, 'legion/work', 'main', 'merged', $3, $4, $5, '2026-11-20T12:00:00Z', $6, now(), now())
	`, apitest.ParityParentRepo, parentHead, rig.issue, apitest.CloseCheckRepo, parentMerge, delivery.AttributionRuleVersion)
	apitest.WriteKnownMergeOnBase(t, rig.database, closeGadgets, 5, gadgetHead, "", "main", gadgetMerge)
	apitest.SeedExec(t, rig.database, "the gadgets merge is read through the issue's repository", `
		update pull_request_heads set read_via = $1 where repo = $2 and number = 5
	`, apitest.CloseCheckRepo, closeGadgets)
	rig.record(t, "k1", "pass", passed, closeGadgets)
	apitest.WriteBranchAnswer(t, rig.database, closeGadgets, "main", passed, true)
	closeHolds(t, rig.database, closeGadgets, passed, gadgetMerge, false)
	rig.expect(t, map[string]string{"k1": model.PassStandsYes})
	if path == closeByDryRun {
		return rig
	}
	headsOf := func(t *testing.T) []delivery.AttributedHead {
		t.Helper()
		heads, err := (*api.ServerDepsForTest(rig.served)).Attributor.HeadsAttributedTo(t.Context(), rig.database.Pool, rig.issue, delivery.HeadAnswers{}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return heads
	}
	before := len(headsOf(t))
	var once sync.Once
	issue := rig.issue
	rig.beforeEachClose(func() {
		once.Do(func() {
			apitest.SeedExec(t, rig.database, "another request links the gadgets merge", `
				insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github')
			`, issue, linkedURL)
		})
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		after := headsOf(t)
		if len(after) != before || slices.ContainsFunc(after, func(head delivery.AttributedHead) bool { return head.LinkedRepo != "" }) {
			t.Errorf("after the %s the issue holds heads %+v, want the %d it held before the link and none linked", path, after, before)
		}
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k1").PassStands; stands.Answer != "no" {
			t.Errorf("fresh comparison after the link stands %+v, want no at the linked merge", stands)
		}
	}
	return rig
}

func closeAbsentLinkRig(t *testing.T, _ closePath) closeRig {
	const (
		head  = "1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c"
		merge = "1c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeGadgets: true}, closeBehind())
	rig.open(t, "A linked pull request storage does not hold", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="default_branch"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, head, rig.issue, "main", merge)
	apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", merge, true)
	apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/gadgets/pull/91")
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
	return rig
}

func closeOwnChildParentRig(t *testing.T, _ closePath) closeRig {
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind())
	rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "Preview a close under the issue's own child").Key
	childAnswer := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "CLOSE", "title": "The issue's child", "parent": rig.issue}, "alice")
	apitest.RequireTaken(t, "create the issue's child", childAnswer, http.StatusCreated)
	child := apitest.DecodeBody[model.Issue](t, childAnswer).Key
	apitest.RequireTaken(t, "close the child", closeCheckPatch(t, rig.handler, child, "done"), http.StatusOK)
	apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	head := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", head)
	rig.fields = map[string]any{"parent": child}
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := apitest.CountRows(t, rig.database, `
			select count(*) from issues where key = $1 and parent_key is null and closed_at is null
		`, rig.issue); got != 1 {
			t.Error("the request changed the issue's parent or closed it")
		}
	}
	return rig
}

func closeLiveDeployRig(changed bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, path closePath) closeRig {
		const (
			head     = "1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d1d"
			merge    = "1d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d2d"
			deployed = "1d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d3d"
			newer    = "1d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d4d"
		)
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind())
		rig.open(t, "A live check reads the current deploy", apitest.CiCheckBlock("k1", closeLiveCheck))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, head, rig.issue, "main", merge)
		closeRecordDeploy(t, rig.database, deployed, time.Now().Add(-time.Hour))
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", deployed, true)
		closeHolds(t, rig.database, apitest.CloseCheckRepo, deployed, merge, true)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", deployed)
		if changed {
			deploy := sync.OnceFunc(func() { closeRecordDeploy(t, rig.database, newer, time.Now()) })
			if path == closeByPatch {
				rig.beforeEachClose(deploy)
			} else {
				rig.atFirstConfirmation(deploy)
			}
		}
		return rig
	}
}

func closeUnorderedHeldRig(t *testing.T, _ closePath) closeRig {
	const (
		headY  = "1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e1e"
		mergeY = "1e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e2e"
		headX  = "1e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e3e"
		mergeX = "1e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e4e"
	)
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
	rig.open(t, "A held answer carries the time that orders two merges", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, headY, rig.issue, "main", mergeY)
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 11, headX, rig.issue, "main", mergeX)
	apitest.SeedExec(t, rig.database, "storage holds no time of the second merge, under the current rule", `
		update pull_request_heads set merged_at = null, event_at = null where repo = $1 and number = 11
	`, apitest.CloseCheckRepo)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", headX)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
	fake.Answers(closeAnswerAt(closeOlder, closeMergedPull(apitest.CloseCheckRepo, 11, rig.issue+" the work", "legion/work", headX, mergeX, "2026-11-21T12:00:00Z")))
	rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, false, rig.issue, apitest.CloseCheckRepo, closeOlder, 11)
	return rig
}

func closeMergeTimeMovesRig(passes bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			headOld = "1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f1f"
			headNew = "1f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f2f"
		)
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind())
		rig.open(t, "Another writer stores the time that makes a merge the newest", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 10, headOld, rig.issue, "main", headOld)
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 11, headNew, rig.issue, "main", headNew)
		apitest.SeedExec(t, rig.database, "the second merge is older at first", `
			update pull_request_heads set merged_at = merged_at - interval '1 day' where repo = $1 and number = 11
		`, apitest.CloseCheckRepo)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", headOld)
		verdict := "fail"
		if passes {
			verdict = "pass"
		}
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", verdict, headNew)
		rig.atFirstConfirmation(func() {
			apitest.SeedExec(t, rig.database, "another writer stores the second merge's later time", `
				update pull_request_heads set merged_at = merged_at + interval '2 days' where repo = $1 and number = 11
			`, apitest.CloseCheckRepo)
		})
		return rig
	}
}

func closeHeldLandingRig(storedPasses bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "2a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a"
			landingHead = "2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a2a"
			passed      = "2a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a3a"
			newHead     = "2a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a4a"
			newMerge    = "2a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a5a"
		)
		answer := closeMergedPull(apitest.CloseCheckRepo, 6, "An integration landing", integration, newHead, newMerge, "2026-11-22T12:00:00Z")
		var armed atomic.Bool
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true},
			closeBehind([2]string{newHead, side}, [2]string{landingHead, side}, [2]string{"main", newMerge}, [2]string{"main", passed}),
			closeRouteAnswer(&armed, closeOlder, func() string { return answer }),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/pulls/{number}/commits", Handler: func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprintf(w, `[{"sha":%q,"commit":{"message":"An integration landing"}}]`, newHead)
			}})
		rig.open(t, "A held answer seeds a newer landing", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary)+"\n"+apitest.CiCheckBlock("k9", `when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
		apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, passed)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", side)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", closeOlder)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", newMerge)
		if storedPasses {
			testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", passed)
			apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", passed, true)
		}
		armed.Store(true)
		rig.finish = closeCheckArmOverlay(t, rig.database, rig.served, false, rig.issue, apitest.CloseCheckRepo, closeOlder, 6)
		return rig
	}
}

func closeStoredCIRig(t *testing.T, _ closePath) closeRig {
	runs := apitest.NewCheckRunsFake()
	options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind(),
		apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: runs.Serve})
	options.StagedCI = true
	rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
	rig.open(t, "A CI check passes at the stored head", apitest.CiCheckBlock("k1", apitest.CiCheckKept))
	head := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	runs.Set(head, apitest.CompletedRun(12, apitest.CiCheckRun, "success"))
	return rig
}

func closeCIRefusalRig(otherRunFails bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		unreadHead, otherHead := fmt.Sprintf("%040d", 13), fmt.Sprintf("%040d", 14)
		unread, other := apitest.NewCheckRunsFake(), apitest.NewCheckRunsFake()
		unread.FailWith(http.StatusBadGateway)
		var records *apitest.ListenerCIRig
		if otherRunFails {
			failed := apitest.CompletedRun(14, apitest.CiCheckRun, "failure")
			other.Set(otherHead, failed)
			records = apitest.NewListenerCIRig(t)
			apitest.DeliverListenerCIRuns(t, records, apitest.CloseCheckRepo, 14, otherHead, []map[string]any{failed})
		} else {
			other.FailWith(http.StatusBadGateway)
		}
		options, counter := testserver.ResultsGitHubCountedOptions(t, map[string]bool{apitest.CloseCheckRepo: true}, nil, "main", closeBehind(),
			apitest.GitHubRoute{Pattern: "GET /repos/{owner}/{repo}/commits/{sha}/check-runs", Handler: func(w http.ResponseWriter, r *http.Request) {
				switch r.PathValue("sha") {
				case unreadHead:
					unread.Serve(w, r)
				case otherHead:
					other.Serve(w, r)
				default:
					http.NotFound(w, r)
				}
			}})
		options.StagedCI = true
		if records != nil {
			options.CiRecords = records.Reader
		}
		rig := closeServedRig(t, options, func() int { return len(counter.Requests()) })
		rig.open(t, "A CI check whose unpassed heads give it no common reason", apitest.CiCheckBlock("k1", apitest.CiCheckKept))
		apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		apitest.WritePullRequestHeads(t, rig.database,
			apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 13, State: "open", Issue: rig.issue},
			apitest.PullRequestHead{Repo: apitest.CloseCheckRepo, Number: 14, State: "open", Issue: rig.issue},
		)
		otherAnswer, otherReason := "unknown", model.PassStandsReasonReadFailed
		if otherRunFails {
			otherAnswer, otherReason = "no", "fail"
		}
		stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k1").PassStands
		if stands.Answer != otherAnswer || stands.Reason != "" || len(stands.Subjects) != 2 {
			t.Fatalf("before the close k1 stands %+v, want %s with two subjects and no aggregate reason", stands, otherAnswer)
		}
		for _, want := range []struct{ head, answer, reason string }{
			{unreadHead, "unknown", model.PassStandsReasonReadFailed},
			{otherHead, otherAnswer, otherReason},
		} {
			if !slices.ContainsFunc(stands.Subjects, func(subject model.PassStandsSubject) bool {
				return subject.Basis.Commit == want.head && subject.Answer == want.answer && subject.Reason == want.reason
			}) {
				t.Fatalf("before the close k1's subjects %+v do not include %s (%s, %s)", stands.Subjects, want.head, want.answer, want.reason)
			}
		}
		if otherRunFails {
			rig.check = func(t *testing.T, path closePath, answer *httptest.ResponseRecorder) {
				if message := apitest.DecodeBody[apitest.RefusalAnswer](t, answer).Error; strings.Contains(message, "k1 (no,") {
					t.Errorf("the %s's refusal %q gives k1 a reason its two subjects do not share", path, message)
				}
			}
		}
		return rig
	}
}

const closeEveryWindow = math.MaxInt

func closeExcludedHeadRig(changedWindows int) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
		rig.open(t, "Excluded head changes during close", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
		other := apitest.CreateOutcomeIssue(t, rig.handler, "CLOSE", "Another issue owns the head")
		merged := apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merged)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "fail", apitest.HeadCommit)
		apitest.WriteHead(t, rig.database, apitest.CloseCheckRepo, 91, apitest.HeadCommit, "open", "")
		fake.Answers(apitest.OpenPullAt(91, other))
		testserver.ForgetCommitPullReads(t, rig.served)
		if changedWindows > 0 {
			rig.aroundEachConfirmation(func(n int) func() {
				if n > changedWindows {
					return nil
				}
				var issue *string
				var complete bool
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select issue_key, attribution_complete from pull_request_heads where repo = $1 and number = 91
				`, apitest.CloseCheckRepo).Scan(&issue, &complete); err != nil {
					t.Errorf("read the excluded head before it turns unresolved: %v", err)
					return nil
				}
				apitest.SeedExec(t, rig.database, "the excluded head turns unresolved", `
					update pull_request_heads set attribution_complete = false, issue_key = null where repo = $1 and number = 91
				`, apitest.CloseCheckRepo)
				return func() {
					apitest.SeedExec(t, rig.database, "the excluded head is resolved again before the next attempt reads", `
						update pull_request_heads set attribution_complete = $1, issue_key = $2 where repo = $3 and number = 91
					`, complete, issue, apitest.CloseCheckRepo)
				}
			})
		}
		return rig
	}
}

func closeRequiredLandingRig(when string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "1111111111111111111111111111111111111111"
			oldHead     = "2222222222222222222222222222222222222222"
			oldMerge    = "3333333333333333333333333333333333333333"
			newHead     = "4444444444444444444444444444444444444444"
			newMerge    = "5555555555555555555555555555555555555555"
		)
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind(
			[2]string{"main", oldMerge}, [2]string{"main", newMerge}, [2]string{oldHead, side}, [2]string{oldMerge, side}, [2]string{newHead, side}))
		rig.open(t, "Close follows the selected landing", apitest.CiCheckBlock("k9", `when="`+when+`"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
		apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", oldHead, oldMerge)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		rig.atFirstConfirmation(func() {
			apitest.WriteKnownBranchLanding(t, rig.database, 101, integration, "main", newHead, newMerge)
			apitest.SeedExec(t, rig.database, "the new landing merged last", `
				update pull_request_heads set merged_at = merged_at + interval '1 hour' where repo = $1 and number = 101
			`, apitest.CloseCheckRepo)
		})
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			if path == closeByDryRun {
				return
			}
			if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
				t.Errorf("fresh comparison stands %+v, want no after the required landing", stands)
			}
		}
		return rig
	}
}

func closeReadViaSelectionCases() []closeCase {
	var cases []closeCase
	for _, when := range []string{"after_merge", "default_branch"} {
		for _, changed := range []bool{false, true} {
			want := onEveryPath(closeTaken.atOnce())
			if changed {
				want = byPath(closeNotPassing("k9 (no, no_result)"), closeNotPassing("k9 (no, no_result)"), closeTaken)
			}
			cases = append(cases, closeCase{name: fmt.Sprintf("%s/changed=%t", when, changed), want: want, build: func(t *testing.T, _ closePath) closeRig {
				const (
					oldMerge = "6666666666666666666666666666666666666666"
					newMerge = "7777777777777777777777777777777777777777"
				)
				rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true, closeTools: true}, closeBehind([2]string{"main", oldMerge}, [2]string{"main", newMerge}))
				rig.issue = testserver.IssueInRepository(t, rig.handler, "CLOSE", apitest.CloseCheckRepo, "Linked merge selection changes during close").Key
				apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
				apitest.LinkPullRequests(t, rig.handler, rig.issue, "https://github.com/acme/tools/pull/70", "https://github.com/acme/tools/pull/71")
				apitest.CloseCheckDocument(t, rig.handler, rig.issue, apitest.CiCheckBlock("k9", `when="`+when+`" ci_repo="`+closeTools+`"`))
				apitest.WriteKnownMergeOnBase(t, rig.database, closeTools, 70, oldMerge, "", "main", oldMerge)
				apitest.WriteHead(t, rig.database, closeTools, 71, newMerge, "closed", "")
				apitest.SeedExec(t, rig.database, "the second linked pull request is read through the issue's repository", `
					update pull_request_heads set read_via = $1 where repo = $2 and number = 71
				`, apitest.CloseCheckRepo, closeTools)
				testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", oldMerge)
				rig.expect(t, map[string]string{"k9": model.PassStandsYes})
				if changed {
					rig.atFirstConfirmation(func() {
						apitest.SeedExec(t, rig.database, "the read-via pull request merges while the close reads", `
							update pull_request_heads set state = 'merged', base_ref = 'main', merge_commit_sha = $1,
								merged_at = '2026-11-21T12:00:00Z', attribution_rule = (
									select attribution_rule from pull_request_heads where repo = $2 and number = 70
								)
							where repo = $2 and number = 71
						`, newMerge, closeTools)
					})
					rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
						if path == closeByDryRun {
							return
						}
						if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
							t.Errorf("fresh comparison stands %+v, want no at the newer read_via merge", stands)
						}
					}
				}
				return rig
			}})
		}
	}
	return cases
}

func closeChangedBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		merge      = "1111111111111111111111111111111111111111"
		descendant = "2222222222222222222222222222222222222222"
		later      = "3333333333333333333333333333333333333333"
	)
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, head string) (int, string) {
		if ((base == descendant || base == later) && head == merge) || (base == "main" && (head == merge || head == descendant)) {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "Close using stored branch membership", apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, merge, rig.issue, "main", merge)
	testserver.RecordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "pass", descendant)
	testserver.RecordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "fail", later)
	rig.expect(t, map[string]string{"k9": model.PassStandsYes})
	rig.atFirstConfirmation(func() {
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", later, true)
	})
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if path == closeByDryRun {
			return
		}
		if stands := apitest.CheckOf(t, apitest.ReadResults(t, rig.handler, rig.issue), "k9").PassStands; stands.Answer != "no" {
			t.Errorf("after main advanced the check stands %+v, want no", stands)
		}
	}
	return rig
}

func closeLearnedBranchRig(t *testing.T, _ closePath) closeRig {
	const (
		merge      = "1111111111111111111111111111111111111111"
		descendant = "2222222222222222222222222222222222222222"
	)
	var branchReads atomic.Int32
	rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, head string) (int, string) {
		if base == "main" && head == descendant {
			branchReads.Add(1)
			return http.StatusOK, "behind"
		}
		if base == descendant && head == merge {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	rig.open(t, "Close can learn that the branch carries a pass", apitest.CiCheckBlock("k9", `when="after_merge"`))
	apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, merge, rig.issue, "main", merge)
	testserver.RecordAfterMerge(t, rig.handler, rig.issue, "k9", "tester", "pass", descendant)
	apitest.SeedExec(t, rig.database, "forget the branch answer the record learned", `
		delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
	`, apitest.CloseCheckRepo, descendant)
	before := branchReads.Load()
	rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
		if got := branchReads.Load() - before; got != 1 {
			t.Errorf("the %s read the branch membership %d times, want once", path, got)
		}
		want := int64(1)
		if path == closeByDryRun {
			want = 0
		}
		if got := apitest.CountRows(t, rig.database, `
			select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and on_branch
		`, apitest.CloseCheckRepo, descendant); got != want {
			t.Errorf("the %s stored %d branch answers, want %d", path, got, want)
		}
	}
	return rig
}

func closeUnstoredAncestryRig(when string) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			integration = "integration/work"
			side        = "d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7d7"
			landingHead = "d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8d8"
			landed      = "d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9d9"
		)
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, closeBehind([2]string{"main", landed}, [2]string{landingHead, side}))
		rig.open(t, "A landing whose ancestry the read learns but cannot store", apitest.CiCheckBlock("k9", `when="`+when+`"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 70, side, rig.issue, integration, side)
		apitest.WriteKnownBranchLanding(t, rig.database, 5, integration, "main", landingHead, landed)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k9", "pass", landed)
		closeCheckRefuseWrites(t, rig.database, "commit_holds", "true")
		rig.expect(t, map[string]string{"k9": model.PassStandsYes})
		rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
			if got := apitest.CountRows(t, rig.database, `select count(*) from commit_holds`); got != 0 {
				t.Errorf("storage holds %d ancestry rows, want none", got)
			}
		}
		return rig
	}
}

func closeUnusedRequestFactRig(storeFails, storedPass bool) func(t *testing.T, path closePath) closeRig {
	return func(t *testing.T, _ closePath) closeRig {
		const (
			head  = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
			merge = "c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2c2"
			older = "c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3c3"
		)
		var compares atomic.Int32
		behind := closeBehind([2]string{"main", merge}, [2]string{"main", older})
		rig := closeCompareRig(t, map[string]bool{apitest.CloseCheckRepo: true}, func(base, compared string) (int, string) {
			if base == "main" && compared == older {
				compares.Add(1)
			}
			return behind(base, compared)
		})
		rig.open(t, "An older pass learns its branch only in the request", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary+` when="after_merge"`))
		apitest.WriteKnownMergeOnBase(t, rig.database, apitest.CloseCheckRepo, 12, head, rig.issue, "main", merge)
		apitest.WriteBranchAnswer(t, rig.database, apitest.CloseCheckRepo, "main", merge, true)
		closeHolds(t, rig.database, apitest.CloseCheckRepo, older, merge, true)
		testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", older)
		if storedPass {
			testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", merge)
		}
		if storeFails {
			closeCheckRefuseWrites(t, rig.database, "branch_commits", "new.sha = '"+older+"'")
		}
		rig.expect(t, map[string]string{"k1": model.PassStandsYes})
		if !storeFails {
			apitest.SeedExec(t, rig.database, "forget the branch answer the read stored", `
				delete from branch_commits where repo = $1 and branch = 'main' and sha = $2
			`, apitest.CloseCheckRepo, older)
		}
		if got := apitest.CountRows(t, rig.database, `select count(*) from branch_commits where sha = $1`, older); got != 0 {
			t.Fatalf("storage holds %d branch answers for the older pass, want none", got)
		}
		before := compares.Load()
		rig.check = func(t *testing.T, path closePath, _ *httptest.ResponseRecorder) {
			wantCompares := int64(1)
			if storeFails && !storedPass && path != closeByDryRun {
				wantCompares = closeAttempts(path)
			}
			if got := int64(compares.Load() - before); got != wantCompares {
				t.Errorf("the %s compared main with %s %d times, want %d, one in each attempt", path, older, got, wantCompares)
			}
			want := int64(0)
			if !storeFails && path != closeByDryRun {
				want = 1
			}
			if got := apitest.CountRows(t, rig.database, `
				select count(*) from branch_commits where repo = $1 and branch = 'main' and sha = $2 and on_branch
			`, apitest.CloseCheckRepo, older); got != want {
				t.Errorf("the %s stored %d branch answers for the older pass, want %d", path, got, want)
			}
		}
		return rig
	}
}

func closeInputsMoveRig(t *testing.T, path closePath) closeRig {
	rig, fake := closeDiscoveryRig(t, apitest.CloseCheckRepo)
	rig.open(t, "Replayed close with moving inputs", apitest.CiCheckBlock("k1", apitest.CiCheckOrdinary))
	apitest.CloseCheckStoredMerge(t, rig.database, rig.issue)
	testserver.CloseCheckResult(t, rig.handler, rig.issue, "k1", "pass", apitest.HeadCommit)
	fake.Answers(apitest.OpenPullAt(91, rig.issue))
	testserver.ForgetCommitPullReads(t, rig.served)
	if path == closeByDryRun {
		return rig
	}
	var attempts atomic.Int32
	handler, issue := rig.handler, rig.issue
	if path == closeByPatch {
		rig.beforeEachClose(func() {
			attempts.Add(1)
			testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
		})
		rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
			if got := attempts.Load(); got != 3 {
				t.Errorf("the close made %d attempts with changing inputs, want 3", got)
			}
		}
		return rig
	}
	for range core.CloseCheckAttempts + 1 {
		testserver.CloseCheckResult(t, handler, issue, "k1", "pass", apitest.HeadCommit)
	}
	rig.eachConfirmation(func(int) {
		attempts.Add(1)
		apitest.SeedExec(t, rig.database, "another request retracts one of the passes", `
			insert into check_result_retractions (result_id, reason, actor)
			select id, 'Another request retracts it.', '{"kind":"user","id":"alice"}'
			from check_results
			where issue_key = $1 and id not in (select result_id from check_result_retractions)
				and id <> (select id from check_results where issue_key = $1 order by created_at desc, id desc limit 1)
			order by created_at, id
			limit 1
		`, issue)
	})
	rig.check = func(t *testing.T, _ closePath, _ *httptest.ResponseRecorder) {
		if got := attempts.Load(); got < core.CloseCheckAttempts {
			t.Errorf("the close confirmed %d reads with changing inputs, want at least %d", got, core.CloseCheckAttempts)
		}
	}
	return rig
}
