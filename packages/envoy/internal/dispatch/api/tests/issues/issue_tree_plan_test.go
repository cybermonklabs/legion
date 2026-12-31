//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
		insert into block_refs (artifact_id, block_id, from_node, to_kind, to_id, kind, created_version)
		values ($1::uuid, 'same', $2, 'block', $3, 'needs', 1),
		       ($4::uuid, 'same', $3, 'block', $5, 'needs', 1)`,
		rootPlan.ID, rootRef+"#same", childRef+"#same", childPlan.ID, grandRef+"#same")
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
	q := url.Values{"view": {"plan"}}
	var all []projectedNode
	var needs []displaymodel.IssueTreeTuple
	for page := 0; ; page++ {
		if page >= 5 {
			t.Fatal("the fixture's Plan cursor did not end")
		}
		read, _ := readAsAlice[projectedPage](t, handler, base+q.Encode())
		if read.View != "plan" {
			t.Fatalf("tree returned the wrong view: %q", read.View)
		}
		all = append(all, read.Nodes...)
		needs = append(needs, read.Tuples...)
		if read.Cursor == nil {
			if page == 0 {
				t.Fatal("the Plan fixture has more than one page but returned no cursor")
			}
			break
		}
		q.Set("cursor", *read.Cursor)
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
	owed := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	if owed.Code != http.StatusConflict || !strings.Contains(owed.Body.String(), `"code":"BLOCK_INDEX_OWED"`) || owed.Header().Get("Retry-After") == "" {
		t.Errorf("Plan before reconciliation: status=%d, Retry-After=%q, body=%s; want retryable BLOCK_INDEX_OWED",
			owed.Code, owed.Header().Get("Retry-After"), owed.Body)
	}
	if _, err := deps.Docs.(*docs.Service).ReconcileBlockIndex(t.Context(), docs.BlockIndexCursors{}, nil); err != nil {
		t.Fatalf("reconcile Plan blocks: %v", err)
	}
	apitest.RequireIndexedAt(t, database, plan.ID, 1)
	answer, _ := readAsAlice[displaymodel.IssueTreeRead](t, handler, path)
	if !slices.ContainsFunc(answer.Nodes, func(node displaymodel.IssueTreeNode) bool {
		return node.BlockID == "fresh-task" && node.PlanPosition != nil && node.Document != nil &&
			node.Document.ArtifactID == plan.ID && node.Document.Version == 1
	}) {
		t.Fatalf("Plan after reconciliation did not schedule the indexed task: %+v", answer.Nodes)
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
