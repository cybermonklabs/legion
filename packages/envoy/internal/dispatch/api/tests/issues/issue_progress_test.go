//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func wantNull(t *testing.T, what string, got *model.ProgressCount) {
	t.Helper()
	if got != nil {
		t.Fatalf("%s = %d/%d, want null", what, got.Done, got.Total)
	}
}

func seedUncountedSpec(t *testing.T, database *store.Store, project string, number int, markdown string) string {
	t.Helper()
	ctx := context.Background()
	key := fmt.Sprintf("%s-%d", project, number)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice') on conflict (key) do nothing`, project); err != nil {
		t.Fatalf("create project %s: %v", project, err)
	}
	if _, err := tx.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, $3, 'Uncounted', '{"kind":"user","id":"alice"}', 'U')
	`, key, project, number); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
	if _, err := tx.Exec(ctx, `
		with spec as (
			insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
			values ($1, $2, 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into artifact_versions (artifact_id, number, markdown, authors) select id, 1, $3, '[]' from spec
	`, key, project, markdown); err != nil {
		t.Fatalf("write the spec of %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return key
}

// The issue read carries the task counts of the spec seeded at creation, nested items included,
// and null for a spec with no task list; a spec with no task item at all counts the same as one
// never counted.
func TestIssueProgressCountsSeededSpecTasks(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	withTasks := apitest.CreateInteractionIssue(t, handler, "TEST", "With tasks",
		"Plan\n\n- [x] one\n- [ ] two\n  - [x] nested\n- plain item\n")
	progress := apitest.ProgressOf(t, handler, withTasks.Key)
	apitest.WantCount(t, "tasks", progress.Tasks, 2, 3)
	wantNull(t, "children", progress.Children)

	noTasks := apitest.CreateInteractionIssue(t, handler, "PLAIN", "No tasks", "Just prose.\n\n- a list\n- without boxes\n")
	progress = apitest.ProgressOf(t, handler, noTasks.Key)
	wantNull(t, "tasks", progress.Tasks)
	wantNull(t, "children", progress.Children)
}

// A document edit that ticks an item through `replace` with a leading checkbox sets the item's
// box instead of writing `[x]` as text, and the settlement that versions the edit recounts the
// issue; a `[x] ` written over a plain list item or a paragraph stays literal text.
func TestIssueProgressFollowsReplaceThatTicksAnItem(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Ticking", "- [ ] write it\n- [ ] test it\n\nA paragraph.\n\n- plain\n")
	apitest.WantCount(t, "tasks before", apitest.ProgressOf(t, handler, issue.Key).Tasks, 0, 2)

	edited := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{
			{"op": "replace", "find": "write it", "with": "[x] write it"},
			{"op": "replace", "find": "A paragraph.", "with": "[x] A paragraph."},
			{"op": "replace", "find": "plain", "with": "[x] plain"},
		},
		"actor": apitest.SessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("tick item: status=%d body=%s", edited.Code, edited.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 2)
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK {
		t.Fatalf("read text: status=%d body=%s", text.Code, text.Body.String())
	}
	const want = "- [x] write it\n- [ ] test it\n\n[x] A paragraph.\n\n- \\[x] plain\n"
	if got := apitest.DecodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, text).Markdown; got != want {
		t.Fatalf("document after the tick = %q, want %q", got, want)
	}
	apitest.WantCount(t, "tasks after the tick", apitest.ProgressOf(t, handler, issue.Key).Tasks, 1, 2)

	unticked := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "write it", "with": "[ ] write it again"}},
		"actor": apitest.SessionActor(),
	})
	if unticked.Code != http.StatusOK {
		t.Fatalf("untick item: status=%d body=%s", unticked.Code, unticked.Body.String())
	}
	apitest.WaitForArtifactVersion(t, handler, issue.PrimaryArtifactID, 3)
	apitest.WantCount(t, "tasks after the untick", apitest.ProgressOf(t, handler, issue.Key).Tasks, 0, 2)

	for _, with := range []string{"[x] ", "[ ]\t", "[x]   "} {
		refused := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops":   []map[string]string{{"op": "replace", "find": "write it again", "with": with}},
			"actor": apitest.SessionActor(),
		})
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_OP"`) || !strings.Contains(refused.Body.String(), "leaves it no text") {
			t.Fatalf("with %q: status=%d body=%s, want 400 INVALID_OP naming the emptied item", with, refused.Code, refused.Body.String())
		}
	}
	apitest.WantCount(t, "tasks after the refusals", apitest.ProgressOf(t, handler, issue.Key).Tasks, 0, 2)
}

// An upload that replaces the spec recounts the issue in the upload's own transaction.
func TestIssueProgressFollowsSpecUpload(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Uploaded", "- [ ] one\n")
	apitest.WantCount(t, "tasks before", apitest.ProgressOf(t, handler, issue.Key).Tasks, 0, 1)
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "- [x] one\n- [x] two\n- [ ] three\n",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	apitest.WantCount(t, "tasks after the upload", apitest.ProgressOf(t, handler, issue.Key).Tasks, 2, 3)

	cleared := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "No more tasks.\n",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if cleared.Code != http.StatusCreated && cleared.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", cleared.Code, cleared.Body.String())
	}
	wantNull(t, "tasks after the list is removed", apitest.ProgressOf(t, handler, issue.Key).Tasks)
}

// Children progress counts an issue's direct children, every status, done being status done,
// and follows a child's status at once; a grandchild counts toward its parent alone. The list,
// the page and the pinned list carry the same object.
func TestIssueProgressCountsDirectChildren(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	root := apitest.CreateInteractionIssue(t, handler, "TEST", "Root", "- [ ] root task\n")
	createChild := func(title, parent string) string {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": "TEST", "title": title, "parent": parent,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[struct {
			Key string `json:"key"`
		}](t, response).Key
	}
	first := createChild("First child", root.Key)
	second := createChild("Second child", root.Key)
	createChild("Grandchild", first)
	if patched := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+second, map[string]any{"status": "icebox"}, "alice"); patched.Code != http.StatusOK {
		t.Fatalf("icebox second child: status=%d body=%s", patched.Code, patched.Body.String())
	}

	progress := apitest.ProgressOf(t, handler, root.Key)
	apitest.WantCount(t, "root tasks", progress.Tasks, 0, 1)
	apitest.WantCount(t, "root children", progress.Children, 0, 2)
	apitest.WantCount(t, "first child's children", apitest.ProgressOf(t, handler, first).Children, 0, 1)
	wantNull(t, "second child's children", apitest.ProgressOf(t, handler, second).Children)

	if closed := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+first, map[string]any{"status": "done"}, "alice"); closed.Code != http.StatusOK {
		t.Fatalf("close first child: status=%d body=%s", closed.Code, closed.Body.String())
	}
	apitest.WantCount(t, "root children after a close", apitest.ProgressOf(t, handler, root.Key).Children, 1, 2)

	if pinned := apitest.DispatchRequest(t, handler, http.MethodPut, "/api/v1/me/issues/"+root.Key+"/state", map[string]bool{"pinned": true}, "alice"); pinned.Code != http.StatusOK {
		t.Fatalf("pin root: status=%d body=%s", pinned.Code, pinned.Body.String())
	}
	for _, target := range []string{
		"/api/v1/issues?project=TEST",
		"/api/v1/issues?project=TEST&limit=10",
		"/api/v1/issues?pinned=true",
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		var rows []displaymodel.IssueSummary
		if target == "/api/v1/issues?project=TEST&limit=10" {
			rows = apitest.DecodeBody[displaymodel.IssueSummaryPage](t, response).Issues
		} else {
			rows = apitest.DecodeBody[[]displaymodel.IssueSummary](t, response)
		}
		found := false
		for _, row := range rows {
			if row.Key != root.Key {
				continue
			}
			found = true
			apitest.WantCount(t, target+" root tasks", row.Progress.Tasks, 0, 1)
			apitest.WantCount(t, target+" root children", row.Progress.Children, 1, 2)
		}
		if !found {
			t.Fatalf("GET %s: root %s missing from %d rows", target, root.Key, len(rows))
		}
	}
}

func TestIssueProgressCountsOnlyTheChildrenThatItsReaderSees(t *testing.T) {
	t.Parallel()
	handler, database, settle := issuestest.NewIssueAtCutServer(t)
	for _, key := range []string{"PROPUB", "PROSEC"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}, "alice")
	}
	issue := func(project, title, parent string) string {
		fields := map[string]any{"project": project, "title": title}
		if parent != "" {
			fields["parent"] = parent
		}
		return apitest.AsOfIssue(t, handler, fields).Key
	}
	finish := func(key string) {
		apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, "alice")
	}
	const priority = "counted-children"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/priorities", map[string]any{"id": priority, "title": "Counted children"}, "alice")
	top := issue("PROPUB", "The issue that is read", "")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/issues/"+top, map[string]any{"advances": []string{priority}}, "alice")
	visible := issue("PROPUB", "A visible child", top)
	issue("PROPUB", "Another visible child", top)
	hidden := issue("PROSEC", "A hidden child", top)
	issue("PROSEC", "Another hidden child", top)
	hiddenOnly := issue("PROPUB", "An issue whose one child is hidden", "")
	issue("PROSEC", "Its hidden child", hiddenOnly)
	finish(hidden)
	apitest.SeedExec(t, database, "the hidden children's project is made private",
		`update projects set owner = 'alice', visibility = 'private' where key = 'PROSEC'`)
	cut := apitest.CutAfterSettling(t, database, settle)
	finish(visible)
	settle()

	counts := func(login, target, key string) string {
		t.Helper()
		answer := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, login)
		if answer.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", target, login, answer.Code, answer.Body)
		}
		type row struct {
			Key      string              `json:"key"`
			Progress model.IssueProgress `json:"progress"`
		}
		var rows []row
		switch body := answer.Body.Bytes(); {
		case strings.Contains(target, "/issues/"):
			rows = []row{apitest.DecodeBody[row](t, answer)}
		case strings.Contains(target, "limit="):
			rows = apitest.DecodeBody[struct {
				Issues []row `json:"issues"`
			}](t, answer).Issues
		case strings.HasPrefix(target, "/api/v2/"):
			rows = apitest.DecodeBody[struct {
				Items []row `json:"items"`
			}](t, answer).Items
		default:
			if err := json.Unmarshal(body, &rows); err != nil {
				t.Fatalf("GET %s as %s: %v: %s", target, login, err, body)
			}
		}
		for _, listed := range rows {
			if listed.Key != key {
				continue
			}
			if listed.Progress.Children == nil {
				return "none"
			}
			return fmt.Sprintf("%d/%d", listed.Progress.Children.Done, listed.Progress.Children.Total)
		}
		t.Fatalf("GET %s as %s does not answer %s: %s", target, login, key, answer.Body)
		return ""
	}
	require := func(target, key, outsider, member string) {
		t.Helper()
		for login, want := range map[string]string{"bob": outsider, "alice": member} {
			if got := counts(login, target, key); got != want {
				t.Errorf("GET %s answers %s the children %s of %s, want %s", target, login, got, key, want)
			}
		}
	}
	lists := []string{"/api/v1/issues?project=PROPUB", "/api/v1/issues?project=PROPUB&limit=50"}
	priorityPage := "/api/v1/issues?advances=" + priority + "&limit=50"
	require(priorityPage, top, "1/2", "2/4")
	for _, list := range append(lists, "/api/v2/issues?project=PROPUB") {
		require(list, top, "1/2", "2/4")
		require(list, hiddenOnly, "none", "0/1")
	}
	for key, want := range map[string][2]string{top: {"1/2", "2/4"}, hiddenOnly: {"none", "0/1"}} {
		require("/api/v1/issues/"+key, key, want[0], want[1])
		require("/api/v2/issues/"+key+"?include=progress", key, want[0], want[1])
	}
	for _, target := range append(lists, priorityPage, "/api/v2/issues?project=PROPUB", "/api/v1/issues/"+top, "/api/v2/issues/"+top+"?include=progress") {
		require(testserver.WithAsOf(t, target, cut), top, "0/2", "1/4")
	}
}

// The reconciliation counts the spec of every issue owed its count whose stored count is not its
// latest version's: never counted (an issue a build that records no count wrote, as the migration
// that seeds the owed table finds every row the count columns' migration left), or versioned by
// a server that wrote no count (the task a deploy replaces); each such write owes its issue at its
// commit. It leaves current rows alone and finds nothing on a second pass.
func TestIssueProgressReconciliationCountsDriftedIssues(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	counted := apitest.CreateInteractionIssue(t, handler, "TEST", "Counted", "- [x] a\n- [ ] b\n")
	uncounted := seedUncountedSpec(t, database, "SECOND", 1, "- [x] c\n- [x] d\n- [ ] e\n")
	empty := seedUncountedSpec(t, database, "THIRD", 1, "prose\n")
	stale := apitest.CreateInteractionIssue(t, handler, "FOURTH", "Stale", "- [ ] one\n")
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors, doc_update_version)
		values ($1::uuid, 2, '- [x] one' || chr(10) || '- [x] two' || chr(10) || '- [ ] three' || chr(10), '[]',
		        coalesce((select max(version) from doc_updates where artifact_id = $1::uuid), 0))
	`, stale.PrimaryArtifactID); err != nil {
		t.Fatalf("write a version the old task left uncounted: %v", err)
	}
	wantNull(t, "uncounted tasks before the pass", apitest.ProgressOf(t, handler, uncounted).Tasks)
	apitest.WantCount(t, "stale tasks before the pass", apitest.ProgressOf(t, handler, stale.Key).Tasks, 0, 1)

	issuestest.ReconcileTaskProgress(t, deps.Docs.(*docs.Service))

	apitest.WantCount(t, "counted", apitest.ProgressOf(t, handler, counted.Key).Tasks, 1, 2)
	apitest.WantCount(t, "uncounted", apitest.ProgressOf(t, handler, uncounted).Tasks, 2, 3)
	wantNull(t, "empty", apitest.ProgressOf(t, handler, empty).Tasks)
	apitest.WantCount(t, "stale, recounted from version 2", apitest.ProgressOf(t, handler, stale.Key).Tasks, 2, 3)
	var remaining int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues i where `+docs.TaskProgressDrift).Scan(&remaining); err != nil {
		t.Fatalf("count drift: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("drifted issues after the pass = %d, want 0", remaining)
	}
	issuestest.ReconcileTaskProgress(t, deps.Docs.(*docs.Service))
	apitest.WantCount(t, "uncounted after a second pass", apitest.ProgressOf(t, handler, uncounted).Tasks, 2, 3)
}

// A pass drains a backlog wider than one batch: the first start after the deploy finds every
// issue owed, and more than taskProgressBatch of them must not wait for a later pass per fifty.
func TestIssueProgressReconciliationDrainsMoreThanOneBatch(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	ctx := context.Background()
	const issues = 60
	keys := make([]string, 0, issues)
	for index := range issues {
		keys = append(keys, seedUncountedSpec(t, database, "MANY", index+1, "- [x] one\n- [ ] two\n"))
	}
	var drifted int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = 'MANY' and tasks_version is null`).Scan(&drifted); err != nil {
		t.Fatalf("count cleared rows: %v", err)
	}
	if drifted != issues {
		t.Fatalf("cleared rows = %d, want %d", drifted, issues)
	}

	issuestest.ReconcileTaskProgress(t, deps.Docs.(*docs.Service))

	var remaining int
	if err := database.Pool.QueryRow(ctx, `select count(*) from issues where project_key = 'MANY' and tasks_version is null`).Scan(&remaining); err != nil {
		t.Fatalf("count remaining: %v", err)
	}
	if remaining != 0 {
		t.Fatalf("uncounted issues after one pass = %d of %d, want 0: a full batch must not end the pass", remaining, issues)
	}
	apitest.WantCount(t, "first issue", apitest.ProgressOf(t, handler, keys[0]).Tasks, 1, 2)
	apitest.WantCount(t, "last issue", apitest.ProgressOf(t, handler, keys[issues-1]).Tasks, 1, 2)
}

// A read at a cut counts the spec's version at the cut again whenever the stored count names a
// later version, whatever the stamp of that later version says: the stamp table is read as it
// stands now, and a stamp vouches for the count of the version it names
// alone. The present read and list give the count the upload stored and stamped of the spec's
// version after the cut; the read and list at the cut give the count of the version at the cut,
// which is not zero and differs from it.
func TestIssueProgressAtAnEarlierCutCountsItsVersionWhateverALaterStampSays(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	ctx := context.Background()
	settle := func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	}
	const project = "CUTP"
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": "Progress at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{
		"project": project, "title": "Counted at the cut", "spec": "- [x] one\n- [ ] two\n",
	})
	settle()
	var versionAtCut int
	if err := database.Pool.QueryRow(ctx, `select tasks_version from issues where key = $1`, issue.Key).Scan(&versionAtCut); err != nil {
		t.Fatalf("read the count's version before the cut: %v", err)
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "spec.md", "content": "- [x] one\n- [x] two\n- [x] three\n- [ ] four\n",
		"precondition": apitest.UploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if uploaded.Code != http.StatusCreated && uploaded.Code != http.StatusOK {
		t.Fatalf("upload spec: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	settle()

	var counted, stamped int
	var rule string
	var drifted bool
	if err := database.Pool.QueryRow(ctx, `
		select i.tasks_version, r.counted_version, r.rule, `+docs.TaskProgressDrift+`
		from issues i join issue_task_progress_rules r on r.issue_key = i.key
		where i.key = $1
	`, issue.Key).Scan(&counted, &stamped, &rule, &drifted); err != nil {
		t.Fatalf("read the stored count's stamp: %v", err)
	}
	if counted <= versionAtCut || stamped != counted || rule != docs.TaskProgressRule || drifted {
		t.Fatalf("the stored count names version %d, stamped %d by rule %q (drift %t); want a version past the cut's %d, stamped with it by %q and current",
			counted, stamped, rule, drifted, versionAtCut, docs.TaskProgressRule)
	}

	apitest.WantCount(t, "the present read", apitest.ProgressOf(t, handler, issue.Key).Tasks, 3, 4)
	apitest.WantCount(t, "the present list", issuestest.ListedTasks(t, handler, "/api/v1/issues?project="+project, issue.Key), 3, 4)
	atCut := apitest.DispatchRequest(t, handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/issues/"+issue.Key, cut), nil, "alice")
	if atCut.Code != http.StatusOK {
		t.Fatalf("the issue read at the cut: status=%d body=%s", atCut.Code, atCut.Body.String())
	}
	apitest.WantCount(t, "the read at the cut", apitest.DecodeBody[struct {
		Progress model.IssueProgress `json:"progress"`
	}](t, atCut).Progress.Tasks, 1, 2)
	apitest.WantCount(t, "the list at the cut", issuestest.ListedTasks(t, handler, testserver.WithAsOf(t, "/api/v1/issues?project="+project, cut), issue.Key), 1, 2)
}
