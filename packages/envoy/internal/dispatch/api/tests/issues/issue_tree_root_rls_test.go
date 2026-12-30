//go:build testhooks

package issues_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/threadpage"
)

func requireTreeSnapshotViewerReads(t *testing.T, census *apitest.RouteViewerCensus, attempts int) {
	t.Helper()
	ordinary, snapshots := census.Resolutions()
	if ordinary != attempts || len(snapshots) == 0 {
		t.Fatalf("tree resolved %d ordinary viewers across %d content snapshots, want %d, one for each attempt, and a content snapshot", ordinary, len(snapshots), attempts)
	}
	for index, reads := range snapshots {
		if reads != 1 {
			t.Errorf("tree snapshot %d of %d resolved its viewer %d times, want once at its boundary", index+1, len(snapshots), reads)
		}
	}
}

func requireTreeRootMissing(t *testing.T, got, missing *httptest.ResponseRecorder) {
	t.Helper()
	if code, _ := testserver.RefusalOf(t, got); got.Code != http.StatusNotFound || code != "ISSUE_NOT_FOUND" {
		t.Fatalf("unreadable tree root: %d %s, want 404 ISSUE_NOT_FOUND", got.Code, got.Body.String())
	}
	if got.Code != missing.Code || got.Body.String() != missing.Body.String() {
		t.Errorf("unreadable tree root answered %d %s; missing root answered %d %s", got.Code, got.Body.String(), missing.Code, missing.Body.String())
	}
	for _, name := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified", "Location", "Retry-After", "WWW-Authenticate", "Vary"} {
		if !slices.Equal(got.Header().Values(name), missing.Header().Values(name)) {
			t.Errorf("unreadable tree root header %s = %q, missing root = %q", name, got.Header().Values(name), missing.Header().Values(name))
		}
	}
}

func TestIssueTreeContentSnapshotsRequireReadableRoots(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: multitracer.New(hook, apitest.RouteViewerTracer{})})
	apitest.SeedSnapshotReader(t, rig.Database)
	root := rig.Issue(t, apitest.PrivateTestProject, "Root requiring current access", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Child of the protected root", map[string]any{"parent": root})
	grandchild := rig.Issue(t, apitest.PrivateTestProject, "Grandchild of the protected root", map[string]any{"parent": child})
	comment := apitest.CreateThreadComment(t, rig.Handler, root, map[string]any{"body": "Root comment"}, apitest.BrokerTestPerson)
	reply := apitest.CreateThreadComment(t, rig.Handler, root, map[string]any{"body": "Comment reply", "reply_to": comment.ID}, apitest.BrokerTestPerson)
	marker := apitest.CreateThreadComment(t, rig.Handler, root, map[string]any{"body": "Comment window boundary"}, apitest.BrokerTestPerson)
	message := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+root+"/messages", map[string]any{"body": "Conversation parent"}, apitest.BrokerTestPerson))
	messageReply := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+root+"/messages", map[string]any{"body": "Conversation reply", "in_reply_to": message.ID}, apitest.BrokerTestPerson))
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+root+"/asks", map[string]any{"question": "Which branch is readable?"}, apitest.BrokerTestPerson))
	askComment := apitest.CreateThreadComment(t, rig.Handler, root, map[string]any{"body": "Ask discussion", "ask_id": ask.ID}, apitest.BrokerTestPerson)
	plan := testserver.CreateIssueDocument(t, rig.Handler, root, "plan.md", ":::plan_task{#root-task}\nRead only a currently authorized root.\n:::\n")
	planTask := apitest.QmArtifactRefKey(t, rig.Database, plan.ID) + "#root-task"
	padding := make([]string, 51)
	for index := range padding {
		padding[index] = fmt.Sprintf("00000000-0000-4000-8000-%012d", index)
	}
	apitest.SeedExec(t, rig.Database, "root comments spanning two tree pages", `
		insert into comments (id, issue_key, author, body, created_at)
		select id, $1, '{"kind":"user","id":"alice"}', 'Paged root comment ' || n, $3::timestamptz + n * interval '1 second'
		from unnest($2::uuid[]) with ordinality as seq(id, n)`, root, padding, marker.CreatedAt)
	testserver.AwaitBackgroundWrites(t, rig.Served)

	read := func(login, key string, query url.Values) (*httptest.ResponseRecorder, *apitest.RouteViewerCensus) {
		t.Helper()
		census := &apitest.RouteViewerCensus{}
		request := apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/tree?"+query.Encode(), nil, login)
		request = request.WithContext(context.WithValue(request.Context(), apitest.RouteViewerCensusKey{}, census))
		return rig.Serve(request), census
	}
	first, _ := read(apitest.SnapshotReader, root, nil)
	apitest.RequireTaken(t, "reader's first tree page", first, http.StatusOK)
	readerCursor := apitest.DecodeBody[branchPageTestAnswer](t, first).Cursor
	if readerCursor == nil {
		t.Fatal("the root comments did not produce a reader continuation")
	}

	for _, test := range []struct {
		name  string
		query url.Values
		want  string
	}{
		{name: "first page", want: root},
		{name: "explicit root", query: url.Values{"branch": {root}}, want: comment.ID},
		{name: "comment branch", query: url.Values{"branch": {comment.ID}}, want: reply.ID},
		{name: "ask branch", query: url.Values{"branch": {ask.ID}}, want: askComment.ID},
		{name: "conversation branch", query: url.Values{"branch": {message.ID}}, want: messageReply.ID},
		{name: "older comments", query: url.Values{"comments_before": {marker.CreatedAt.UTC().Format(threadpage.ActivityTime) + "," + marker.ID}}, want: comment.ID},
		{name: "plan", query: url.Values{"view": {"plan"}}, want: planTask},
		{name: "child issues", query: url.Values{"kind": {"issue"}}, want: child},
		{name: "child branch", query: url.Values{"kind": {"issue"}, "branch": {child}}, want: grandchild},
		{name: "cursor", query: url.Values{"branch": {root}, "cursor": {*readerCursor}}, want: padding[50]},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.GiveProjectBackToTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			visible, census := read(apitest.SnapshotReader, root, test.query)
			apitest.RequireTaken(t, "authorized reader's tree", visible, http.StatusOK)
			requireTreeSnapshotViewerReads(t, census, 1)
			if nodes := apitest.DecodeBody[branchPageTestAnswer](t, visible).Nodes; !slices.ContainsFunc(nodes, func(node branchPageTestNode) bool { return node.ID == test.want }) {
				t.Fatalf("authorized tree omitted %s: %s", test.want, visible.Body.String())
			}
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Ran.Store(false)
			hook.Armed.Store(true)
			revoked, census := read(apitest.SnapshotReader, root, test.query)
			if !hook.Ran.Load() {
				t.Fatal("the reader did not lose its root between the ordinary viewer read and the content snapshot")
			}
			requireTreeSnapshotViewerReads(t, census, 2)
			missing, _ := read(apitest.SnapshotReader, apitest.MissingIssue, test.query)
			requireTreeRootMissing(t, revoked, missing)
			hidden, _ := read(apitest.SnapshotReader, root, test.query)
			requireTreeRootMissing(t, hidden, missing)
			ownerQuery := test.query
			if test.query.Get("cursor") != "" {
				first, _ := read(apitest.BrokerTestPerson, root, nil)
				apitest.RequireTaken(t, "owner's current first tree page", first, http.StatusOK)
				cursor := apitest.DecodeBody[branchPageTestAnswer](t, first).Cursor
				if cursor == nil {
					t.Fatal("the owner lost the root's continuation")
				}
				ownerQuery = url.Values{"branch": {root}, "cursor": {*cursor}}
			}
			control, census := read(apitest.BrokerTestPerson, root, ownerQuery)
			apitest.RequireTaken(t, "owner's tree after revocation", control, http.StatusOK)
			requireTreeSnapshotViewerReads(t, census, 1)
			if nodes := apitest.DecodeBody[branchPageTestAnswer](t, control).Nodes; !slices.ContainsFunc(nodes, func(node branchPageTestNode) bool { return node.ID == test.want }) {
				t.Fatalf("owner's tree omitted %s: %s", test.want, control.Body.String())
			}
		})
	}
}

func TestEachFormOfAHiddenIssuesTreeAnswersAsAMissingIssues(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	apitest.SeedSnapshotReader(t, rig.Database)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "An issue with work below it", nil)
	child := rig.Issue(t, apitest.PrivateTestProject, "Its child", map[string]any{"parent": hidden})
	rig.Issue(t, apitest.PrivateTestProject, "Its grandchild", map[string]any{"parent": child})
	visible := rig.Issue(t, apitest.BrokerTestProject, "An issue that stays public", nil)
	comment := apitest.CreateThreadComment(t, rig.Handler, hidden, map[string]any{"body": "A comment"}, apitest.BrokerTestPerson)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	read := func(key string, query url.Values) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(apitest.NewDispatchRequest(t, http.MethodGet, "/api/v2/issues/"+key+"/tree?"+query.Encode(), nil, apitest.SnapshotReader))
	}
	children := read(hidden, url.Values{"kind": {"issue"}})
	apitest.RequireTaken(t, "the children of the hidden issue while it is public", children, http.StatusOK)
	nodes := apitest.DecodeBody[branchPageTestAnswer](t, children).Nodes
	if len(nodes) != 1 || nodes[0].ChildrenCursor == nil {
		t.Fatalf("the child has no cursor of its own children: %s", children.Body)
	}
	cursor := *nodes[0].ChildrenCursor
	forms := map[string]url.Values{
		"the plain form":         {},
		"a branch":               {"branch": {comment.ID}},
		"its child issues":       {"kind": {"issue"}},
		"the root as its branch": {"branch": {apitest.MissingIssue}},
		"older comments":         {"comments_before": {comment.CreatedAt.UTC().Format(threadpage.ActivityTime) + "," + comment.ID}},
		"the plan":               {"view": {"plan"}},
		"another issue's cursor": {"kind": {"issue"}, "branch": {child}, "cursor": {cursor}},
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	for name, query := range forms {
		t.Run(name, func(t *testing.T) {
			requireTreeRootMissing(t, read(hidden, query), read(apitest.MissingIssue, query))
		})
	}
	answer := read(visible, forms["another issue's cursor"])
	if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() || strings.Contains(answer.Body.String(), apitest.PrivateTestProject) {
		t.Errorf("a visible issue by the cursor of a hidden one: %d %s, want 400 %s without its key", answer.Code, answer.Body, apicode.InvalidQuery.Name())
	}
}

func TestIssueTreeChildHelperRequiresReadableRootWithoutSightGate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: apitest.RouteViewerTracer{}})
	apitest.SeedSnapshotReader(t, rig.Database)
	root := rig.Issue(t, apitest.PrivateTestProject, "Root hidden before a direct helper read", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Readable child of a hidden root", map[string]any{"parent": root})
	grandchild := rig.Issue(t, apitest.BrokerTestProject, "Readable grandchild of a hidden root", map[string]any{"parent": child})
	testserver.AwaitBackgroundWrites(t, rig.Served)
	who := model.BrowserActor(apitest.SnapshotReader)
	census := &apitest.RouteViewerCensus{}
	ctx := context.WithValue(t.Context(), apitest.RouteViewerCensusKey{}, census)
	ctx = core.WithRequestViewerForTest(api.ServerRequestContextForTest(rig.Served, ctx), who)
	if viewer, err := api.ServerRequestViewerForTest(rig.Served, ctx); err != nil || !slices.Contains(viewer.Sees, apitest.PrivateTestProject) {
		t.Fatalf("ordinary viewer did not read the root: %+v, %v", viewer, err)
	}
	apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
	query := api.IssueTreeQueryForTest{Kind: "issue", Branch: child}
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v2/issues/"+root+"/tree?kind=issue&branch="+child, nil)
	answer, err := api.ServerIssueChildBranchForTest(rig.Served, request, who, root, query)
	if testserver.RefusalCodeOf(err) != "ISSUE_NOT_FOUND" || len(answer.Nodes) != 0 {
		t.Fatalf("direct child helper answered %+v, %v; want ISSUE_NOT_FOUND before walking the readable branch %s and grandchild %s", answer, err, child, grandchild)
	}
	requireTreeSnapshotViewerReads(t, census, 1)
}

func TestIssueTreeCursorStillRefusesChangedSnapshotViewer(t *testing.T) {
	t.Parallel()
	hook := &testserver.AfterTheViewerRead{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: multitracer.New(hook, apitest.RouteViewerTracer{})})
	apitest.SeedSnapshotReader(t, rig.Database)
	root := rig.Issue(t, apitest.BrokerTestProject, "Root remains readable after another project's revoke", nil)
	child := rig.Issue(t, apitest.BrokerTestProject, "Child with its own continuation", map[string]any{"parent": root})
	rig.Issue(t, apitest.BrokerTestProject, "Grandchild on the child's branch", map[string]any{"parent": child})
	apitest.SeedExec(t, rig.Database, "comments requiring a continuation", `
		insert into comments (issue_key, author, body, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'Cursor comment ' || n, statement_timestamp() + n * interval '1 second'
		from generate_series(1, 51) n`, root)
	testserver.AwaitBackgroundWrites(t, rig.Served)
	path := "/api/v2/issues/" + root + "/tree"
	first := rig.Serve(apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.SnapshotReader))
	apitest.RequireTaken(t, "first tree page", first, http.StatusOK)
	cursor := apitest.DecodeBody[branchPageTestAnswer](t, first).Cursor
	firstChildren := rig.Serve(apitest.NewDispatchRequest(t, http.MethodGet, path+"?kind=issue", nil, apitest.SnapshotReader))
	apitest.RequireTaken(t, "first child-issue page", firstChildren, http.StatusOK)
	var childCursor *string
	for _, node := range apitest.DecodeBody[branchPageTestAnswer](t, firstChildren).Nodes {
		if node.ID == child {
			childCursor = node.ChildrenCursor
		}
	}
	if cursor == nil || childCursor == nil {
		t.Fatal("the fixture did not produce tree and child-issue continuations")
	}
	for _, test := range []struct {
		name  string
		query url.Values
	}{
		{name: "tree", query: url.Values{"branch": {root}, "cursor": {*cursor}}},
		{name: "child issues", query: url.Values{"kind": {"issue"}, "branch": {child}, "cursor": {*childCursor}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			apitest.GiveProjectBackToTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject)
			hook.Act = func() { apitest.TakeProjectFromTheReader(t, rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
			hook.Ran.Store(false)
			hook.Armed.Store(true)
			census := &apitest.RouteViewerCensus{}
			request := apitest.NewDispatchRequest(t, http.MethodGet, path+"?"+test.query.Encode(), nil, apitest.SnapshotReader)
			request = request.WithContext(context.WithValue(request.Context(), apitest.RouteViewerCensusKey{}, census))
			answer := rig.Serve(request)
			if code, _ := testserver.RefusalOf(t, answer); answer.Code != http.StatusBadRequest || code != "INVALID_QUERY" || !hook.Ran.Load() {
				t.Fatalf("cursor after the snapshot viewer changed: %d %s; revocation ran=%t, want INVALID_QUERY", answer.Code, answer.Body.String(), hook.Ran.Load())
			}
			requireTreeSnapshotViewerReads(t, census, 2)
			control := rig.Serve(apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.SnapshotReader))
			apitest.RequireTaken(t, "readable root's fresh first page", control, http.StatusOK)
			if len(apitest.DecodeBody[branchPageTestAnswer](t, control).Nodes) == 0 {
				t.Fatal("the root became unreadable instead of refusing only the stale-viewer cursor")
			}
		})
	}
}
