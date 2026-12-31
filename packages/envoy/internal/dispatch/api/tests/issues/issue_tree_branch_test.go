//go:build testhooks

package issues_test

import (
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/issuestest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
)

type branchPageTestNode struct {
	ID             string            `json:"id"`
	Kind           string            `json:"kind"`
	BlockID        string            `json:"block_id"`
	ChildCount     *int              `json:"child_count"`
	ChildrenCursor *string           `json:"children_cursor"`
	Child          *model.IssueChild `json:"child"`
	Parent         *struct {
		ID string `json:"id"`
	} `json:"parent"`
}

type branchPageTestAnswer struct {
	Nodes          []branchPageTestNode `json:"nodes"`
	Cursor         *string              `json:"cursor"`
	Remaining      *int                 `json:"remaining"`
	CommentsBefore *string              `json:"comments_before"`
	Documents      struct {
		Spec *string `json:"spec"`
	} `json:"documents"`
	DocumentNodes []struct {
		ArtifactID string `json:"artifact_id"`
	} `json:"document_nodes"`
}

func TestTreeBranchPage(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRBR")
	issue := apitest.CreateAtCutIssue(t, handler, "TRBR", "Branch page test", map[string]any{
		"spec": ":::requirement{#parent}\nKeep all checks.\n:::\n",
	})
	var verification strings.Builder
	var wantChecks []string
	for n := range 60 {
		id := fmt.Sprintf("check-%02d", 59-n)
		verification.WriteString(apitest.CheckServing(id, "dispatch://"+issue+"/spec#b-parent"))
		verification.WriteByte('\n')
		wantChecks = append(wantChecks, id)
	}
	testserver.CreateIssueDocument(t, handler, issue, "verification.md", verification.String())
	coverage, _ := issuestest.ReadAsAlice[displaymodel.IssueCoverage](t, handler, "/api/v1/issues/"+issue+"/coverage")
	if got := apitest.RequirementOf(t, coverage, "parent").Checks; got != len(wantChecks) {
		t.Fatalf("fixture links %d checks to the requirement, want %d", got, len(wantChecks))
	}
	var wantComments []string
	for n := range 130 {
		comment := apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": fmt.Sprintf("Comment %03d.", n),
		}, "alice")
		wantComments = append(wantComments, comment.ID)
	}
	path := "/api/v2/issues/" + issue + "/tree"
	first, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path)
	if len(first.Nodes) == 0 || first.Nodes[0].Kind != "issue" || first.Nodes[0].ID != issue {
		t.Fatalf("first page did not start at issue %s: %+v", issue, first.Nodes)
	}
	root := first.Nodes[0]
	if root.ChildCount == nil || *root.ChildCount != 131 || root.ChildrenCursor == nil {
		t.Fatalf("root must count 130 comments and one requirement and name a cursor: %+v", root)
	}

	checkPageLimit := func(page branchPageTestAnswer) {
		t.Helper()
		children := make(map[string]int)
		for _, node := range page.Nodes {
			if node.ChildCount == nil {
				t.Errorf("node %s has no child_count", node.ID)
			}
			if node.Parent == nil {
				continue
			}
			children[node.Parent.ID]++
			if children[node.Parent.ID] > 50 {
				t.Fatalf("page contains more than 50 children of %s", node.Parent.ID)
			}
		}
	}
	branchURL := func(branch string, cursor *string) string {
		q := url.Values{"branch": {branch}}
		if cursor != nil {
			q.Set("cursor", *cursor)
		}
		return path + "?" + q.Encode()
	}
	checkPageLimit(first)
	var commentIDs, checkIDs []string
	var requirement branchPageTestNode
	var parentPage branchPageTestAnswer
	for from, page := 0, first; ; from++ {
		if from >= 3 {
			t.Fatal("root cursor did not finish after three pages")
		}
		checkPageLimit(page)
		for _, node := range page.Nodes {
			switch {
			case node.Kind == "comment" && node.Parent != nil && node.Parent.ID == issue:
				commentIDs = append(commentIDs, node.ID)
			case node.BlockID == "parent":
				requirement = node
				parentPage = page
			}
		}
		if from == 0 && len(commentIDs) != 50 {
			t.Fatalf("the first page holds %d direct comments, want 50", len(commentIDs))
		}
		if page.Cursor == nil {
			break
		}
		if from == 0 && *root.ChildrenCursor != *page.Cursor {
			t.Fatal("the root's child cursor differs from the page cursor")
		}
		page, _ = issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, branchURL(issue, page.Cursor))
	}
	if !slices.Equal(commentIDs, wantComments) {
		t.Fatalf("root paging changed comment membership or order: got %d IDs, want %d", len(commentIDs), len(wantComments))
	}
	if requirement.ChildCount == nil || *requirement.ChildCount != 60 || requirement.ChildrenCursor == nil {
		t.Fatalf("requirement must count all 60 checks and name its own cursor: %+v", requirement)
	}
	for _, node := range parentPage.Nodes {
		if node.Parent != nil && node.Parent.ID == requirement.ID {
			checkIDs = append(checkIDs, node.BlockID)
		}
	}
	if len(checkIDs) != 50 {
		t.Fatalf("requirement's first page holds %d checks, want 50", len(checkIDs))
	}
	tail, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, branchURL(requirement.ID, requirement.ChildrenCursor))
	checkPageLimit(tail)
	for _, node := range tail.Nodes {
		if node.Parent != nil && node.Parent.ID == requirement.ID {
			checkIDs = append(checkIDs, node.BlockID)
		}
	}
	if tail.Cursor != nil || tail.Remaining != nil || !slices.Equal(checkIDs, wantChecks) {
		t.Fatalf("check continuation changed membership/order or did not end: got %v", checkIDs)
	}
}

func TestEveryFormOfTheTreeOfNoIssueAnswersAsAHiddenIssuesDoes(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	before := time.Now().UTC().Format(threadpage.ActivityTime) + "," + uuid.NewString()
	for _, query := range []url.Values{
		{}, {"kind": {"issue"}}, {"view": {"plan"}}, {"branch": {"NOPE-404"}}, {"branch": {"no-such-node"}}, {"comments_before": {before}},
	} {
		form := "/tree?" + query.Encode()
		hidden := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/issues/"+f.Hidden.Issue+form, nil, apitest.SightOutsider)
		missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/NOPE-404"+form, nil, "alice")
		if hidden.Code != http.StatusNotFound || missing.Code != hidden.Code || missing.Body.String() != hidden.Body.String() {
			t.Errorf("%s answers a hidden issue %d %s and no issue %d %s; want the same not-found refusal",
				form, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
	}
	branch := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, "/api/v2/issues/"+f.Seen.Issue+"/tree?branch=no-such-node", nil, "alice")
	if code, _ := testserver.RefusalOf(t, branch); branch.Code != http.StatusNotFound || code != "NOT_FOUND" {
		t.Errorf("a branch the issue does not have answers %d %s, want 404 NOT_FOUND", branch.Code, branch.Body.String())
	}
}

func TestTreeProjectionsAccess(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	handler := f.Rig.Handler
	issuePath := "/api/v2/issues/" + f.Hidden.Issue
	treePath := issuePath + "/tree"
	for _, login := range []string{apitest.SightOutsider, apitest.SightRestricted} {
		issue := apitest.DispatchRequest(t, handler, http.MethodGet, issuePath, nil, login)
		tree := apitest.DispatchRequest(t, handler, http.MethodGet, treePath, nil, login)
		issueCode, _ := testserver.RefusalOf(t, issue)
		treeCode, _ := testserver.RefusalOf(t, tree)
		if issue.Code != http.StatusNotFound || tree.Code != issue.Code || treeCode != issueCode {
			t.Fatalf("%s reads private issue as %d %s, tree as %d %s; want matching not-found refusals",
				login, issue.Code, issue.Body.String(), tree.Code, tree.Body.String())
		}
	}
	seen := apitest.DispatchRequest(t, handler, http.MethodGet, treePath, nil, apitest.SightControl)
	if seen.Code != http.StatusOK {
		t.Fatalf("control member cannot read the private tree: %d %s", seen.Code, seen.Body.String())
	}

	comment := apitest.CreateThreadComment(t, handler, f.Seen.Issue, map[string]any{"body": "A visible comment."}, "alice")
	publicPath := "/api/v2/issues/" + f.Seen.Issue + "/tree"
	read := func(login string) branchPageTestAnswer {
		t.Helper()
		got := apitest.DispatchRequest(t, handler, http.MethodGet, publicPath, nil, login)
		if got.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s", publicPath, login, got.Code, got.Body.String())
		}
		answer := apitest.DecodeBody[branchPageTestAnswer](t, got)
		if len(answer.Nodes) == 0 || answer.Nodes[0].ID != f.Seen.Issue || answer.Nodes[0].ChildCount == nil {
			t.Fatalf("GET %s as %s returned no issue node with a count", publicPath, login)
		}
		return answer
	}
	hasComment := func(nodes []branchPageTestNode) bool {
		return slices.ContainsFunc(nodes, func(node branchPageTestNode) bool { return node.ID == comment.ID })
	}
	before := read(apitest.SightOutsider)
	if !hasComment(before.Nodes) {
		t.Fatal("the common reader did not see the comment before it became private")
	}
	apitest.SeedExec(t, f.Rig.Database, "reserve the comment for its author",
		`update graph_nodes set visibility = 'author' where kind = 'comment' and id = $1`, comment.ID)
	after := read(apitest.SightOutsider)
	control := read("alice")
	if hasComment(after.Nodes) || !hasComment(control.Nodes) ||
		*after.Nodes[0].ChildCount != *before.Nodes[0].ChildCount-1 {
		t.Fatalf("private comment must disappear for another reader, including from the count: before %d, after %d",
			*before.Nodes[0].ChildCount, *after.Nodes[0].ChildCount)
	}
	branch := publicPath + "?branch=" + url.QueryEscape(comment.ID)
	hidden := apitest.DispatchRequest(t, handler, http.MethodGet, branch, nil, apitest.SightOutsider)
	if hidden.Code != http.StatusNotFound || strings.Contains(hidden.Body.String(), comment.ID) {
		t.Fatalf("a private branch must answer as missing for another reader: %d %s", hidden.Code, hidden.Body.String())
	}
}

func TestTreeBranchPageUsesPrimarySpecAndOmitsRetiredDocuments(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRDC")
	issue := apitest.CreateAtCutIssue(t, handler, "TRDC", "Primary and retired documents",
		map[string]any{"spec": ":::requirement{#keep}\nKeep the primary specification.\n:::\n"})
	path := "/api/v2/issues/" + issue
	details, _ := issuestest.ReadAsAlice[struct {
		Artifacts []struct {
			ID      string `json:"id"`
			Primary bool   `json:"primary"`
		} `json:"artifacts"`
	}](t, handler, path)
	var primary string
	for _, artifact := range details.Artifacts {
		if artifact.Primary {
			primary = artifact.ID
		}
	}
	if primary == "" {
		t.Fatal("the issue read contains no primary document to compare with the tree")
	}
	document := apitest.EmptyDocument(t, handler, issue, "retired.md")
	holdsDocument := func(answer branchPageTestAnswer) bool {
		for _, doc := range answer.DocumentNodes {
			if doc.ArtifactID == document.ID {
				return true
			}
		}
		return false
	}
	before, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"/tree")
	if before.Documents.Spec == nil || *before.Documents.Spec != primary || !holdsDocument(before) {
		t.Fatalf("tree did not name the primary spec and other document: %+v", before)
	}
	apitest.RemovedDocument(t, handler, document.ID)
	after, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"/tree")
	if holdsDocument(after) || after.Documents.Spec == nil || *after.Documents.Spec != primary {
		t.Fatalf("tree must keep the primary spec but omit the retired document: %+v", after)
	}
}

func TestTreeChildIssueBranchPages(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRCH")
	root := apitest.CreateAtCutIssue(t, handler, "TRCH", "Parent", nil)
	var want []string
	for n := range 55 {
		want = append(want, apitest.CreateAtCutIssue(t, handler, "TRCH", fmt.Sprintf("Child %02d", n),
			map[string]any{"parent": root}))
	}
	slices.Sort(want)
	parent := want[53]
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+parent+"/claim", map[string]any{}, "alice")
	grandchild := apitest.CreateAtCutIssue(t, handler, "TRCH", "Grandchild", map[string]any{"parent": parent})
	path := "/api/v2/issues/" + root + "/tree"
	read := func(branch string, cursor *string) branchPageTestAnswer {
		t.Helper()
		q := url.Values{"kind": {"issue"}, "branch": {branch}}
		if cursor != nil {
			q.Set("cursor", *cursor)
		}
		answer, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"?"+q.Encode())
		return answer
	}
	direct := func(answer branchPageTestAnswer, parent string) []string {
		var ids []string
		for _, node := range answer.Nodes {
			if node.Kind == "issue" && node.Parent != nil && node.Parent.ID == parent {
				ids = append(ids, node.ID)
			}
		}
		return ids
	}
	first := read(root, nil)
	if got := direct(first, root); !slices.Equal(got, want[:20]) || first.Cursor == nil {
		t.Fatalf("first child page: got %v with cursor %v, want first 20 children and a cursor", got, first.Cursor)
	}
	middle := read(root, first.Cursor)
	if got := direct(middle, root); !slices.Equal(got, want[20:40]) || middle.Cursor == nil {
		t.Fatalf("second child page: got %v with cursor %v, want the next 20 children and a cursor", got, middle.Cursor)
	}
	tail := read(root, middle.Cursor)
	if got := direct(tail, root); !slices.Equal(got, want[40:]) || tail.Cursor != nil {
		t.Fatalf("final child page: got %v with cursor %v, want last 15 children", got, tail.Cursor)
	}
	for _, node := range tail.Nodes {
		if node.ID == parent && (node.Child == nil || node.Child.Claim == nil || node.Child.Claim.Actor.ID != "alice" || node.ChildCount == nil || *node.ChildCount != 1) {
			t.Fatalf("child %s must carry Alice's claim and one direct grandchild: %+v", parent, node)
		}
	}
	nested := read(parent, nil)
	if got := direct(nested, parent); !slices.Equal(got, []string{grandchild}) || nested.Cursor != nil {
		t.Fatalf("nested child read: got %v with cursor %v, want only %s", got, nested.Cursor, grandchild)
	}
}

func TestTreePlacesARegisteredKindByPartOfWithoutAWalkEdit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRPL")
	issue := apitest.CreateAtCutIssue(t, handler, "TRPL", "Generic placement", nil)
	const lens = "cd48a101-2899-4871-9d60-895eb8e5c52f"
	const risk = "4f449ea5-14d8-434c-8dcf-ec265801ae83"
	apitest.SeedExec(t, database, "store a lens and a risk", `
		insert into graph_nodes (kind,id,supertag,visibility,state,attributes,made_at,made_by,source_event,project_key)
		values ('lens',$1,'lens','project','live','{"text":"Inspect the plan"}',now(),'{"kind":"user","id":"alice"}',0,'TRPL'),
		       ('risk',$2,'risk','project','live','{"heading":"Unreviewed dependency"}',now(),'{"kind":"user","id":"alice"}',0,'TRPL')`,
		lens, risk)
	apitest.SeedExec(t, database, "place the lens and risk through part_of", `
		insert into graph_tuples (from_kind,from_id,kind,to_kind,to_id,at,who,source_event,asserted)
		values ('lens',$1,'part_of','issue',$2,now(),'{"kind":"user","id":"alice"}',0,true),
		       ('risk',$3,'part_of','lens',$1,now(),'{"kind":"user","id":"alice"}',0,true)`,
		lens, issue, risk)
	base := "/api/v2/issues/" + issue + "/tree"
	answer, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, base)
	if !slices.ContainsFunc(answer.Nodes, func(node branchPageTestNode) bool {
		return node.Kind == "lens" && node.ID == lens && node.ChildCount != nil && *node.ChildCount == 1
	}) {
		t.Fatalf("the tree did not place the lens and count its risk: %+v", answer.Nodes)
	}
	branch, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, base+"?branch="+url.QueryEscape(lens))
	if len(branch.Nodes) != 1 || branch.Nodes[0].Kind != "risk" || branch.Nodes[0].ID != risk ||
		branch.Nodes[0].Parent == nil || branch.Nodes[0].Parent.ID != lens {
		t.Fatalf("the lens branch did not return only the risk placed beneath it: %+v", branch.Nodes)
	}
}

func TestTreeEachSourceAnswersItsChildren(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRSR")
	issue := apitest.CreateAtCutIssue(t, handler, "TRSR", "Stored source edges", nil)
	base := "/api/v1/issues/" + issue
	notes := testserver.CreateIssueDocument(t, handler, issue, "working-notes.md",
		":::decision{#chosen}\nUse the indexed parent key.\n:::\n")
	ref := apitest.QmArtifactRefKey(t, database, notes.ID)
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, handler, http.MethodPost, base+"/asks",
		map[string]any{"question": "Which parent?"}, "alice"))
	discussion := apitest.CreateThreadComment(t, handler, issue,
		map[string]any{"body": "Use the visible parent.", "ask_id": ask.ID}, "alice")
	post := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, base+"/messages",
		map[string]any{"body": "Inspect the tree."}, "alice"))
	reply := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, handler, http.MethodPost, base+"/messages",
		map[string]any{"body": "The children match.", "in_reply_to": post.ID}, "alice"))
	for _, example := range []struct{ parent, id, kind string }{
		{ref, ref + "#chosen", "block"},
		{ask.ID, discussion.ID, "comment"},
		{post.ID, reply.ID, "message"},
	} {
		got, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler,
			"/api/v2/issues/"+issue+"/tree?branch="+url.QueryEscape(example.parent))
		if len(got.Nodes) != 1 || got.Nodes[0].ID != example.id || got.Nodes[0].Kind != example.kind ||
			got.Nodes[0].Parent == nil || got.Nodes[0].Parent.ID != example.parent {
			t.Errorf("branch %s did not answer its %s %s only: %+v", example.parent, example.kind, example.id, got.Nodes)
		}
	}
}

func TestTreeRootCommentWindows(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRWN")
	issue := apitest.CreateAtCutIssue(t, handler, "TRWN", "Two comment windows", nil)
	var want []string
	for n := range 255 {
		// Explicit UUIDs make the expected times and membership independent of tree sorting.
		want = append(want, fmt.Sprintf("00000000-0000-4000-8000-%012d", n))
	}
	apitest.SeedExec(t, database, "write 255 visible root comments in order", `
		insert into comments (id, issue_key, author, body, created_at)
		select id, $1, '{"kind":"user","id":"alice"}', 'Comment ' || n, statement_timestamp() + n * interval '1 second'
		from unnest($2::uuid[]) with ordinality as seq(id, n)`, issue, want)
	path := "/api/v2/issues/" + issue + "/tree"
	readWindow := func(before *string, expected []string) *string {
		t.Helper()
		params := make(url.Values)
		if before != nil {
			params.Set("comments_before", *before)
		}
		var got []string
		var previous *string
		for page := range 6 {
			now, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"?"+params.Encode())
			if page == 0 {
				previous = now.CommentsBefore
				if before == nil {
					apitest.SeedExec(t, database, "write a newer root between branch pages", `
						insert into comments (issue_key,author,body,created_at)
						select $1,'{"kind":"user","id":"alice"}','Newer comment',max(created_at)+interval '1 second'
						from comments where issue_key=$1`, issue)
				}
			}
			for _, node := range now.Nodes {
				if node.Kind == "comment" && node.Parent != nil && node.Parent.ID == issue {
					got = append(got, node.ID)
				}
			}
			if now.Cursor == nil {
				if !slices.Equal(got, expected) {
					t.Fatalf("comment window got %d roots (first %v), want %d roots (first %s)", len(got), got[:min(3, len(got))], len(expected), expected[0])
				}
				return previous
			}
			params.Set("cursor", *now.Cursor)
		}
		t.Fatal("comment window did not end within six pages")
		return nil
	}
	older := readWindow(nil, want[55:])
	if older == nil || !strings.HasSuffix(*older, ","+want[55]) {
		t.Fatalf("next comment window must start strictly before the oldest root of the first window: %v", older)
	}
	if next := readWindow(older, want[:55]); next != nil {
		t.Fatalf("the oldest window unexpectedly gives another continuation: %s", *next)
	}

	apitest.SeedExec(t, database, "delete all roots older than the issued cutoff", `
		update comments set deleted_at=statement_timestamp(), deleted_by='{"kind":"user","id":"alice"}'
		where issue_key=$1 and id=any($2::uuid[])`, issue, want[:55])
	query := url.Values{"comments_before": {*older}}
	empty, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"?"+query.Encode())
	if len(empty.Nodes) != 0 || empty.Cursor != nil || empty.Remaining != nil || empty.CommentsBefore != nil {
		t.Fatalf("an issued cutoff with no remaining visible roots must return an empty page: %+v", empty)
	}
	invalid := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?comments_before=not-a-cutoff", nil, "alice")
	code, _ := testserver.RefusalOf(t, invalid)
	if invalid.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
		t.Fatalf("a malformed cutoff must still be refused: %d %s", invalid.Code, invalid.Body.String())
	}
	for _, given := range []string{"branch=", "kind=", "cursor=", "comments_before="} {
		empty := apitest.DispatchRequest(t, handler, http.MethodGet, path+"?"+given, nil, "alice")
		if code, _ := testserver.RefusalOf(t, empty); empty.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
			t.Errorf("%s must be refused as an empty value: %d %s", given, empty.Code, empty.Body.String())
		}
	}
}

func TestTreeReplyContinuationFromOlderCommentWindow(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	apitest.CreateTestProject(t, handler, "TRRP")
	issue := apitest.CreateAtCutIssue(t, handler, "TRRP", "Older thread with replies", nil)
	parent := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The older thread."}, "alice")
	marker := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "The next thread."}, "alice")
	var want []string
	for n := range 55 {
		reply := apitest.CreateThreadComment(t, handler, issue, map[string]any{
			"body": fmt.Sprintf("Reply %02d", n), "reply_to": parent.ID,
		}, "alice")
		want = append(want, reply.ID)
	}
	path := "/api/v2/issues/" + issue + "/tree"
	markerParam := url.Values{"comments_before": {marker.CreatedAt.UTC().Format(threadpage.ActivityTime) + "," + marker.ID}}
	window, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"?"+markerParam.Encode())
	var cursor *string
	var shown []string
	for _, node := range window.Nodes {
		if node.ID == parent.ID {
			cursor = node.ChildrenCursor
		}
		if node.Parent != nil && node.Parent.ID == parent.ID {
			shown = append(shown, node.ID)
		}
	}
	if cursor == nil || !slices.Equal(shown, want[:50]) {
		t.Fatalf("the older thread must show its first 50 replies and its own branch cursor; got %d replies", len(shown))
	}
	params := url.Values{"branch": {parent.ID}, "cursor": {*cursor}}
	tail, _ := issuestest.ReadAsAlice[branchPageTestAnswer](t, handler, path+"?"+params.Encode())
	var got []string
	for _, node := range tail.Nodes {
		if node.Parent == nil || node.Parent.ID != parent.ID {
			t.Fatalf("reply continuation returned a node outside %s: %+v", parent.ID, node)
		}
		got = append(got, node.ID)
	}
	if !slices.Equal(got, want[50:]) || tail.Cursor != nil {
		t.Fatalf("the reply continuation changed membership or did not end: got %v, want %v", got, want[50:])
	}
}

func TestATreeCursorADeployedBuildIssuedIsTaken(t *testing.T) {
	t.Parallel()
	for name, issued := range map[string]struct {
		who    model.Actor
		reader string
	}{
		"a person":               {model.Actor{Kind: "user", ID: "alice"}, "05fe03c16337516e073abfaf44cfc070"},
		"a credential of nobody": {model.Actor{}, "879752336dd135e976a27c70c84f68e1"},
	} {
		cursor := issues.TreeCursorForTest{Issue: "TRBR-1", Branch: "b-1", Reader: issued.reader}
		if _, err := issues.ParseIssueTreeQueryForTest(issues.IssueTreeQueryForTest{Cursor: *issues.TreeCursorEncodeForTest(cursor)}, issued.who, "TRBR"); err != nil {
			t.Errorf("%s: a cursor a deployed build issued is refused: %v", name, err)
		}
	}
}
