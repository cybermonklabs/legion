//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestIssueRepoResolvesThroughParentsThenTheProjectDefault(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")

	root := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Root"}, "alice"))
	if root.Repo != nil || root.ResolvedRepo == nil || *root.ResolvedRepo != "acme/widgets" {
		t.Fatalf("root repo=%v resolved=%v, want none and the project default acme/widgets", root.Repo, root.ResolvedRepo)
	}
	created := apitest.LastIssueEventPayload(t, database, root.Key)
	if created["repo"] != nil || created["resolved_repo"] != "acme/widgets" {
		t.Fatalf("issue.created payload repo=%v resolved_repo=%v, want null and acme/widgets", created["repo"], created["resolved_repo"])
	}
	mid := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Mid", "parent": root.Key, "repo": "acme/gadgets", "force": true}, "alice"))
	if mid.Repo == nil || *mid.Repo != "acme/gadgets" {
		t.Fatalf("mid repo=%v, want its own acme/gadgets", mid.Repo)
	}
	leaf := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Leaf", "parent": mid.Key, "force": true}, "alice"))
	if leaf.Repo != nil || leaf.ResolvedRepo == nil || *leaf.ResolvedRepo != "acme/gadgets" {
		t.Fatalf("leaf repo=%v resolved=%v, want none and the parent's acme/gadgets", leaf.Repo, leaf.ResolvedRepo)
	}
	listed := apitest.DecodeBody[[]displaymodel.IssueSummary](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice"))
	resolved := map[string]string{}
	own := map[string]string{}
	for _, issue := range listed {
		if issue.ResolvedRepo != nil {
			resolved[issue.Key] = *issue.ResolvedRepo
		}
		if issue.Repo != nil {
			own[issue.Key] = *issue.Repo
		}
	}
	if resolved[root.Key] != "acme/widgets" || resolved[mid.Key] != "acme/gadgets" || resolved[leaf.Key] != "acme/gadgets" {
		t.Fatalf("listed resolved repos = %v", resolved)
	}
	if len(own) != 1 || own[mid.Key] != "acme/gadgets" {
		t.Fatalf("listed own repos = %v, want only %s's acme/gadgets", own, mid.Key)
	}
	patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{"repo": "Acme/Widgets.git"}, "alice")
	if patched.Code != http.StatusOK || apitest.DecodeBody[model.Issue](t, patched).Repo == nil || *apitest.DecodeBody[model.Issue](t, patched).Repo != "acme/widgets" {
		t.Fatalf("set the leaf's own repo: status=%d body=%s, want it canonical", patched.Code, patched.Body.String())
	}
	detail := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+leaf.Key, nil, "alice"))
	if detail.Repo == nil || *detail.Repo != "acme/widgets" || detail.ResolvedRepo == nil || *detail.ResolvedRepo != "acme/widgets" {
		t.Fatalf("leaf detail repo=%v resolved=%v, want its own acme/widgets", detail.Repo, detail.ResolvedRepo)
	}
	cleared := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{"repo": nil}, "alice")
	if cleared.Code != http.StatusOK || apitest.DecodeBody[model.Issue](t, cleared).Repo != nil {
		t.Fatalf("clear the leaf's own repo: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	payload := apitest.LastIssueEventPayload(t, database, leaf.Key)
	if payload["repo"] != nil || payload["resolved_repo"] != "acme/gadgets" {
		t.Fatalf("issue.updated payload repo=%v resolved_repo=%v, want null and acme/gadgets", payload["repo"], payload["resolved_repo"])
	}
	apitest.CreateTestProject(t, handler, "OTHER")
	testserver.SetDefaultRepository(t, handler, "OTHER", "other/tools")
	for _, taken := range []struct{ name, repo string }{
		{"CORE's default", "acme/widgets"},
		{"OTHER's default", "other/tools"},
		{"a repository no project names", "acme/elsewhere"},
	} {
		patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{"repo": taken.repo}, "alice")
		if patched.Code != http.StatusOK {
			t.Fatalf("patch the leaf's repo to %s (%s): status=%d body=%s, want 200", taken.repo, taken.name, patched.Code, patched.Body.String())
		}
		if issue := apitest.DecodeBody[model.Issue](t, patched); issue.Repo == nil || *issue.Repo != taken.repo || issue.ResolvedRepo == nil || *issue.ResolvedRepo != taken.repo {
			t.Fatalf("patched leaf repo=%v resolved=%v, want its own %s (%s)", issue.Repo, issue.ResolvedRepo, taken.repo, taken.name)
		}
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Created on " + taken.repo, "repo": taken.repo, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create with repo %s (%s): status=%d body=%s, want 201", taken.repo, taken.name, response.Code, response.Body.String())
		}
		if issue := apitest.DecodeBody[model.Issue](t, response); issue.Repo == nil || *issue.Repo != taken.repo || issue.ResolvedRepo == nil || *issue.ResolvedRepo != taken.repo {
			t.Fatalf("created issue repo=%v resolved=%v, want its own %s (%s)", issue.Repo, issue.ResolvedRepo, taken.repo, taken.name)
		}
	}
	const notARepo = "not-a-repo"
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+leaf.Key, map[string]any{"repo": notARepo}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_ISSUE") {
		t.Fatalf("patch repo %q: status=%d body=%s, want 400 INVALID_ISSUE", notARepo, response.Code, response.Body.String())
	}
	response = apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Bad " + notARepo, "repo": notARepo, "force": true}, "alice")
	if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "INVALID_ISSUE") {
		t.Fatalf("create with repo %q: status=%d body=%s, want 400 INVALID_ISSUE", notARepo, response.Code, response.Body.String())
	}
}

func TestIssueRepoResolvesToNoneWithoutADefault(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Alone"}, "alice"))
	if issue.Repo != nil || issue.ResolvedRepo != nil {
		t.Fatalf("repo=%v resolved=%v, want both null", issue.Repo, issue.ResolvedRepo)
	}
	listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")
	if !strings.Contains(listed.Body.String(), `"repo":null`) || !strings.Contains(listed.Body.String(), `"resolved_repo":null`) {
		t.Fatalf("listed issue = %s, want repo and resolved_repo both null", listed.Body.String())
	}
	payload := apitest.LastIssueEventPayload(t, database, issue.Key)
	if value, ok := payload["resolved_repo"]; !ok || value != nil {
		t.Fatalf("issue.created payload resolved_repo=%v (present %t), want null", value, ok)
	}
}

func createChain(t *testing.T, handler http.Handler, project, parent string, length int) []string {
	t.Helper()
	keys := make([]string, 0, length)
	for index := range length {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": project, "title": fmt.Sprintf("%s link %d", parent, index+1), "parent": parent, "force": true}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create link %d under %s: status=%d body=%s", index+1, parent, response.Code, response.Body.String())
		}
		parent = apitest.DecodeBody[model.Issue](t, response).Key
		keys = append(keys, parent)
	}
	return keys
}

func TestIssueCreateRefusesAParentPastTheDepthCap(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")
	root := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Root", "repo": "acme/gadgets"}, "alice"))
	keys := append([]string{root.Key}, createChain(t, handler, "CORE", root.Key, core.ParentDepthCapForTest)...)
	listed := map[string]displaymodel.IssueSummary{}
	for _, issue := range apitest.DecodeBody[[]displaymodel.IssueSummary](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=CORE", nil, "alice")) {
		listed[issue.Key] = issue
	}
	for _, depth := range []int{core.ParentDepthCapForTest - 1, core.ParentDepthCapForTest} {
		key := keys[depth]
		detail := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key, nil, "alice"))
		if detail.ResolvedRepo == nil || *detail.ResolvedRepo != "acme/gadgets" {
			t.Errorf("depth %d detail resolved_repo=%v, want the root's acme/gadgets", depth, detail.ResolvedRepo)
		}
		if row := listed[key]; row.ResolvedRepo == nil || *row.ResolvedRepo != "acme/gadgets" {
			t.Errorf("depth %d list row resolved_repo=%v, want acme/gadgets", depth, row.ResolvedRepo)
		}
		if created := apitest.LastIssueEventPayload(t, database, key); created["resolved_repo"] != "acme/gadgets" {
			t.Errorf("depth %d issue.created resolved_repo=%v, want acme/gadgets", depth, created["resolved_repo"])
		}
	}
	deeper := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "One link too deep", "parent": keys[core.ParentDepthCapForTest], "force": true}, "alice")
	if deeper.Code != http.StatusConflict || !strings.Contains(deeper.Body.String(), "PARENT_INPUT") || !strings.Contains(deeper.Body.String(), "at most 32 links") {
		t.Fatalf("create %d links below the root: status=%d body=%s, want 409 PARENT_INPUT naming the 32-link limit", core.ParentDepthCapForTest+1, deeper.Code, deeper.Body.String())
	}
}

func TestIssuePatchRefusesAReparentPastTheDepthCap(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "CORE", "name": "Core"}, "alice")
	top := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Top"}, "alice"))
	upper := append([]string{top.Key}, createChain(t, handler, "CORE", top.Key, 20)...)
	moved := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Moved", "force": true}, "alice"))
	createChain(t, handler, "CORE", moved.Key, 12)
	refused := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved.Key, map[string]any{"parent": upper[20]}, "alice")
	if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), "PARENT_INPUT") || !strings.Contains(refused.Body.String(), "at most 32 links") {
		t.Fatalf("move a 12-deep subtree 21 links below Top: status=%d body=%s, want 409 PARENT_INPUT naming the 32-link limit", refused.Code, refused.Body.String())
	}
	if accepted := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+moved.Key, map[string]any{"parent": upper[19]}, "alice"); accepted.Code != http.StatusOK {
		t.Fatalf("move a 12-deep subtree 20 links below Top, its deepest issue 32 links down: status=%d body=%s, want 200", accepted.Code, accepted.Body.String())
	}
}

func TestIssueParentRefusalPastTheCapSaysMoreThan32Links(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "LEG", "name": "Legacy"}, "alice")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'LEG-' || n, 'LEG', n, 'Legacy ' || n, case when n = 1 then null else 'LEG-' || (n - 1) end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, 41) n
		order by n;
		update projects set next_number = 42 where key = 'LEG'
	`); err != nil {
		t.Fatalf("insert a 41-issue chain: %v", err)
	}
	loose := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEG", "title": "Loose", "force": true}, "alice"))
	for name, response := range map[string]*httptest.ResponseRecorder{
		"create under LEG-41, 40 links down":     apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEG", "title": "Under", "parent": "LEG-41", "force": true}, "alice"),
		"move Loose under LEG-36, 35 links down": apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+loose.Key, map[string]any{"parent": "LEG-36"}, "alice"),
	} {
		body := response.Body.String()
		if response.Code != http.StatusConflict || !strings.Contains(body, "more than 32 links below its root") || strings.Contains(body, "33 links") {
			t.Errorf("%s: status=%d body=%s, want 409 saying more than 32 links and no bound's number", name, response.Code, body)
		}
	}
}

func TestIssueRepoWalkStopsAtTheDepthCap(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	apitest.CreateTestProject(t, handler, "DEEP")
	testserver.SetDefaultRepository(t, handler, "DEEP", "acme/widgets")
	const length = 2000
	seedStarted := time.Now()
	seedIssuesWithBatchedProjections(t, database, "DEEP", `
		insert into issues (key, project_key, number, title, parent_key, created_by, rank)
		select 'DEEP-' || n, 'DEEP', n, 'Deep ' || n, case when n = 1 then null else 'DEEP-' || (n - 1) end,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0')
		from generate_series(1, $1::int) n
		order by n
	`, length)
	t.Logf("seeded the %d-issue chain in %s", length, time.Since(seedStarted))
	var projected int
	if err := database.Pool.QueryRow(ctx, `
		select count(*)
		from issues i join issue_resolved r on r.issue_key = i.key
		where i.project_key = 'DEEP' and r.repo is null and r.repo_too_deep = (i.number > $1)
	`, core.ParentDepthCapForTest+1).Scan(&projected); err != nil {
		t.Fatalf("read the seeded repository projection: %v", err)
	}
	if projected != length {
		t.Fatalf("the seeded repository projection is correct for %d of %d issues", projected, length)
	}
	var steps int
	if err := database.Pool.QueryRow(ctx, `
		with recursive subjects as (select i.key from issues i where i.project_key = 'DEEP'),
		`+refs.IssueRepoTerms+`
		select count(*) from repo_chain`).Scan(&steps); err != nil {
		t.Fatalf("count the steps of the walk of %d issues: %v", length, err)
	}
	want := 0
	for below := range length {
		want += min(below, core.ParentDepthCapForTest) + 1
	}
	if steps != want {
		t.Fatalf("the walk of a %d-issue chain took %d steps, want %d: one per issue and one per link within %d links above it",
			length, steps, want, core.ParentDepthCapForTest)
	}
	started := time.Now()
	rows, err := database.Pool.Query(ctx, `
		with recursive subjects as (select i.key from issues i where i.project_key = 'DEEP'),
		`+refs.IssueRepoTerms+`
		select i.key, `+refs.IssueRepoColumns+` from issues i `+refs.IssueRepoJoin+` where i.project_key = 'DEEP'`)
	if err != nil {
		t.Fatalf("walk %d issues: %v", length, err)
	}
	defer rows.Close()
	resolved, refused := 0, 0
	for rows.Next() {
		var key string
		var repo core.RepoScanForTest
		if err := rows.Scan(append([]any{&key}, core.RepoScanTargetsForTest(&repo)...)...); err != nil {
			t.Fatalf("scan: %v", err)
		}
		if _, resolvedRepo, err := core.RepoScanResolveForTest(&repo, key); err != nil {
			if !strings.Contains(err.Error(), "deeper than 32 links") {
				t.Fatalf("%s: %v, want a refusal naming the 32-link limit", key, err)
			}
			refused++
		} else if resolvedRepo == nil || *resolvedRepo != "acme/widgets" {
			t.Fatalf("%s resolved_repo=%v, want the project's default acme/widgets", key, resolvedRepo)
		} else {
			resolved++
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("walk %d issues in a %d-link chain: %v", length, length-1, err)
	}
	t.Logf("walked %d issues of a %d-link chain in %s", length, length-1, time.Since(started))
	if resolved != core.ParentDepthCapForTest+1 || refused != length-core.ParentDepthCapForTest-1 {
		t.Fatalf("resolved %d and refused %d, want the %d issues within 32 links of the root resolved and the other %d refused", resolved, refused, core.ParentDepthCapForTest+1, length-core.ParentDepthCapForTest-1)
	}
	started = time.Now()
	if listed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues?project=DEEP", nil, "alice"); listed.Code != http.StatusInternalServerError {
		t.Fatalf("list a project with a chain past the cap: status=%d, want 500", listed.Code)
	}
	t.Logf("listed DEEP (refused) in %s", time.Since(started))
}

func seedIssuesWithBatchedProjections(t *testing.T, database *store.Store, project, statement string, args ...any) {
	t.Helper()
	ctx := t.Context()
	apitest.AccessWrite(t, database, "seed issues of "+project, func(tx pgx.Tx) error {
		return withIssueFixtureTriggers(ctx, tx, nil, func(exec func(string, ...any)) {
			exec(statement, args...)
			exec(`
				select priority_members_recompute(keys, null, false), issue_resolved_recompute(keys, false)
				from (select array_agg(key) as keys from issues where project_key = $1) seeded
			`, project)
		}, nil)
	})
}

func withIssueFixtureTriggers(ctx context.Context, tx pgx.Tx, extraTriggers []string, beforeRestore, afterRestore func(exec func(string, ...any))) error {
	triggers := append([]string{"issues_priority_members_insert", "issues_issue_resolved_insert"}, extraTriggers...)
	alterTriggers := func(action string) string {
		clause := action + " trigger "
		return "alter table issues " + clause + strings.Join(triggers, ", "+clause)
	}
	var err error
	exec := func(statement string, args ...any) {
		if err == nil {
			if _, err = tx.Exec(ctx, statement, args...); err != nil {
				err = fmt.Errorf("%.80s: %w", strings.TrimSpace(statement), err)
			}
		}
	}
	exec(alterTriggers("disable"))
	beforeRestore(exec)
	exec("set constraints all immediate; " + alterTriggers("enable"))
	if afterRestore != nil {
		afterRestore(exec)
	}
	return err
}

func TestIssueRepoRefusesToResolveALoopedParentChain(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")
	top := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Top"}, "alice"))
	below := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Below", "parent": top.Key, "force": true}, "alice"))
	if _, err := database.Pool.Exec(context.Background(), `update issues set parent_key = $1 where key = $2`, below.Key, top.Key); err != nil {
		t.Fatalf("loop the chain: %v", err)
	}
	for _, target := range []string{"/api/v1/issues/" + top.Key, "/api/v1/issues?project=CORE"} {
		if response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"); response.Code != http.StatusInternalServerError {
			t.Errorf("GET %s with a looped chain: status=%d body=%s, want 500", target, response.Code, response.Body.String())
		}
	}
}

func TestIssueRepoRidesTheClaimEvents(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "CORE")
	testserver.SetDefaultRepository(t, handler, "CORE", "acme/widgets")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Claimed"}, "alice"))
	for _, method := range []string{http.MethodPost, http.MethodDelete} {
		if response := apitest.DispatchRequest(t, handler, method, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{}, "alice"); response.Code != http.StatusOK {
			t.Fatalf("%s claim: status=%d body=%s", method, response.Code, response.Body.String())
		}
		payload := apitest.LastIssueEventPayload(t, database, issue.Key)
		if value, ok := payload["repo"]; !ok || value != nil || payload["resolved_repo"] != "acme/widgets" {
			t.Fatalf("%s claim event payload = %v, want repo null and resolved_repo acme/widgets", method, payload)
		}
	}
}

func TestIssueRepoIsRefusedOnAClosedIssue(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateTestProject(t, handler, "CORE")
	issue := apitest.DecodeBody[model.Issue](t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Done"}, "alice"))
	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}
	response := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"repo": "acme/widgets"}, "alice")
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "ISSUE_CLOSED") {
		t.Fatalf("set repo on a closed issue: status=%d body=%s, want 409 ISSUE_CLOSED", response.Code, response.Body.String())
	}
}
