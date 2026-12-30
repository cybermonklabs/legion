//go:build testhooks

package routes_test

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryCreateStoresItsNode(t *testing.T) {
	t.Parallel()
	calls := make(map[string]createCall, len(postCalls))
	for name, call := range postCalls {
		calls[name] = createCall{postCall: call}
	}
	createsStoreTheirNodes(t, calls, func(route core.ApiRouteForTest) bool {
		return route.Method == http.MethodPost && route.Version == core.ApiV1ForTest
	})
}

// createsStoreTheirNodes sends each call on a server that holds one row of every kind, wants no row
// left without its node in its project, and fails naming each composed route of inClass that calls
// holds no request for.
//
// A route that can create an issue, a document, an ask or a message gets a body that makes one,
// which the test holds to a 2xx: a create gets the body that makes its object, and a write of a
// document's text - a document edit, a suggestion's accept, the rebuild of a document whose stored
// history does not load - writes a new ask block, whose ask the document's settlement opens. The
// rig's own document service never settles a document of itself inside the test, so the test
// settles every document the calls left owing a settlement at once, and requires each new block's
// ask before it reads the census. Every route that can create nothing of these kinds gets the empty
// body, and the test does not read its answer.
//
// The control is the node write of an opened ask skipped (asks.Open): either way the test fails, naming the
// ask the create left without a node.
func createsStoreTheirNodes(t *testing.T, calls map[string]createCall, inClass func(core.ApiRouteForTest) bool) {
	t.Helper()
	storetest.SkipWithoutDatabase(t)
	visits := apptest.VisitsOf(t, false, inClass)
	rig := testserver.NewStoreWriterRigServing(t, apptest.RegisterModules)
	fixture := seedEveryKind(t, rig)
	var blocks []string
	for _, name := range slices.Sorted(maps.Keys(calls)) {
		call := calls[name]
		method, pattern, _ := strings.Cut(name, " ")
		if call.id != nil {
			pattern = strings.Replace(pattern, "{id}", call.id(fixture), 1)
		}
		response := call.sendAs(t, rig, fixture, method, pattern)
		visits.AddNamed(name)
		if call.succeeds && (response.Code < 200 || response.Code > 299) {
			t.Errorf("%s answered %d %s, want a 2xx", name, response.Code, response.Body.String())
			continue
		}
		if call.askBlock != "" {
			blocks = append(blocks, call.askBlock)
		}
	}
	asks := settledAskBlocks(t, rig, blocks)

	incomplete, err := graphcensus.ProjectComplete(context.Background(), rig.Database.Pool)
	if err != nil {
		t.Fatalf("read the rows whose node names no project: %v", err)
	}
	if len(incomplete) != 0 {
		t.Errorf("after these creates, these rows have no node in their project: %v", incomplete)
	}
	t.Logf("called %d routes; the settlements opened the asks %v", len(calls), asks)
}

type everyKindFixture struct {
	issue, project, document, documentSlug string
	ask, comment, suggestion, message      string
	directPost, unloadable                 string
}

const acceptedAskBlock = "every-create-accepted"

const rebuiltAskBlock = "every-create-rebuilt"

func seedEveryKind(t *testing.T, rig *testserver.StoreWriterRig) everyKindFixture {
	t.Helper()
	fixture := everyKindFixture{issue: rig.Issue, project: "LOCK", document: rig.Document}
	if err := rig.Database.Pool.QueryRow(context.Background(),
		`select slug from artifacts where id = $1::uuid`, rig.Document).Scan(&fixture.documentSlug); err != nil {
		t.Fatalf("read the slug of the project document: %v", err)
	}
	fixture.ask = apitest.CreateIssueAsk(t, rig.Handler, rig.Issue, "Which region goes first?")
	mentioned := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, rig.Handler, rig.Issue, map[string]any{
		"body": "Does this ship, @s1?", "mentions": []map[string]any{{"target": "session:s1"}},
	}))
	rig.SettleIntents(t, mentioned.ID)
	testserver.SettledCommentDeliveries(t, rig.Database, mentioned.ID)
	fixture.comment = mentioned.ID
	suggested := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+rig.Issue+"/comments", map[string]any{
		"body": "Ask it instead.", "anchor": map[string]any{"artifact": "spec", "quote": "What the writers write."},
		"suggestion": map[string]string{"replace_with": apitest.AskBlockMarkdown(acceptedAskBlock, "Does an accepted ask name its project?")},
	}, "alice")
	if suggested.Code != http.StatusCreated {
		t.Fatalf("suggest an ask block: status=%d body=%s", suggested.Code, suggested.Body.String())
	}
	fixture.suggestion = apitest.DecodeBody[model.Comment](t, suggested).ID
	direct := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/s1/messages", map[string]any{
		"body": "Status, please.", "delivery": "btw",
	}, "alice")
	if direct.Code != http.StatusCreated {
		t.Fatalf("send the direct message: status=%d body=%s", direct.Code, direct.Body.String())
	}
	fixture.message = apitest.DecodeBody[model.Message](t, direct).ID
	rig.SettleIntents(t, fixture.message)
	posted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/s1/comments", map[string]any{
		"body": "Which build is this?", "delivery": "btw",
	}, "alice")
	if posted.Code != http.StatusCreated {
		t.Fatalf("send the direct post: status=%d body=%s", posted.Code, posted.Body.String())
	}
	fixture.directPost = apitest.DecodeBody[model.Comment](t, posted).ID
	rig.SettleIntents(t, fixture.directPost)
	documents, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(rig.Direct).Docs)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want *docs.Service", api.ServerDepsForTest(rig.Direct).Docs)
	}
	fixture.unloadable = apitest.UploadDocument(t, rig.Handler, "/api/v1/issues/"+rig.Issue, "unloadable.md",
		"# Unloadable\n\nWhat the rebuild replaces.\n").Artifact.ID
	corrupted := testserver.MakeDocumentUnloadable(t, testserver.RepairFixture{Handler: rig.Handler, Database: rig.Database, Documents: documents}, fixture.unloadable)
	if corrupted == 0 {
		t.Fatal("the unloadable document holds no stored update to corrupt")
	}
	child := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": "LOCK", "title": "The child a status change moves", "parent": rig.Issue,
	}, "alice")
	if child.Code != http.StatusCreated {
		t.Fatalf("file the issue's child: status=%d body=%s", child.Code, child.Body.String())
	}
	return fixture
}

var pathParameter = regexp.MustCompile(`\{([a-z_]+)\}`)

func (f everyKindFixture) Path(pattern string) string {
	return pathParameter.ReplaceAllStringFunc(pattern, func(match string) string {
		at := strings.Index(pattern, match)
		before := pattern[:at]
		switch match {
		case "{key}":
			if strings.HasSuffix(before, "/projects/") {
				return f.project
			}
			return f.issue
		case "{slug}":
			if strings.HasPrefix(pattern, "/api/v1/projects/") {
				return f.documentSlug
			}
			return "spec"
		case "{session_id}":
			return "s1"
		case "{attempt}":
			return "1"
		case "{phase}":
			return "spec"
		case "{block_id}":
			return "b1"
		case "{owner}", "{repo}":
			return "nobody"
		case "{id}":
			switch {
			case strings.HasSuffix(before, "/artifacts/") && strings.HasSuffix(pattern, "/rebuild"):
				return f.unloadable
			case strings.HasSuffix(before, "/artifacts/"):
				return f.document
			case strings.HasSuffix(before, "/asks/"):
				return f.ask
			case strings.HasSuffix(before, "/comments/") && strings.HasSuffix(pattern, "/accept"):
				return f.suggestion
			case strings.HasSuffix(before, "/comments/") && strings.HasSuffix(pattern, "/direct-replies"):
				return f.directPost
			case strings.HasSuffix(before, "/comments/"):
				return f.comment
			case strings.HasSuffix(before, "/messages/"):
				return f.message
			}
		}
		return "00000000-0000-4000-8000-000000000000"
	})
}

type postCall struct {
	body     any
	session  bool
	upload   bool
	succeeds bool
	askBlock string
}

func (c postCall) Send(t *testing.T, handler http.Handler, path string) *httptest.ResponseRecorder {
	t.Helper()
	if c.upload {
		return apitest.MultipartRequest(t, handler, path, map[string]string{"name": "shot.png"}, "shot.png", "image/png", apitest.PngBytes("every create"), "alice")
	}
	body := c.body
	if body == nil {
		body = map[string]any{}
	}
	if c.session {
		return apitest.BearerRequest(t, handler, http.MethodPost, path, body)
	}
	return apitest.DispatchRequest(t, handler, http.MethodPost, path, body, "alice")
}

var noObject = postCall{}

func askBlockEdit(block, question string) postCall {
	return postCall{succeeds: true, askBlock: block, body: map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": apitest.AskBlockMarkdown(block, question)}},
	}}
}

func settledAskBlocks(t *testing.T, rig *testserver.StoreWriterRig, blocks []string) map[string]string {
	t.Helper()
	ctx := context.Background()
	documents, ok := testserver.DocumentServiceOf(api.ServerDepsForTest(rig.Direct).Docs)
	if !ok {
		t.Fatalf("the rig's document service is a %T, want *docs.Service", api.ServerDepsForTest(rig.Direct).Docs)
	}
	rows, err := rig.Database.Pool.Query(ctx, `select artifact_id::text from doc_settlements_pending`)
	if err != nil {
		t.Fatalf("read the documents owing a settlement: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the documents owing a settlement: %v", err)
	}
	for _, document := range owed {
		documents.SettleNow(document)
	}
	opened := make(map[string]string, len(blocks))
	testwait.Until(t, fmt.Sprintf("the settlements of the %d documents owing one %v to open an ask for each of the blocks %v (the blocks still missing an ask)", len(owed), owed, blocks), func() ([]string, bool) {
		rows, err := rig.Database.Pool.Query(ctx, `select block_id, id::text from asks where block_id = any($1)`, blocks)
		if err != nil {
			t.Fatalf("read the asks of the new ask blocks: %v", err)
		}
		var block, id string
		if _, err := pgx.ForEachRow(rows, []any{&block, &id}, func() error {
			opened[block] = id
			return nil
		}); err != nil {
			t.Fatalf("read the asks of the new ask blocks: %v", err)
		}
		var missing []string
		for _, block := range blocks {
			if _, open := opened[block]; !open {
				missing = append(missing, block)
			}
		}
		return missing, len(missing) == 0
	})
	return opened
}

var postCalls = map[string]postCall{
	"POST /api/v1/issues":                       {succeeds: true, body: map[string]any{"project": "LOCK", "title": "Every create stores its node", "spec": "A spec.\n"}},
	"POST /api/v1/issues/{key}/artifacts":       {succeeds: true, body: map[string]any{"name": "notes.md", "content": "# Notes\n"}},
	"POST /api/v1/projects/{key}/artifacts":     {succeeds: true, body: map[string]any{"name": "Playbook.md", "content": "# Playbook\n"}},
	"POST /api/v1/issues/{key}/asks":            {succeeds: true, body: map[string]any{"question": "Does the issue's ask name its project?"}},
	"POST /api/v1/artifacts/{id}/asks":          {succeeds: true, body: map[string]any{"question": "Does the document's ask name its project?"}},
	"POST /api/v1/issues/{key}/comments":        {succeeds: true, body: map[string]any{"body": "A remark on the issue."}},
	"POST /api/v1/issues/{key}/status-change":   {succeeds: true, body: map[string]any{"status": "in_progress", "include_children": true}},
	"POST /api/v1/artifacts/{id}/comments":      {succeeds: true, body: map[string]any{"body": "A remark on the document."}},
	"POST /api/v1/issues/{key}/messages":        {succeeds: true, body: map[string]any{"body": "A message on the issue."}},
	"POST /api/v1/agents/{session_id}/messages": {succeeds: true, body: map[string]any{"body": "Another direct message.", "delivery": "btw"}},
	"POST /api/v1/agents/{session_id}/comments": {succeeds: true, body: map[string]any{"body": "Another direct post.", "delivery": "btw"}},
	"POST /api/v1/broadcasts":                   {succeeds: true, body: map[string]any{"body": "To everyone.", "delivery": "btw", "session_ids": []string{"s1"}}},
	"POST /api/v1/comments/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "Yes, it ships."}},
	"POST /api/v1/messages/{id}/reply": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "All green."}},
	"POST /api/v1/comments/{id}/direct-replies": {succeeds: true, session: true, body: map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 1, "body": "The newest."}},
	"POST /api/v1/artifacts/{id}/approval-requests": {succeeds: true, session: true, body: map[string]any{"actor": map[string]any{"kind": "session", "id": "s1"}}},
	"POST /api/v1/agents/{session_id}/artifacts":    {succeeds: true, upload: true},

	"POST /api/v1/artifacts/{id}/edits":                  askBlockEdit("every-create-document-edit", "Does an edited document's ask name its project?"),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":   askBlockEdit("every-create-spec-edit", "Does an edited spec's ask name its project?"),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits": askBlockEdit("every-create-slug-edit", "Does an ask edited in by slug name its project?"),
	"POST /api/v1/comments/{id}/accept":                  {succeeds: true, askBlock: acceptedAskBlock},
	"POST /api/v1/artifacts/{id}/rebuild": {succeeds: true, askBlock: rebuiltAskBlock, body: map[string]any{
		"markdown": "# Unloadable\n\n" + apitest.AskBlockMarkdown(rebuiltAskBlock, "Does a rebuilt document's ask name its project?")}},
	"POST /api/v1/artifacts/{id}/versions":                  {succeeds: true, body: map[string]any{"summary": "The project document, named."}},
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":   {succeeds: true, body: map[string]any{"summary": "The spec, named."}},
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions": {succeeds: true, body: map[string]any{"summary": "The project document, named by its slug."}},

	"POST /api/v1/issues/{key}/claim":                                      noObject,
	"POST /api/v1/issues/{key}/results":                                    noObject,
	"POST /api/v1/issues/{key}/result-carries":                             noObject,
	"POST /api/v1/issues/{key}/result-carries/dry-run":                     noObject,
	"POST /api/v1/issues/{key}/results/dry-run":                            noObject,
	"POST /api/v1/issues/{key}/handoffs/{phase}":                           noObject,
	"POST /api/v1/results/{id}/retract":                                    noObject,
	"POST /api/v1/issues/{key}/lenses":                                     noObject,
	"POST /api/v1/issues/{key}/risks":                                      noObject,
	"POST /api/v1/issues/{key}/constraints":                                noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/pointers":                        noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/state":                           noObject,
	"POST /api/v1/issues/{key}/nodes/{id}/settle":                          noObject,
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert":         noObject,
	"POST /api/v1/projects/{key}/architecture-sources/{owner}/{repo}/sync": noObject,
	"POST /api/v1/projects/{key}/architecture-sources/sync":                noObject,
	"POST /api/v1/projects/{key}/architecture-source/sync":                 noObject,
	"POST /api/v1/projects/{key}/related":                                  noObject,
	"POST /api/v1/projects/{key}/delivery-rank":                            noObject,
	"POST /api/v1/projects/{key}/results":                                  noObject,
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":                   noObject,
	"POST /api/v1/artifacts/{id}/reviews":                                  noObject,
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":                noObject,
	"POST /api/v1/artifacts/{id}/plan-reviews":                             noObject,
	"POST /api/v1/asks/{id}/answer":                                        noObject,
	"POST /api/v1/asks/{id}/resolve":                                       noObject,
	"POST /api/v1/asks/{id}/decline":                                       noObject,
	"POST /api/v1/asks/{id}/rewrites":                                      noObject,
	"POST /api/v1/asks/{id}/instructed-rewrites":                           noObject,
	"POST /api/v1/definitions":                                             noObject,
	"POST /api/v1/comments/{id}/resolve":                                   noObject,
	"POST /api/v1/comments/{id}/reopen":                                    noObject,
	"POST /api/v1/comments/{id}/deliveries":                                noObject,
	"POST /api/v1/comments/{id}/reject":                                    noObject,
	"POST /api/v1/messages/{id}/deliveries":                                noObject,
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept":               noObject,
	"POST /api/v1/me/agent-tokens":                                         noObject,
	"POST /api/v1/me/inbox/read":                                           noObject,
	"POST /api/v1/me/inbox/read-by-type":                                   noObject,
	"POST /api/v1/me/inbox/dismiss":                                        noObject,
	"POST /api/v1/me/inbox/dismiss-by-type":                                noObject,
	"POST /api/v1/projects":                                                noObject,
	"POST /api/v1/priorities":                                              noObject,
	"POST /api/v1/deploys":                                                 noObject,
	"POST /api/v1/delivery-rank":                                           noObject,
	"POST /api/v1/credential-requests/{id}/approve":                        noObject,
	"POST /api/v1/credential-requests/{id}/deny":                           noObject,
	"POST /api/v1/credential-requests/{id}/dismiss":                        noObject,
	"POST /api/v1/credential-requests/machine-lookup":                      noObject,
	"POST /api/v1/credential-grants/{id}/revoke":                           noObject,
	"POST /api/v1/machine-logins/{id}/revoke":                              noObject,
	"POST /api/v1/signins/{id}/revoke":                                     noObject,
	"POST /api/v1/agents/{session_id}/interrupts":                          noObject,
	"POST /api/v1/artifacts/{id}/restores":                                 noObject,
	"POST /api/v1/issues/{key}/status-writes":                              noObject,
	"POST /api/v1/me/push-subscriptions":                                   noObject,
	"POST /api/v1/search-records/{id}/opened-hits":                         noObject,
	"POST /api/v1/markdown/round-trip":                                     noObject,
	"POST /api/v1/markdown/file-round-trip":                                noObject,
}
