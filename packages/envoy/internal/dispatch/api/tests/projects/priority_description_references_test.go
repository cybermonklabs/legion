//go:build testhooks

package projects_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func TestThePrioritiesReadCarriesEachReferenceItsDescriptionCites(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.BlockIndexHandler(t)
	const blockTail = "The final words are outside the name excerpt."
	blockText := strings.Repeat("The block keeps its full text. ", 24) + "**" + blockTail + "**"
	cited := apitest.CreateInteractionIssue(t, handler, "CORE", "The issue the description cites", blockText+"\n")
	blockID := testserver.BlockIDsByText(t, handler, cited.PrimaryArtifactID)[blockText]
	if blockID == "" {
		t.Fatal("the spec lists no block for its paragraph")
	}
	blockRef := "dispatch://" + cited.Key + "/spec#b-" + text.EncodeBlockID(blockID)
	named := createPriorityCitedIssue(t, handler, "The issue the description names by its key")
	ask := apitest.CreateIssueAsk(t, handler, cited.Key, "Which order do the priorities take?")
	comment := apitest.CreateThreadComment(t, handler, cited.Key, map[string]any{"body": "The brief holds the order."}, "alice")
	askRef := "dispatch://" + cited.Key + "/ask/" + ask
	commentRef := "dispatch://" + cited.Key + "/comment/" + comment.ID
	description := fmt.Sprintf("The method is the item (%[1]s), and the order follows %[2]s (%[3]s).\n\n"+
		"The order of the week is dispatch://%[4]s, and %[1]s again. `%[3]s` is code, "+
		"dispatch://person/alice@example.com is a person, and dispatch://CORE-99 names no issue. "+
		"The full block is %[5]s.",
		askRef, named, commentRef, cited.Key, blockRef)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": description}, http.StatusCreated)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "plain", "title": "Plain", "description": "No reference here."}, http.StatusCreated)

	want := []string{askRef, "dispatch://" + named, commentRef, "dispatch://" + cited.Key, "dispatch://CORE-99", blockRef}
	check := func(t *testing.T, version string, rows []displaymodel.PriorityRow) {
		t.Helper()
		row := priorityRowOf(t, rows, "cites")
		got := make([]string, len(row.DescriptionReferences))
		for index, member := range row.DescriptionReferences {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Fatalf("%s: the description's references are %q, want %q", version, got, want)
		}
		members := row.DescriptionReferences
		if member := members[0]; member.Kind != "ask" || member.Gone || member.Name != "Which order do the priorities take?" || member.Author == nil {
			t.Errorf("%s: the ask reads %+v, want the ask named by its question, with its maker", version, member)
		}
		if member := members[1]; member.Kind != "issue" || member.Gone || member.Name != "The issue the description names by its key" || member.Status == "" {
			t.Errorf("%s: the key written bare reads %+v, want the issue with its title and status", version, member)
		}
		if member := members[2]; member.Kind != "comment" || member.Gone || member.Author == nil || member.Author.ID != "alice" {
			t.Errorf("%s: the comment reads %+v, want alice's comment", version, member)
		}
		if member := members[3]; member.Kind != "issue" || member.Gone || member.Name != "The issue the description cites" {
			t.Errorf("%s: the issue's address reads %+v, want the issue with its title", version, member)
		}
		if member := members[4]; member.Kind != "issue" || !member.Gone {
			t.Errorf("%s: the key no issue holds reads %+v, want it gone", version, member)
		}
		block := members[5]
		if block.Kind != "block" || block.Gone {
			t.Fatalf("%s: the block reads %+v, want the cited block", version, block)
		}
		if block.Name == "" || len(block.Name) >= len(blockText) || strings.Contains(block.Name, blockTail) {
			t.Fatalf("%s: the block's name is %q, want an excerpt without the final words", version, block.Name)
		}
		apitest.RequireTreeOf(t, version+": the description's cited block", json.RawMessage(block.TextTree), blockText, pmdoc.DisplayLatest)
		if plain := priorityRowOf(t, rows, "plain"); plain.DescriptionReferences != nil {
			t.Errorf("%s: a description that cites nothing carries %+v, want no member", version, plain.DescriptionReferences)
		}
	}
	check(t, "GET /api/v1/priorities", apitest.DecodeBody[displaymodel.Priorities](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)).Priorities)
	check(t, "GET /api/v2/priorities", apitest.DecodeBody[core.PageForTest[displaymodel.PriorityRow]](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v2/priorities?limit=50", nil, http.StatusOK)).Items)

	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		plain := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if plain.Code != http.StatusOK {
			t.Fatalf("GET %s with no Dispatch-Trees: status=%d body=%.500s", target, plain.Code, plain.Body.String())
		}
		if strings.Contains(plain.Body.String(), `"description_references"`) {
			t.Errorf("GET %s with no Dispatch-Trees carries description_references: %.500s", target, plain.Body.String())
		}
		apitest.RequireNoTrees(t, "GET "+target, plain)
	}
}

func TestThePrioritiesReadResolvesItsDescriptionsReferencesInStatementsPerKind(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, _ := testserver.TracedIssueReadOptions(t, counter)
	handler, _, _, _ := testserver.NewRegisteredTestServer(t, options)
	cited := apitest.CreateInteractionIssue(t, handler, "CORE", "The cited issue", "A spec.\n")
	var asks, comments, issues []string
	cite := func() {
		asks = append(asks, "dispatch://"+cited.Key+"/ask/"+apitest.CreateIssueAsk(t, handler, cited.Key, fmt.Sprintf("Question %d?", len(asks)+1)))
		comments = append(comments, "dispatch://"+cited.Key+"/comment/"+
			apitest.CreateThreadComment(t, handler, cited.Key, map[string]any{"body": fmt.Sprintf("Comment %d.", len(comments)+1)}, "alice").ID)
		issues = append(issues, "dispatch://"+createPriorityCitedIssue(t, handler, fmt.Sprintf("Issue %d", len(issues)+1)))
	}
	describe := func() string {
		return "Cites " + strings.Join(slices.Concat(asks, comments, issues), ", ") + "."
	}
	statements := func(trees bool) int {
		t.Helper()
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)
		counter.TakeBatched()
		ctx := context.WithValue(context.Background(), apitest.CountedRead{}, true)
		request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/priorities", nil)
		request.Header.Set("X-Dispatch-User", "alice")
		if trees {
			request.Header.Set(texttrees.Header, "1")
		}
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		trips, batched := counter.TakeBatched()
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/priorities: status=%d body=%.500s", response.Code, response.Body.String())
		}
		count := len(batched)
		for _, trip := range trips {
			if !strings.HasPrefix(trip, "batch of ") {
				count++
			}
		}
		return count
	}

	cite()
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": describe()}, http.StatusCreated)
	one := statements(true)
	if none := statements(false); none >= one {
		t.Fatalf("the listing with its references costs %d statements and without them %d: the count does not see the references' read", one, none)
	}
	cite()
	cite()
	priorityTreesRequest(t, handler, http.MethodPatch, "/api/v1/priorities/cites",
		map[string]any{"description": describe()}, http.StatusOK)
	if three := statements(true); three != one {
		t.Errorf("a description citing three asks, three comments and three issues costs the listing %d statements, and one of each %d: want the same", three, one)
	}
}

func TestThePrioritiesReadAnswersAPrivateProjectsReferencesGoneToAReaderOutsideIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateDocumentRig(t, testserver.TestServerOptions{})
	testserver.AwaitSettled(t, rig.Database, rig.Private.Document)
	const question, note = "Which quokka moves first?", "Quokka note."
	ask, comment := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, rig.Database, "ask of the private project's issue",
		`insert into asks (id, issue_key, author, question) values ($1::uuid, $2, $3::jsonb, $4)`,
		ask, rig.Private.Issue, apitest.IdPrefixAuthor, question)
	apitest.SeedAskOpenedEvent(t, rig.Database, rig.Private.Issue, ask)
	apitest.SeedExec(t, rig.Database, "comment of the private project's issue",
		`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
		comment, rig.Private.Issue, apitest.IdPrefixAuthor, note)
	issue := "dispatch://" + rig.Private.Issue
	want := []string{issue, issue + "/ask/" + ask, issue + "/comment/" + comment}
	description := fmt.Sprintf("The ledger is %s. Its question is %s, and its note %s.", rig.Private.Issue, want[1], want[2])
	body := fmt.Sprintf(`{"id":"private-refs","title":"Private references","description":%q}`, description)
	apitest.RequireTaken(t, "POST /api/v1/priorities, the owner", rig.Answer(apitest.ShortIDOwner, http.MethodPost, "/api/v1/priorities", body, ""), http.StatusCreated)

	withTrees := func(caller apitest.DocumentCaller) apitest.DocumentCaller {
		present := caller.Present
		caller.Present = func(r *http.Request) {
			present(r)
			r.Header.Set(texttrees.Header, "1")
		}
		return caller
	}
	read := func(caller apitest.DocumentCaller, path string) []displaymodel.ReferenceTarget {
		t.Helper()
		response := rig.Answer(withTrees(caller), http.MethodGet, path, "", "")
		apitest.RequireTaken(t, "GET "+path+", "+caller.Name, response, http.StatusOK)
		answer := apitest.DecodeBody[struct {
			Priorities []displaymodel.PriorityRow `json:"priorities"`
			Items      []displaymodel.PriorityRow `json:"items"`
		}](t, response)
		members := priorityRowOf(t, append(answer.Priorities, answer.Items...), "private-refs").DescriptionReferences
		got := make([]string, len(members))
		for index, member := range members {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Fatalf("GET %s, %s: the description's references are %q, want %q", path, caller.Name, got, want)
		}
		return members
	}
	var outside []apitest.DocumentCaller
	for _, caller := range rig.DeniedCallers(t) {
		if !caller.Anonymous {
			outside = append(outside, caller)
		}
	}
	members := []apitest.DocumentCaller{
		apitest.ShortIDOwner,
		{Name: "the person the access list names", Present: func(r *http.Request) { r.Header.Set("X-Dispatch-User", apitest.ListedPerson) }},
	}
	for _, path := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		for _, caller := range outside {
			for index, member := range read(caller, path) {
				if carried := apitest.CarriedBeyondGone(t, member); carried != "" {
					t.Errorf("GET %s, bob %s: %s is answered %s, want only its reference, its kind and gone", path, caller.Name, want[index], carried)
				}
			}
		}
		for _, caller := range members {
			answered := read(caller, path)
			if named := answered[0]; named.Gone || named.Name != "The documents of "+apitest.PrivateTestProject || named.Status == "" {
				t.Errorf("GET %s, %s: the issue is answered %+v, want its title and its status", path, caller.Name, named)
			}
			if asked := answered[1]; asked.Gone || asked.Name != question || asked.Author == nil {
				t.Errorf("GET %s, %s: the ask is answered %+v, want its question and its maker", path, caller.Name, asked)
			}
			if commented := answered[2]; commented.Gone || commented.Author == nil || commented.Author.ID != apitest.BrokerTestPerson {
				t.Errorf("GET %s, %s: the comment is answered %+v, want alice's comment", path, caller.Name, commented)
			}
		}
	}
}

func TestThePrioritiesReadResolvesOneBatchOfReferencesAtMost(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	apitest.CreateInteractionIssue(t, handler, "CORE", "The issue the description cites first", "A spec.\n")
	keys := make([]string, graphkit.ReferenceTargetsMaxForTest+1)
	want := make([]string, graphkit.ReferenceTargetsMaxForTest)
	for index := range keys {
		keys[index] = fmt.Sprintf("CORE-%d", index+1)
		if index < graphkit.ReferenceTargetsMaxForTest {
			want[index] = "dispatch://" + keys[index]
		}
	}
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "many", "title": "Many", "description": "Cites " + strings.Join(keys, ", ") + "."}, http.StatusCreated)
	check := func(version string, rows []displaymodel.PriorityRow) {
		t.Helper()
		members := priorityRowOf(t, rows, "many").DescriptionReferences
		got := make([]string, len(members))
		for index, member := range members {
			got[index] = member.Ref
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: a description citing %d keys carries the members %q, want the first %d in order",
				version, len(keys), got, graphkit.ReferenceTargetsMaxForTest)
		}
	}
	check("GET /api/v1/priorities", apitest.DecodeBody[displaymodel.Priorities](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v1/priorities", nil, http.StatusOK)).Priorities)
	check("GET /api/v2/priorities", apitest.DecodeBody[core.PageForTest[displaymodel.PriorityRow]](t,
		priorityTreesRequest(t, handler, http.MethodGet, "/api/v2/priorities?limit=50", nil, http.StatusOK)).Items)
}

type failedCommentRead struct{}

type failingCommentReads struct{ failed atomic.Int32 }

func (f *failingCommentReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if ctx.Value(failedCommentRead{}) == nil || !strings.Contains(data.SQL, "from comments c") {
		return ctx
	}
	f.failed.Add(1)
	failed, cancel := context.WithCancel(ctx)
	cancel()
	return failed
}

func (*failingCommentReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (f *failingCommentReads) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, queued := range data.Batch.QueuedQueries {
		if failed := f.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: queued.SQL}); failed != ctx {
			return failed
		}
	}
	return ctx
}

func (*failingCommentReads) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*failingCommentReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestThePrioritiesReadLeavesOutTheReferencesItFailsToResolve(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	tracer := &failingCommentReads{}
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Store:    &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)},
		Identity: apitest.HeaderIdentity(database),
	})
	cited := apitest.CreateInteractionIssue(t, handler, "CORE", "The issue the description cites", "A spec.\n")
	comment := apitest.CreateThreadComment(t, handler, cited.Key, map[string]any{"body": "The brief holds the order."}, "alice")
	description := fmt.Sprintf("The order is dispatch://%s, as dispatch://%s/comment/%s says.", cited.Key, cited.Key, comment.ID)
	priorityTreesRequest(t, handler, http.MethodPost, "/api/v1/priorities",
		map[string]any{"id": "cites", "title": "Cites", "description": description}, http.StatusCreated)
	for _, target := range []string{"/api/v1/priorities", "/api/v2/priorities?limit=50"} {
		for _, trees := range []bool{true, false} {
			before := tracer.failed.Load()
			request := httptest.NewRequestWithContext(context.WithValue(context.Background(), failedCommentRead{}, true), http.MethodGet, target, nil)
			request.Header.Set("X-Dispatch-User", "alice")
			if trees {
				request.Header.Set(texttrees.Header, "1")
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s (trees %t) with the cited comment's read failing: status=%d body=%.500s", target, trees, response.Code, response.Body.String())
			}
			failed := tracer.failed.Load() - before
			switch {
			case trees && failed == 0:
				t.Fatalf("GET %s: no read of the cited comment failed, so the fault never reached the resolver", target)
			case !trees && failed != 0:
				t.Fatalf("GET %s with no Dispatch-Trees: %d reads of comments failed, want none, since it resolves no reference", target, failed)
			}
			if strings.Contains(response.Body.String(), `"description_references"`) {
				t.Errorf("GET %s (trees %t): the failed resolver's answer carries description_references: %.500s", target, trees, response.Body.String())
			}
			if !strings.Contains(response.Body.String(), comment.ID) {
				t.Errorf("GET %s (trees %t): the answer lost the description: %.500s", target, trees, response.Body.String())
			}
		}
	}
}

func createPriorityCitedIssue(t *testing.T, handler http.Handler, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "CORE", "title": title,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func priorityRowOf(t *testing.T, rows []displaymodel.PriorityRow, id string) displaymodel.PriorityRow {
	t.Helper()
	for _, row := range rows {
		if row.ID == id {
			return row
		}
	}
	t.Fatalf("the listing holds no priority %q", id)
	return displaymodel.PriorityRow{}
}
