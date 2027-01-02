//go:build testhooks

package asks_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refsindex"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const decisionSession = "s1"

const decisionSessions = `[{"session_id":"s1","title":"Planner","capabilities":["btw","aside","steer"],"last_seen":1}]`

func decisionRefusal(position int, blockType string) string {
	return fmt.Sprintf("body block %d (%s) holds an ask block, which nobody can answer where it stands: "+
		"ask the question in the issue's own document, as an ask block there, or open an ask with "+
		"`dispatch ask`; to show an ask block as an example, put it in a fenced code block",
		position, blockType)
}

var decisionPlacements = []struct {
	name      string
	body      string
	blockType string
	position  int
}{
	{
		name:      "at the top of the body",
		body:      apitest.TheDecisionBlock + "\n",
		blockType: "ask",
		position:  1,
	},
	{
		name:      "in a quote",
		body:      "Lead text.\n\n> :::ask{urgency=\"med\"}\n> Which transport should we expose?\n> :::\n",
		blockType: "blockquote",
		position:  2,
	},
	{
		name: "in a list item",
		body: "Lead text.\n\n- Context for the question\n\n  :::ask{urgency=\"med\"}\n" +
			"  Which transport should we expose?\n  :::\n",
		blockType: "bullet_list",
		position:  2,
	},
	{
		name: "inside a callout",
		body: "Lead text.\n\nMore lead text.\n\n:::callout{kind=\"note\" title=\"Decide\"}\nA note.\n\n" +
			apitest.TheDecisionBlock + "\n:::\n",
		blockType: "callout",
		position:  3,
	},
}

const decisionMatrixRoute = "POST /api/v1/issues/{key}/comments"

type decisionFixture struct {
	handler  http.Handler
	database *store.Store
	issue    string
	document string
	spec     string
	edited   string
	mention  string
	direct   string
	ask      string
	token    string
}

func newDecisionFixture(t *testing.T) *decisionFixture {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, decisionSessions)
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	issue := apitest.CreateInteractionIssue(t, handler, "DECIDE", "Ask blocks", "before")
	fixture := &decisionFixture{handler: handler, database: database, issue: issue.Key, spec: issue.PrimaryArtifactID}

	fixture.document = decisionProjectDocument(t, handler, "DECIDE")
	fixture.edited = apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "before the edit"}, "alice").ID
	fixture.ask = testserver.OpenAskAs(t, handler, issue.Key, decisionSession, "Which transport should we expose?")
	fixture.mention = apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:" + decisionSession}},
	})).ID
	fixture.direct = apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Targeted message.", "target": "session:" + decisionSession, "delivery": "btw",
	}, "alice").ID
	fixture.token = apitest.MintPersonalToken(t, handler, "alice", apitest.ActingTokenName, nil).Token

	testserver.SettledCommentDeliveries(t, database, fixture.mention)
	testserver.AwaitBackgroundWrites(t, served)
	return fixture
}

func decisionProjectDocument(t *testing.T, handler http.Handler, project string) string {
	t.Helper()
	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts", map[string]any{
		"name": "plan.md", "content": "# Plan\n\nbefore\n",
	}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("upload the project document: status=%d body=%s", uploaded.Code, uploaded.Body.String())
	}
	return apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
}

func decisionSessionActor() map[string]any {
	return map[string]any{"kind": "session", "id": decisionSession}
}

type storedByTheWritePaths struct {
	IssueComments    int
	DocumentComments int
	IssueMessages    int
	SessionMessages  int
	Broadcasts       int
	SpecReviews      int
	CommentRows      int
	MessageRows      int
	BroadcastRows    int
	ReviewRows       int
	EditedBody       string
}

func (f *decisionFixture) Stored(t *testing.T) storedByTheWritePaths {
	t.Helper()
	count := func(target string) int {
		response := apitest.DispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
		}
		return len(apitest.DecodeBody[[]json.RawMessage](t, response))
	}
	broadcasts := apitest.WantStatus(t, "list the broadcasts",
		apitest.DispatchRequest(t, f.handler, http.MethodGet, "/api/v2/broadcasts", nil, "alice"), http.StatusOK)
	stored := storedByTheWritePaths{
		IssueComments:    count("/api/v1/issues/" + f.issue + "/comments"),
		DocumentComments: count("/api/v1/artifacts/" + f.document + "/comments"),
		IssueMessages:    count("/api/v1/issues/" + f.issue + "/messages"),
		SessionMessages:  count("/api/v1/agents/" + decisionSession + "/messages"),
		Broadcasts:       apitest.DecodeBody[core.PageForTest[json.RawMessage]](t, broadcasts).Total,
		SpecReviews:      count("/api/v1/artifacts/" + f.spec + "/reviews"),
	}
	if err := f.database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments), (select count(*) from messages),
		       (select count(*) from broadcasts), (select count(*) from artifact_reviews)
	`).Scan(&stored.CommentRows, &stored.MessageRows, &stored.BroadcastRows, &stored.ReviewRows); err != nil {
		t.Fatalf("count the stored rows: %v", err)
	}
	stored.EditedBody = apitest.DecodeBody[conversationkit.CommentReadForTest](t, apitest.DispatchRequest(t, f.handler,
		http.MethodGet, "/api/v1/comments/"+f.edited, nil, "alice")).Comment.Body
	return stored
}

type decisionWrite struct {
	route string
	actor string
	send  func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder
}

func decisionWrites() []decisionWrite {
	return []decisionWrite{
		{"POST /api/v1/issues/{key}/comments", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
				map[string]any{"body": body}, "alice")
		}},
		{"POST /api/v1/issues/{key}/comments", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
				map[string]any{"body": body, "actor": decisionSessionActor()})
		}},
		{"POST /api/v1/issues/{key}/comments", "a person replying under an ask", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
				map[string]any{"body": body, "ask_id": f.ask}, "alice")
		}},
		{"POST /api/v1/artifacts/{id}/comments", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.document+"/comments",
				map[string]any{"body": body}, "alice")
		}},
		{"POST /api/v1/artifacts/{id}/comments", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.document+"/comments",
				map[string]any{"body": body, "actor": decisionSessionActor()})
		}},
		{"PATCH /api/v1/comments/{id}", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPatch, "/api/v1/comments/"+f.edited,
				map[string]any{"body": body}, "alice")
		}},
		{"PATCH /api/v1/comments/{id}", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.handler, http.MethodPatch, "/api/v1/comments/"+f.edited+"?session="+apitest.ActingSession,
				map[string]any{"body": body}, f.token)
		}},
		{"POST /api/v1/comments/{id}/reply", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+f.mention+"/reply",
				map[string]any{"actor": decisionSessionActor(), "attempt": 1, "body": body})
		}},
		{"POST /api/v1/issues/{key}/messages", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages",
				map[string]any{"body": body}, "alice")
		}},
		{"POST /api/v1/issues/{key}/messages", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue+"/messages",
				map[string]any{"body": body, "actor": decisionSessionActor()})
		}},
		{"POST /api/v1/agents/{session_id}/messages", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/agents/"+decisionSession+"/messages",
				map[string]any{"body": body, "delivery": "btw"}, "alice")
		}},
		{"POST /api/v1/agents/{session_id}/messages", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.handler, http.MethodPost,
				"/api/v1/agents/"+decisionSession+"/messages?session="+apitest.ActingSession,
				map[string]any{"body": body, "delivery": "btw"}, f.token)
		}},
		{"POST /api/v1/messages/{id}/reply", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v1/messages/"+f.direct+"/reply",
				map[string]any{"actor": decisionSessionActor(), "attempt": 1, "body": body})
		}},
		{"POST /api/v2/broadcasts", "a person", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.PostBroadcast(t, f.handler, map[string]any{
				"body": body, "delivery": "btw", "session_ids": []string{decisionSession},
			}, "alice")
		}},
		{"POST /api/v2/broadcasts", "an agent", func(t *testing.T, f *decisionFixture, body string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, f.handler, http.MethodPost, "/api/v2/broadcasts?session="+apitest.ActingSession, map[string]any{
				"body": body, "delivery": "btw", "session_ids": []string{decisionSession},
			}, f.token)
		}},
	}
}

func assertDecisionBlockRefused(t *testing.T, request string, response *httptest.ResponseRecorder, want string) {
	t.Helper()
	refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
	if response.Code != http.StatusBadRequest || refusal.Code != "DECISION_BLOCK_IN_BODY" || refusal.Error != want {
		t.Fatalf("%s = %d %s %q, want 400 DECISION_BLOCK_IN_BODY %q",
			request, response.Code, refusal.Code, refusal.Error, want)
	}
}

func TestDecisionBlockIsRefusedOnEveryWriteRoute(t *testing.T) {
	t.Parallel()
	f := newDecisionFixture(t)
	before := f.Stored(t)
	for _, write := range decisionWrites() {
		t.Run(write.route+" as "+write.actor, func(t *testing.T) {
			placements := decisionPlacements[:1]
			if write.route == decisionMatrixRoute {
				placements = decisionPlacements
			}
			for _, placement := range placements {
				t.Run(placement.name, func(t *testing.T) {
					assertDecisionBlockRefused(t, write.route+" as "+write.actor, write.send(t, f, placement.body),
						decisionRefusal(placement.position, placement.blockType))
				})
			}
			if after := f.Stored(t); after != before {
				t.Fatalf("%s as %s stored something: %+v, want the %+v it found",
					write.route, write.actor, after, before)
			}
		})
	}
}

func storeCommentWithADecisionBlock(t *testing.T, database *store.Store, issueKey, body string) string {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	var id string
	var createdAt time.Time
	if err := tx.QueryRow(ctx, `
		insert into comments (issue_key, author, body)
		values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text, created_at
	`, issueKey, body).Scan(&id, &createdAt); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	if _, err := refsindex.IndexItem(ctx, tx, refs.ItemComment, id, body, apitest.TestOrigins, createdAt, nil, nil); err != nil {
		t.Fatalf("index the comment's blocks: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	return id
}

func TestACommentStoredWithADecisionBlockIsStillReadWholeAndIndexedAsAnAsk(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "STORED", "A stored ask block", "before")
	body := "Lead text.\n\n" + apitest.TheDecisionBlock + "\n"
	id := storeCommentWithADecisionBlock(t, database, issue.Key, body)

	read := apitest.DecodeBody[conversationkit.CommentReadForTest](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+id, nil, "alice"))
	if read.Comment.Body != body {
		t.Fatalf("the stored comment reads back %q, want the %q it holds", read.Comment.Body, body)
	}
	listed := apitest.DecodeBody[displaymodel.ItemBlocks](t, apitest.DispatchRequest(t, handler,
		http.MethodGet, "/api/v1/comments/"+id+"/blocks", nil, "alice"))
	asks := []displaymodel.ItemBlock{}
	for _, block := range listed.Blocks {
		if block.Type == "ask" {
			asks = append(asks, block)
		}
	}
	if !listed.Indexed || len(asks) != 1 || asks[0].Text != apitest.TheDecisionBlock {
		t.Fatalf("the stored comment lists %+v (indexed=%v), want its ask block indexed as one `ask` block",
			listed.Blocks, listed.Indexed)
	}
}

var decisionRefusedParse = []struct{ name, body string }{
	{name: "a link reference definition", body: apitest.TheDecisionBlock + "\n\n[a]: http://x\n"},
	{name: "a block of HTML", body: apitest.TheDecisionBlock + "\n\n<!-- legion-outbox:1 -->\n"},
	{name: "a typed block of a type the schema does not declare", body: apitest.TheDecisionBlock + "\n\n:::unknown{#b1}\nBody.\n:::\n"},
	{name: "a quoted line the browser's parser reads as a block of HTML", body: apitest.TheDecisionBlock + "\n\n> </a\t>\n> text\n"},
	{name: "quotes nested past the block bound", body: apitest.TheDecisionBlock + "\n\n" + strings.Repeat("> ", 101) + "deep\n"},
	{
		name: "a table whose short rows would take more padding than one write may add",
		body: apitest.TheDecisionBlock + "\n\n" + strings.Repeat("| a ", 110) + "|\n" +
			strings.Repeat("| - ", 110) + "|\n" + strings.Repeat("| x |\n", 95),
	},
}

func decisionAtTheTop() string { return decisionRefusal(1, "ask") }

func TestADecisionBlockIsRefusedInABodyTheParserRefuses(t *testing.T) {
	t.Parallel()
	f := newDecisionFixture(t)
	onEveryRoute := decisionRefusedParse[0]
	before := f.Stored(t)
	for _, write := range decisionWrites() {
		t.Run(write.route+" as "+write.actor, func(t *testing.T) {
			assertDecisionBlockRefused(t, write.route+" as "+write.actor,
				write.send(t, f, onEveryRoute.body), decisionAtTheTop())
			if after := f.Stored(t); after != before {
				t.Fatalf("%s as %s stored something: %+v, want the %+v it found",
					write.route, write.actor, after, before)
			}
		})
	}
	for _, refused := range decisionRefusedParse {
		t.Run("a comment holding "+refused.name, func(t *testing.T) {
			assertDecisionBlockRefused(t, "POST /api/v1/issues/{key}/comments", apitest.DispatchRequest(t, f.handler,
				http.MethodPost, "/api/v1/issues/"+f.issue+"/comments",
				map[string]any{"body": refused.body}, "alice"), decisionAtTheTop())
		})
	}
}

func TestACommentOfLoneCarriageReturnsIsStoredWithLineFeeds(t *testing.T) {
	t.Parallel()
	f := newDecisionFixture(t)
	before := f.Stored(t)
	body := "Which one?\r\r- REST: the platform's own\r- gRPC: streaming\r"
	want := "Which one?\n\n- REST: the platform's own\n- gRPC: streaming\n"
	created := apitest.CreateThreadComment(t, f.handler, f.issue, map[string]any{"body": body}, "alice")

	read := apitest.DecodeBody[conversationkit.CommentReadForTest](t, apitest.DispatchRequest(t, f.handler,
		http.MethodGet, "/api/v1/comments/"+created.ID, nil, "alice"))
	if read.Comment.Body != want {
		t.Fatalf("the stored comment reads back %q, want the %q its carriage returns are stored as", read.Comment.Body, want)
	}
	if after := f.Stored(t); after.IssueComments != before.IssueComments+1 || after.CommentRows != before.CommentRows+1 {
		t.Fatalf("the store holds %+v, want the one comment more than the %+v it found", after, before)
	}
}

func TestAReviewReasonHoldingADecisionBlockIsStored(t *testing.T) {
	t.Parallel()
	f := newDecisionFixture(t)
	before := f.Stored(t)
	withNoRequest := "The transport is still open.\n\n" + apitest.TheDecisionBlock
	answering := "Answering the request.\n\n" + apitest.TheDecisionBlock
	write := func(reason string) {
		t.Helper()
		written := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.spec+"/reviews",
			map[string]any{"state": "changes_requested", "reason": reason}, "alice")
		if written.Code != http.StatusCreated {
			t.Fatalf("the review answered %d %s, want the reason stored", written.Code, written.Body.String())
		}
	}
	write(withNoRequest)
	requested := apitest.SessionRequest(t, f.handler, http.MethodPost,
		"/api/v1/artifacts/"+f.spec+"/approval-requests", map[string]any{"actor": decisionSessionActor()})
	if requested.Code != http.StatusCreated {
		t.Fatalf("requesting approval answered %d %s, want the request open", requested.Code, requested.Body.String())
	}
	write(answering)
	reviews := apitest.DecodeBody[[]model.ArtifactReview](t, apitest.DispatchRequest(t, f.handler,
		http.MethodGet, "/api/v1/artifacts/"+f.spec+"/reviews", nil, "alice"))
	stored := make([]string, 0, len(reviews))
	for _, review := range reviews {
		if review.Reason != nil {
			stored = append(stored, *review.Reason)
		}
	}
	if !slices.Contains(stored, withNoRequest) || !slices.Contains(stored, answering) {
		t.Fatalf("the reviews list holds the reasons %q, want both byte for byte", stored)
	}
	if after := f.Stored(t); after.SpecReviews != before.SpecReviews+2 || after.ReviewRows != before.ReviewRows+2 {
		t.Fatalf("the store holds %+v, want the two reviews more than the %+v it found", after, before)
	}
}

func TestADocumentWriteStillTakesADecisionBlockTheBodyRoutesRefuse(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "DOCASK", "Ask blocks in documents", "before")
	content := "# Plan\n\n" + apitest.TheDecisionBlock + "\n"

	uploaded := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/DOCASK/artifacts",
		map[string]any{"name": "plan.md", "content": content}, "alice")
	if uploaded.Code != http.StatusCreated {
		t.Fatalf("the document write answered %d %s, want the ask block stored",
			uploaded.Code, uploaded.Body.String())
	}
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, uploaded).Artifact.ID
	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+document+"?include=text", nil, "alice").Body.String()
	if !strings.Contains(text, ":::ask{") || !strings.Contains(text, "Which transport should we expose?") {
		t.Fatalf("the document reads back %q, want the ask block it was written with", text)
	}

	assertDecisionBlockRefused(t, "POST /api/v1/issues/{key}/comments", apitest.DispatchRequest(t, handler,
		http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": content}, "alice"), decisionRefusal(2, "ask"))

	html := slices.IndexFunc(decisionRefusedParse, func(row struct{ name, body string }) bool { return row.name == "a block of HTML" })
	refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/DOCASK/artifacts",
		map[string]any{"name": "refused.md", "content": decisionRefusedParse[html].body}, "alice")
	body := apitest.DecodeBody[apitest.RefusalAnswer](t, refused)
	if refused.Code != http.StatusBadRequest || body.Code == "DECISION_BLOCK_IN_BODY" {
		t.Fatalf("the document write answered %d %s %q, want the markdown's own refusal",
			refused.Code, body.Code, body.Error)
	}
}
