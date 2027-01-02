//go:build testhooks

package issues_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/issuetree"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func TestNodeReadDescendantPlanIntegration(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TPLN")
	root := apitest.CreateAtCutIssue(t, handler, "TPLN", "Root plan", nil)
	child := apitest.CreateAtCutIssue(t, handler, "TPLN", "Child plan", map[string]any{"parent": root})
	grand := apitest.CreateAtCutIssue(t, handler, "TPLN", "Grandchild plan", map[string]any{"parent": child})
	closed := apitest.CreateAtCutIssue(t, handler, "TPLN", "Closed plan", map[string]any{"parent": root})
	waiting := apitest.CreateAtCutIssue(t, handler, "TPLN", "Earlier sibling", map[string]any{"parent": root})
	blocker := apitest.CreateAtCutIssue(t, handler, "TPLN", "Later sibling", map[string]any{"parent": root})
	testserver.CreateIssueDocument(t, handler, waiting, "plan.md", ":::plan_task{#waiting-task}\nWork after the blocker.\n:::\n")
	testserver.CreateIssueDocument(t, handler, blocker, "plan.md", ":::plan_task{#blocker-task}\nFinish the blocker first.\n:::\n")
	apitest.SeedExec(t, database, "place the waiting issue first in rank order", `update issues set rank=case when key=$1 then '0' else '1' end where key in ($1,$2)`, waiting, blocker)
	apitest.SeedExec(t, database, "make the earlier sibling wait for the later one", `insert into issue_links (issue_key,kind,target_key) values ($1,'blocked_by',$2)`, waiting, blocker)

	parentLink := func(issue, id string) string { return "dispatch://" + issue + "/artifact/plan-md#b-" + id }
	grandPlan := testserver.CreateIssueDocument(t, handler, grand, "plan.md", fmt.Sprintf(`:::plan_task{#same}
Grandchild's shared task.
:::

:::plan_task{#cycle-a needs=%q}
One end of the cycle.
:::

:::plan_task{#cycle-b needs=%q}
The other end of the cycle.
:::
`, parentLink(grand, "cycle-b"), parentLink(grand, "cycle-a")))
	childPlan := testserver.CreateIssueDocument(t, handler, child, "plan.md", `:::plan_task{#same}
Child's shared task.
:::

:::plan_task{#overtaken}
This branch of work is overtaken.
:::

:::plan_task{#overtaken-child}
A live child of the overtaken task.
:::

:::plan_task{#overtaken-grandchild}
A live grandchild of the overtaken task.
:::

:::plan_task{#open-sibling}
This sibling can still be scheduled.
:::
`)
	var rootWords strings.Builder
	rootWords.WriteString(`:::plan_task{#same}
Root's shared task.
:::

:::plan_role{#prober type="testing" model="test-model"}
Probe the Plan.
:::
`)
	for n := range 52 {
		fmt.Fprintf(&rootWords, "\n:::plan_task{#padding-%02d}\nIndependent task %d.\n:::\n", n, n)
	}
	rootPlan := testserver.CreateIssueDocument(t, handler, root, "plan.md", rootWords.String())
	closedPlan := testserver.CreateIssueDocument(t, handler, closed, "plan.md", ":::plan_task{#done-task}\nFinished descendant task.\n:::\n")
	apitest.SeedExec(t, database, "close the finished issue", `update issues set status='done',closed_at=statement_timestamp() where key=$1`, closed)
	rootRef := apitest.QmArtifactRefKey(t, database, rootPlan.ID)
	childRef := apitest.QmArtifactRefKey(t, database, childPlan.ID)
	grandRef := apitest.QmArtifactRefKey(t, database, grandPlan.ID)
	closedRef := apitest.QmArtifactRefKey(t, database, closedPlan.ID)
	apitest.SeedExec(t, database, "record two schema-24 cross-issue plan links", `
		insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at, created_version)
		values ('artifact', $1::uuid, 'same', 'needs', 'block', $2, now(), 1),
		       ('artifact', $3::uuid, 'same', 'needs', 'block', $4, now(), 1)`,
		rootPlan.ID, childRef+"#same", childPlan.ID, grandRef+"#same")
	apitest.SeedExec(t, database, "mark the superseded task overtaken", `update graph_nodes set state='overtaken' where kind='block' and id=$1`, childRef+"#overtaken")
	apitest.SeedExec(t, database, "place live tasks below the overtaken task in the indexed tree", `
		update document_blocks set parent_block_id=case block_id
			when 'overtaken-child' then 'overtaken' else 'overtaken-child' end
		where artifact_id=$1 and block_id in ('overtaken-child','overtaken-grandchild')`, childPlan.ID)

	type projectedNode struct {
		ID           string   `json:"id"`
		Issue        string   `json:"issue"`
		BlockID      string   `json:"block_id"`
		Supertag     string   `json:"supertag"`
		State        string   `json:"state"`
		PlanPosition *int     `json:"plan_position"`
		PlanStart    *int     `json:"plan_start"`
		PlanDone     *int     `json:"plan_done"`
		PlanCycle    []string `json:"plan_cycle"`
		Document     *struct {
			ArtifactID string `json:"artifact_id"`
			Version    int    `json:"version"`
		} `json:"document"`
	}
	type projectedPage struct {
		View   string                        `json:"view"`
		Nodes  []projectedNode               `json:"nodes"`
		Tuples []displaymodel.IssueTreeTuple `json:"tuples"`
		Cursor *string                       `json:"cursor"`
	}
	base := "/api/v2/issues/" + root + "/tree?"
	var all []projectedNode
	var needs []displaymodel.IssueTreeTuple
	var firstCursor string
	for _, trees := range []bool{false, true} {
		q := url.Values{"view": {"plan"}}
		var nodes []projectedNode
		var tuples []displaymodel.IssueTreeTuple
		for page := 0; ; page++ {
			if page >= 5 {
				t.Fatal("the fixture's Plan cursor did not end")
			}
			response := apitest.TreesRequest(t, handler, base+q.Encode(), trees)
			read := apitest.DecodeBody[projectedPage](t, response)
			if read.View != "plan" || len(read.Nodes) > issuetree.MaxChildren || response.Body.Len() > issuetree.MaxBytes {
				t.Fatalf("Plan page, trees=%v: view=%q rows=%d bytes=%d", trees, read.View, len(read.Nodes), response.Body.Len())
			}
			nodes = append(nodes, read.Nodes...)
			tuples = append(tuples, read.Tuples...)
			if !trees && page == 0 && read.Cursor != nil {
				firstCursor = *read.Cursor
			}
			if read.Cursor == nil {
				if page == 0 {
					t.Fatal("the Plan fixture has more than one page but returned no cursor")
				}
				break
			}
			q.Set("cursor", *read.Cursor)
		}
		if !trees {
			all, needs = nodes, tuples
		} else if !reflect.DeepEqual(all, nodes) || !reflect.DeepEqual(needs, tuples) {
			t.Fatal("display trees changed Plan membership, scheduling, document identity or pointers")
		}
	}
	byID := make(map[string]projectedNode, len(all))
	var shared []string
	for _, node := range all {
		if _, dup := byID[node.ID]; dup {
			t.Fatalf("Plan returned node %q twice", node.ID)
		}
		byID[node.ID] = node
		if node.BlockID == "same" {
			shared = append(shared, node.ID)
		}
	}
	wantShared := []string{grandRef + "#same", childRef + "#same", rootRef + "#same"}
	if !slices.Equal(shared, wantShared) {
		t.Fatalf("Plan's shared IDs are %v, want needs-first %v", shared, wantShared)
	}
	for n := 1; n < len(wantShared); n++ {
		from, to := wantShared[n], wantShared[n-1]
		if !slices.ContainsFunc(needs, func(link displaymodel.IssueTreeTuple) bool {
			return link.Kind == "needs" && link.From.ID == from && link.To.ID == to
		}) {
			t.Errorf("Plan omitted the cross-issue needs edge from %s to %s", from, to)
		}
	}
	for _, want := range []struct{ id, owner, doc string }{
		{wantShared[0], grand, grandPlan.ID}, {wantShared[1], child, childPlan.ID}, {wantShared[2], root, rootPlan.ID},
	} {
		node := byID[want.id]
		if node.Issue != want.owner || node.Document == nil || node.Document.ArtifactID != want.doc || node.Document.Version != 1 || node.PlanPosition == nil {
			t.Errorf("task %s lost its own issue, plan document, version or position: %+v", want.id, node)
		}
	}
	for _, key := range []string{child, grand} {
		node := byID[key]
		if node.PlanStart == nil || node.PlanDone == nil || *node.PlanStart >= *node.PlanDone {
			t.Errorf("issue %s does not have distinct ordered plan halves: %+v", key, node)
		}
	}
	cycle := []string{grandRef + "#cycle-a", grandRef + "#cycle-b"}
	for _, id := range cycle {
		node := byID[id]
		if !slices.Equal(node.PlanCycle, cycle) {
			t.Errorf("task %s cycle=%v, want %v", id, node.PlanCycle, cycle)
		}
	}
	for _, id := range []string{rootRef + "#prober", childRef + "#overtaken", childRef + "#overtaken-child", childRef + "#overtaken-grandchild", closedRef + "#done-task"} {
		node, found := byID[id]
		if !found || node.PlanPosition != nil {
			t.Errorf("Plan must keep %s without scheduling it: %+v", id, node)
		}
	}
	for _, blockID := range []string{"overtaken-child", "overtaken-grandchild"} {
		if node := byID[childRef+"#"+blockID]; node.State != "live" {
			t.Errorf("fixture task %s has state %q, want live", blockID, node.State)
		}
	}
	if sibling := byID[childRef+"#open-sibling"]; sibling.PlanPosition == nil {
		t.Error("the live sibling of the overtaken subtree must still be scheduled")
	}
	waitingStart, blockerDone := byID[waiting].PlanStart, byID[blocker].PlanDone
	if waitingStart == nil || blockerDone == nil || *waitingStart <= *blockerDone {
		t.Errorf("waiting issue must start after its blocker is done: waiting=%+v blocker=%+v", byID[waiting], byID[blocker])
	}

	served := httptest.NewServer(handler)
	t.Cleanup(served.Close)
	cli := apitest.RunDispatchCLI(t, served.URL, "read", "--issue", root, "--view", "plan")
	if cli.Code != 0 {
		t.Fatalf("read Plan from the CLI: %s", cli)
	}
	var wantTasks, gotTasks []string
	for _, node := range all {
		if node.BlockID != "" {
			wantTasks = append(wantTasks, node.Issue+" · "+node.BlockID)
		}
	}
	for line := range strings.SplitSeq(cli.Stdout, "\n") {
		before, after, ok := strings.Cut(line, " · ")
		if !ok {
			continue
		}
		_, owner, ok := strings.Cut(before, " ")
		if !ok || owner == "" {
			t.Fatalf("CLI has no owning issue on task line %q", line)
		}
		id := strings.FieldsFunc(after, func(r rune) bool { return r == ':' || r == ' ' })
		if len(id) == 0 {
			t.Fatalf("CLI has no block id on task line %q", line)
		}
		gotTasks = append(gotTasks, owner+" · "+id[0])
	}
	if !slices.Equal(gotTasks, wantTasks) {
		t.Errorf("CLI and HTTP task order differ:\nCLI  %v\nHTTP %v\n%s", gotTasks, wantTasks, cli)
	}
	for _, trees := range []bool{false, true} {
		for _, change := range []struct{ name, value string }{
			{"Reader", "another-reader"}, {"View", ""}, {"Snapshot", "another-snapshot"},
		} {
			var cursor issues.TreeCursorForTest
			data, err := base64.RawURLEncoding.DecodeString(firstCursor)
			if err != nil || json.Unmarshal(data, &cursor) != nil {
				t.Fatal("the Plan emitted an undecodable cursor")
			}
			switch change.name {
			case "Reader":
				cursor.Reader = change.value
			case "View":
				cursor.View = change.value
			case "Snapshot":
				cursor.Snapshot = change.value
			}
			at := base + url.Values{"view": {"plan"}, "cursor": {*issues.TreeCursorEncodeForTest(cursor, nil)}}.Encode()
			request := httptest.NewRequest(http.MethodGet, at, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			if trees {
				request.Header.Set("Dispatch-Trees", "1")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			t.Run(fmt.Sprintf("Plan cursor for another %s, trees=%v", change.name, trees), func(t *testing.T) {
				apitest.RequireRefused(t, response, http.StatusBadRequest, "INVALID_QUERY")
			})
		}
	}
}

func TestTreePlanRendersStoredTextBeforePageAdmission(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TPLT")
	const rootTitle = "The **root** plan's distinct parent title"
	const childTitle = "The **child** plan's distinct parent title"
	root := apitest.CreateAtCutIssue(t, handler, "TPLT", rootTitle, nil)
	child := apitest.CreateAtCutIssue(t, handler, "TPLT", childTitle, map[string]any{"parent": root})
	testserver.CreateIssueDocument(t, handler, child, "plan.md", ":::plan_task{#child-task}\nA **child** task.\n:::\n")
	var markdown strings.Builder
	markdown.WriteString("> :::plan_task{#quoted}\n> Read the note[^plan].\n> :::\n\n" +
		":::plan_role{#prober type=\"testing\" model=\"test-model\"}\nProbe the **Plan**.\n:::\n\n")
	for n := range 16 {
		fmt.Fprintf(&markdown, ":::plan_task{#large-%02d needs=\"dispatch://%s/artifact/plan-md#b-quoted\"}\nTask %d: %s\n:::\n\n",
			n, root, n, strings.Repeat("A **paragraph**. ", 900))
	}
	markdown.WriteString("[^plan]: The document's definition.\n")
	plan := testserver.CreateIssueDocument(t, handler, root, "plan.md", markdown.String())
	planRef := apitest.QmArtifactRefKey(t, database, plan.ID)
	path := "/api/v2/issues/" + root + "/tree?"
	var bareIDs []string
	var barePages int
	for _, trees := range []bool{false, true} {
		q := url.Values{"view": {"plan"}}
		var ids []string
		var pointers []displaymodel.IssueTreeTuple
		pages := 0
		firstPageParent, continuationParent := false, false
		for ; ; pages++ {
			if pages >= 20 {
				t.Fatal("the rendered Plan continuation did not end")
			}
			response := apitest.TreesRequest(t, handler, path+q.Encode(), trees)
			if response.Body.Len() > issuetree.MaxBytes {
				t.Fatalf("Plan page, trees=%v, has %d bytes above %d", trees, response.Body.Len(), issuetree.MaxBytes)
			}
			answer := apitest.DecodeBody[displaymodel.IssueTreeRead](t, response)
			pointers = append(pointers, answer.Tuples...)
			if len(answer.Nodes) > issuetree.MaxChildren {
				t.Fatalf("Plan page selects %d rows", len(answer.Nodes))
			}
			if !trees {
				apitest.RequireNoTrees(t, "the raw Plan", response)
			}
			pageIDs := make(map[string]bool, len(answer.Nodes))
			for _, node := range answer.Nodes {
				pageIDs[node.ID] = true
			}
			for _, node := range answer.Nodes {
				ids = append(ids, node.ID)
				if node.Parent != nil {
					var title string
					switch node.Parent.ID {
					case root:
						title = rootTitle
					case child:
						title = childTitle
					default:
						t.Fatalf("Plan node %s has unexpected parent %+v", node.ID, node.Parent)
					}
					if node.Parent.FirstLine != title {
						t.Errorf("Plan node %s parent first line = %q, want %q", node.ID, node.Parent.FirstLine, title)
					}
					if trees {
						firstPageParent = firstPageParent || pages == 0
						continuationParent = continuationParent || pages > 0 && !pageIDs[node.Parent.ID]
					}
				}
				if !trees {
					continue
				}
				if node.BlockID == "quoted" {
					apitest.RequireFootnotedTree(t, "the quoted Plan task", json.RawMessage(node.TextTree),
						&apitest.FootnotedReference{Label: "plan", Follows: "Read the note"}, "Read the note", ".")
				} else {
					words := node.Text
					if node.Kind == "block" {
						words = pmdoc.PieceMarkdown(words)
					}
					apitest.RequireTreeOf(t, node.ID, json.RawMessage(node.TextTree), words, pmdoc.DisplayLatest)
				}
				if node.Kind == "block" && (node.Document == nil || node.Document.Version != 1) {
					t.Errorf("Plan block %s lost its indexed document revision: %+v", node.ID, node.Document)
				}
			}
			if answer.Cursor == nil {
				break
			}
			q.Set("cursor", *answer.Cursor)
		}
		pages++
		if !trees {
			bareIDs, barePages = ids, pages
		} else if !slices.Equal(ids, bareIDs) || pages <= barePages {
			t.Fatalf("rendered Plan has %d pages with IDs %v; raw Plan has %d pages with IDs %v", pages, ids, barePages, bareIDs)
		}
		if len(ids) != 21 {
			t.Fatalf("Plan returned %d nodes, want two issues, a child task, a quoted task, a role and 16 large tasks", len(ids))
		}
		if trees && (!firstPageParent || !continuationParent) {
			t.Fatalf("Plan parent-title witnesses: first page=%v, continuation whose parent is absent=%v", firstPageParent, continuationParent)
		}
		for _, id := range []string{root, child, planRef + "#quoted", planRef + "#prober", planRef + "#large-15"} {
			if !slices.Contains(ids, id) {
				t.Errorf("Plan omits %s", id)
			}
		}
		for n := range 16 {
			id := fmt.Sprintf("%s#large-%02d", planRef, n)
			if !slices.ContainsFunc(pointers, func(link displaymodel.IssueTreeTuple) bool {
				return link.Kind == "needs" && link.From.ID == id && link.To.ID == planRef+"#quoted"
			}) {
				t.Errorf("Plan omits the dependency from %s to the quoted task", id)
			}
		}
		seen := map[string]bool{}
		for _, id := range ids {
			if seen[id] {
				t.Fatalf("Plan returns node %s twice", id)
			}
			seen[id] = true
		}
	}
}

func TestTreePlanRefusesUnindexedDocuments(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, handler, "TPLI")
	issue := apitest.CreateAtCutIssue(t, handler, "TPLI", "Plan waiting for its index", nil)
	const freshTask = ":::plan_task{#fresh-task}\nUse the indexed version.\n:::\n"
	plan := testserver.CreateIssueDocument(t, handler, issue, "plan.md", freshTask+"\n"+apitest.DeferralList(apitest.ItemsOverTheBlockBound, "note"))
	if indexed := apitest.BlockIndexVersion(t, database, plan.ID); indexed != nil {
		t.Fatalf("the fixture indexed version %d before reconciliation", *indexed)
	}
	path := "/api/v2/issues/" + issue + "/tree?view=plan"
	for _, trees := range []bool{false, true} {
		request := httptest.NewRequest(http.MethodGet, path, nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if trees {
			request.Header.Set("Dispatch-Trees", "1")
		}
		owed := httptest.NewRecorder()
		handler.ServeHTTP(owed, request)
		t.Run(fmt.Sprintf("unindexed Plan, trees=%v", trees), func(t *testing.T) {
			apitest.RequireRefused(t, owed, http.StatusConflict, "BLOCK_INDEX_OWED")
		})
		if owed.Header().Get("Retry-After") == "" {
			t.Errorf("unindexed Plan, trees=%v: no Retry-After", trees)
		}
	}
	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("reconcile Plan blocks: %v", err)
	}
	apitest.RequireIndexedAt(t, database, plan.ID, 1)
	answer, _ := issuestest.ReadAsAlice[displaymodel.IssueTreeRead](t, handler, path)
	if !slices.ContainsFunc(answer.Nodes, func(node displaymodel.IssueTreeNode) bool {
		return node.BlockID == "fresh-task" && node.PlanPosition != nil && node.Document != nil &&
			node.Document.ArtifactID == plan.ID && node.Document.Version == 1
	}) {
		t.Fatalf("Plan after reconciliation did not schedule the indexed task: %+v", answer.Nodes)
	}
}

func TestThePlanNamesTheServedDocumentWhoseIndexIsBehind(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, handler, "TPLS")
	const requirement = ":::requirement{#r1}\nThe log keeps every photo.\n:::\n"
	served := apitest.CreateSpecIssue(t, handler, "TPLS", requirement)
	issue := apitest.CreateAtCutIssue(t, handler, "TPLS", "Plan that serves the issue above it", map[string]any{"parent": served.Key})
	testserver.CreateIssueDocument(t, handler, issue, "plan.md", ":::plan_task{#t1 serves=\"dispatch://"+served.Key+"/spec#b-r1\"}\nKeep the photos.\n:::\n")
	path := "/api/v2/issues/" + issue + "/tree?view=plan"
	if answer, _ := issuestest.ReadAsAlice[displaymodel.IssueTreeRead](t, handler, path); answer.IndexOwed != nil {
		t.Fatalf("the Plan names documents with an index behind while every index is at its version: %s", apitest.AsJSON(t, answer.IndexOwed))
	}

	apitest.UploadDocument(t, handler, "/api/v1/issues/"+served.Key, "spec.md", requirement+"\n"+apitest.DeferralList(apitest.ItemsOverTheBlockBound, "note"))
	if indexed := apitest.BlockIndexVersion(t, database, served.PrimaryArtifactID); indexed != nil && *indexed > 1 {
		t.Fatalf("the upload indexed version %d of the spec, want it left to the pass", *indexed)
	}
	answer, _ := issuestest.ReadAsAlice[displaymodel.IssueTreeRead](t, handler, path)
	want := displaymodel.IndexOwed{Documents: []displaymodel.IndexOwedDocument{{ArtifactID: served.PrimaryArtifactID, Issue: served.Key, Slug: "spec"}}}
	if answer.IndexOwed == nil || !reflect.DeepEqual(*answer.IndexOwed, want) {
		t.Errorf("the Plan whose task serves a spec with its index behind names %s, want %s", apitest.AsJSON(t, answer.IndexOwed), apitest.AsJSON(t, want))
	}
}

func TestATreeBranchAtABlockOfAnOwedVersionAsksForARetry(t *testing.T) {
	t.Parallel()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Settle: time.Hour})
	apitest.CreateTestProject(t, handler, "TPLB")
	issue := apitest.CreateAtCutIssue(t, handler, "TPLB", "Notes waiting for their index", nil)
	other := apitest.CreateAtCutIssue(t, handler, "TPLB", "Another issue", nil)
	owing := func(issue, name string) (id, refKey string) {
		document := testserver.CreateIssueDocument(t, handler, issue, name,
			":::decision{#fresh}\nThe newest version decides.\n:::\n\n"+apitest.DeferralList(apitest.ItemsOverTheBlockBound, "note"))
		if indexed := apitest.BlockIndexVersion(t, database, document.ID); indexed != nil {
			t.Fatalf("the fixture indexed version %d of %s before reconciliation", *indexed, name)
		}
		return document.ID, document.RefKey
	}
	_, notes := owing(issue, "notes.md")
	retired, retiredKey := owing(issue, "retired.md")
	apitest.RetireTestDocument(t, database, retired)
	_, foreign := owing(other, "foreign.md")
	read := func(branch, login string) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/tree?branch="+url.QueryEscape(branch), nil, login)
	}
	for _, block := range []string{"#fresh", "#absent"} {
		if response := read(notes+block, "alice"); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"BLOCK_INDEX_OWED"`) ||
			response.Header().Get("Retry-After") == "" {
			t.Errorf("the branch at %s before reconciliation: status=%d, Retry-After=%q, body=%s; want retryable BLOCK_INDEX_OWED",
				block, response.Code, response.Header().Get("Retry-After"), response.Body)
		}
	}
	for what, branch := range map[string]string{
		"a block of a retired document":                      retiredKey + "#fresh",
		"a block of another issue's document owed its index": foreign + "#fresh",
	} {
		if response := read(branch, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("the branch at %s: status=%d body=%s, want 404", what, response.Code, response.Body)
		}
	}
	apitest.WithHiddenDocument(t, database, notes, func() {
		if response := read(notes+"#fresh", "bob"); response.Code != http.StatusNotFound {
			t.Errorf("the branch at a block that bob may not see: status=%d body=%s, want 404", response.Code, response.Body)
		}
	})
	testserver.ReconcileBlockIndexPass(t, deps)
	for block, want := range map[string]int{"#fresh": http.StatusOK, "#absent": http.StatusNotFound} {
		if response := read(notes+block, "alice"); response.Code != want {
			t.Errorf("the branch at %s after reconciliation: status=%d body=%s, want %d", block, response.Code, response.Body, want)
		}
	}
}
