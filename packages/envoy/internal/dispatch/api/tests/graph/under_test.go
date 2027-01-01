//go:build testhooks

package graph_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

type placedUnder struct{ Kind, ID string }

func currentPartOf(t *testing.T, database *store.Store, kind, id string) []placedUnder {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select held.to_kind, held.to_id from (
			select distinct on (t.to_kind, t.to_id) t.to_kind, t.to_id, t.asserted
			from graph_tuples t
			where t.from_kind = $1 and t.from_id = $2 and t.kind = 'part_of' and t.to_kind <> 'value'
			order by t.to_kind, t.to_id, t.seq desc
		) held
		where held.asserted
		order by held.to_kind, held.to_id
	`, kind, id)
	if err != nil {
		t.Fatalf("read the current part_of of %s %s: %v", kind, id, err)
	}
	placed, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (placedUnder, error) {
		var held placedUnder
		return held, row.Scan(&held.Kind, &held.ID)
	})
	if err != nil {
		t.Fatalf("read the current part_of of %s %s: %v", kind, id, err)
	}
	return placed
}

func partOfRows(t *testing.T, database *store.Store, kind, id string) int64 {
	t.Helper()
	return apitest.CountRows(t, database, `select count(*) from graph_tuples where from_kind = $1 and from_id = $2 and kind = 'part_of'`, kind, id)
}

func eventUnder(t *testing.T, database *store.Store, eventType, id string) (under string, present bool) {
	t.Helper()
	var payload []byte
	if err := database.Pool.QueryRow(context.Background(), `
		select payload from events where type = $1 and payload->>'id' = $2 order by id desc limit 1
	`, eventType, id).Scan(&payload); err != nil {
		t.Fatalf("read the %s event of %s: %v", eventType, id, err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatalf("decode the %s event of %s: %v", eventType, id, err)
	}
	raw, present := fields["under"]
	if present {
		if err := json.Unmarshal(raw, &under); err != nil {
			t.Fatalf("decode under of the %s event of %s: %v", eventType, id, err)
		}
	}
	return under, present
}

type underFixture struct {
	handler            http.Handler
	database           *store.Store
	deps               core.Deps
	issue, other, spec string
	comment, message   string
	ask, otherComment  string
	deletedComment     string
	deletedMessage     string
	privateComment     string
	privateCommentRef  string
	missingComment     string
	missingCommentRef  string
	otherCommentRef    string
	deletedCommentRef  string
	deletedMessageRef  string
	commentRef, askRef string
	messageRef         string
}

func newUnderFixture(t *testing.T) underFixture {
	t.Helper()
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{})
	f := underFixture{handler: handler, database: database, deps: deps}
	created := apitest.CreateInteractionIssue(t, handler, "CORE", "A tree", "A spec")
	f.issue, f.spec = created.Key, created.PrimaryArtifactID
	f.other = createUnderIssue(t, handler, "CORE", "Another issue")
	f.comment = postUnderComment(t, handler, f.issue, "alice", map[string]any{"body": "A thought."})
	f.otherComment = postUnderComment(t, handler, f.other, "alice", map[string]any{"body": "A thought elsewhere."})
	f.deletedComment = postUnderComment(t, handler, f.issue, "alice", map[string]any{"body": "A thought taken back."})
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v1/comments/"+f.deletedComment, nil, "alice"); response.Code != http.StatusOK {
		t.Fatalf("delete the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	f.message = postUnderMessage(t, handler, f.issue, "A message.")
	f.deletedMessage = postUnderMessage(t, handler, f.issue, "A message taken back.")
	if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+f.deletedMessage, map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("delete the message: status=%d body=%s", response.Code, response.Body.String())
	}
	f.ask = testserver.OpenAskAs(t, handler, f.issue, "session-0123456789abcdef", "First question?")
	vault := apitest.CreateInteractionIssue(t, handler, "VAULT", "A private issue", "A spec").Key
	f.privateComment = postUnderComment(t, handler, vault, "alice", map[string]any{"body": "A private thought."})
	testserver.MakeMessageProjectPrivate(t, deps)
	f.missingComment = uuid.NewString()
	f.commentRef = "dispatch://" + f.issue + "/comment/" + f.comment
	f.askRef = "dispatch://" + f.issue + "/ask/" + f.ask
	f.messageRef = "dispatch://" + f.issue + "/message/" + f.message
	f.otherCommentRef = "dispatch://" + f.other + "/comment/" + f.otherComment
	f.deletedCommentRef = "dispatch://" + f.issue + "/comment/" + f.deletedComment
	f.deletedMessageRef = "dispatch://" + f.issue + "/message/" + f.deletedMessage
	f.privateCommentRef = "dispatch://" + vault + "/comment/" + f.privateComment
	f.missingCommentRef = "dispatch://" + f.issue + "/comment/" + f.missingComment
	return f
}

func createUnderIssue(t *testing.T, handler http.Handler, project, title string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, response).Key
}

func postUnderComment(t *testing.T, handler http.Handler, issue, login string, body map[string]any) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", body, login)
	if response.Code != http.StatusCreated {
		t.Fatalf("write the comment: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, response).ID
}

func postUnderMessage(t *testing.T, handler http.Handler, issue, body string) string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("write the message: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[model.Message](t, response).ID
}

type writtenUnder struct {
	ID      string  `json:"id"`
	Under   *string `json:"under"`
	ReplyTo *string `json:"reply_to"`
	Answers *string `json:"answers"`
	AskID   *string `json:"ask_id"`
}

func TestAnAskWrittenUnderANodeOfItsIssueStandsUnderItByOnePartOf(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	for _, target := range []struct {
		name, under string
		want        placedUnder
	}{
		{"the issue itself", "dispatch://" + f.issue, placedUnder{"issue", f.issue}},
		{"an ask", f.askRef, placedUnder{"ask", f.ask}},
		{"a comment", f.commentRef, placedUnder{"comment", f.comment}},
		{"a message", f.messageRef, placedUnder{"message", f.message}},
	} {
		for _, version := range []string{"v1", "v2"} {
			t.Run(target.name+" on "+version, func(t *testing.T) {
				response := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/"+version+"/issues/"+f.issue+"/asks", map[string]any{
					"question": "What does " + target.name + " leave open?",
					"under":    target.under,
					"actor":    apitest.SessionActor(),
				})
				if response.Code != http.StatusCreated {
					t.Fatalf("open the ask: status=%d body=%s", response.Code, response.Body.String())
				}
				written := apitest.DecodeBody[writtenUnder](t, response)
				if written.Under == nil || *written.Under != target.under {
					t.Errorf("the answer carries under %v, want %q: %s", written.Under, target.under, response.Body.String())
				}
				if placed := currentPartOf(t, f.database, "ask", written.ID); !slices.Equal(placed, []placedUnder{target.want}) {
					t.Errorf("the ask's current part_of is %v, want exactly %v", placed, target.want)
				}
				if rows := partOfRows(t, f.database, "ask", written.ID); rows != 1 {
					t.Errorf("the store holds %d part_of rows from the ask, want 1", rows)
				}
				if under, present := eventUnder(t, f.database, "ask.opened", written.ID); !present || under != target.under {
					t.Errorf("ask.opened carries under %q (present %t), want %q", under, present, target.under)
				}
			})
		}
	}
}

func TestACommentWrittenUnderItsIssueStandsAtTheTopOfTheTreeByOnePartOf(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			under := "dispatch://" + f.issue
			response := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/"+version+"/issues/"+f.issue+"/comments", map[string]any{
				"body": "What I want to build.", "under": under,
			}, "alice")
			if response.Code != http.StatusCreated {
				t.Fatalf("write the comment: status=%d body=%s", response.Code, response.Body.String())
			}
			written := apitest.DecodeBody[writtenUnder](t, response)
			if written.Under == nil || *written.Under != under {
				t.Errorf("the answer carries under %v, want %q: %s", written.Under, under, response.Body.String())
			}
			if written.ReplyTo != nil || written.Answers != nil || written.AskID != nil {
				t.Errorf("a comment at the top of the tree is no reply: %s", response.Body.String())
			}
			if placed := currentPartOf(t, f.database, "comment", written.ID); !slices.Equal(placed, []placedUnder{{"issue", f.issue}}) {
				t.Errorf("the comment's current part_of is %v, want exactly the issue", placed)
			}
			if rows := partOfRows(t, f.database, "comment", written.ID); rows != 1 {
				t.Errorf("the store holds %d part_of rows from the comment, want 1", rows)
			}
			if got, present := eventUnder(t, f.database, "comment.created", written.ID); !present || got != under {
				t.Errorf("comment.created carries under %q (present %t), want %q", got, present, under)
			}
		})
	}
}

func TestACommentUnderACommentOrAnAskIsTheReplyItWouldBeToday(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	for _, target := range []struct {
		name, under string
		today       map[string]any
	}{
		{"a comment", f.commentRef, map[string]any{"reply_to": f.comment}},
		{"an ask", f.askRef, map[string]any{"ask_id": f.ask}},
	} {
		t.Run(target.name, func(t *testing.T) {
			todayBody := map[string]any{"body": "A reply."}
			for key, value := range target.today {
				todayBody[key] = value
			}
			today := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", todayBody, "alice")
			under := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", map[string]any{
				"body": "A reply.", "under": target.under,
			}, "alice")
			if today.Code != http.StatusCreated || under.Code != http.StatusCreated {
				t.Fatalf("write the replies: today %d %s; under %d %s", today.Code, today.Body.String(), under.Code, under.Body.String())
			}
			was, is := apitest.DecodeBody[writtenUnder](t, today), apitest.DecodeBody[writtenUnder](t, under)
			if is.Under != nil {
				t.Errorf("a reply carries under %q: its reply fields place it", *is.Under)
			}
			if !samePointer(was.ReplyTo, is.ReplyTo) || !samePointer(was.Answers, is.Answers) || !samePointer(was.AskID, is.AskID) {
				t.Errorf("under %s made reply_to %v answers %v ask_id %v, want the reply's %v %v %v",
					target.name, core.Deref(is.ReplyTo), core.Deref(is.Answers), core.Deref(is.AskID), core.Deref(was.ReplyTo), core.Deref(was.Answers), core.Deref(was.AskID))
			}
			if placed := currentPartOf(t, f.database, "comment", is.ID); len(placed) != 0 {
				t.Errorf("a reply stands by its reply fields, yet holds part_of %v", placed)
			}
			if got, present := eventUnder(t, f.database, "comment.created", is.ID); present {
				t.Errorf("comment.created of a reply carries under %q", got)
			}
		})
	}
	refused := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", map[string]any{
		"body": "A reply.", "under": f.messageRef,
	}, "alice")
	if want := "POST /api/v2/issues/" + f.issue + "/messages and in_reply_to " + f.message; refused.Code != http.StatusBadRequest ||
		!strings.Contains(refused.Body.String(), want) {
		t.Errorf("a comment under a message: status=%d body=%s, want 400 naming the message's reply route, %q", refused.Code, refused.Body.String(), want)
	}
}

func samePointer(a, b *string) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

func TestUnderThatNamesNoNodeTheWriterMayStandUnderIsRefusedAlike(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	hidden := testserver.SeedAuthorOnlyComment(t, f.database, f.issue, model.Actor{Kind: "user", ID: "carol"}, "A remark carol keeps.")
	for _, route := range []struct {
		name, path string
		body       map[string]any
	}{
		{"an ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{"question": "Which one?"}},
		{"a comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "This one."}},
	} {
		t.Run(route.name, func(t *testing.T) {
			var first string
			partOf := `select count(*) from graph_tuples where kind = 'part_of' and from_kind in ('ask', 'comment')`
			before := apitest.CountRows(t, f.database, partOf)
			for _, target := range []struct{ name, under string }{
				{"missing", f.missingCommentRef},
				{"deleted comment", f.deletedCommentRef},
				{"deleted message", f.deletedMessageRef},
				{"of another issue", f.otherCommentRef},
				{"another issue itself", "dispatch://" + f.other},
				{"of another project", f.privateCommentRef},
				{"kept for its author alone", "dispatch://" + f.issue + "/comment/" + hidden},
				{"no address", "a thought"},
				{"a page of the issue", "dispatch://" + f.issue + "/log"},
				{"the issue with a trailing space", "dispatch://" + f.issue + " "},
				{"a block of a comment", f.commentRef + "#b-b2"},
				{"a comment's id in capitals", "dispatch://" + f.issue + "/comment/" + strings.ToUpper(f.comment)},
			} {
				body := map[string]any{"under": target.under}
				for key, value := range route.body {
					body[key] = value
				}
				response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "bob")
				if response.Code != http.StatusBadRequest {
					t.Errorf("%s: status=%d body=%s, want 400", target.name, response.Code, response.Body.String())
					continue
				}
				if !strings.Contains(response.Body.String(), `"code":"UNDER_INPUT"`) {
					t.Errorf("%s: body=%s, want UNDER_INPUT", target.name, response.Body.String())
				}
				switch {
				case first == "":
					first = response.Body.String()
				case response.Body.String() != first:
					t.Errorf("%s answers %s, unlike %s: a refusal says which case it was", target.name, response.Body.String(), first)
				}
			}
			if rows := apitest.CountRows(t, f.database, partOf); rows != before {
				t.Errorf("the refusals left %d part_of rows from asks and comments, and %d were there before", rows, before)
			}
			body := map[string]any{"under": "dispatch://" + f.issue}
			for key, value := range route.body {
				body[key] = value
			}
			if response := apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "bob"); response.Code != http.StatusCreated {
				t.Errorf("the same writer under the issue itself: status=%d body=%s, want 201", response.Code, response.Body.String())
			}
		})
	}
}

func TestUnderWaitsForADeleteOfItsTargetThatHoldsTheIssue(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	ctx := context.Background()
	for _, route := range []struct {
		name, path string
		body       map[string]any
	}{
		{"an ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{"question": "Still?"}},
		{"a comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "Still."}},
	} {
		t.Run(route.name, func(t *testing.T) {
			target := postUnderComment(t, f.handler, f.issue, "alice", map[string]any{"body": "Soon taken back."})
			holder, err := f.database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner(f.issue)); err != nil {
				t.Fatalf("hold the issue: %v", err)
			}
			if _, err := holder.Exec(ctx, `update comments set deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb, body = '' where id = $1`, target); err != nil {
				t.Fatalf("delete the target under the issue's lock: %v", err)
			}
			body := map[string]any{"under": "dispatch://" + f.issue + "/comment/" + target}
			for key, value := range route.body {
				body[key] = value
			}
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() { answered <- apitest.DispatchRequest(t, f.handler, http.MethodPost, route.path, body, "alice") }()
			apitest.AwaitLockWaiters(t, f.database, 1)
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("commit the delete: %v", err)
			}
			response := apitest.AwaitAnswer(t, answered, "the write under the deleted comment")
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"UNDER_INPUT"`) {
				t.Errorf("a write under a comment deleted while it waited: status=%d body=%s, want 400 UNDER_INPUT", response.Code, response.Body.String())
			}
		})
	}
}

func TestUnderIsRefusedWhereNoTreeTakesIt(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	issueRef := "dispatch://" + f.issue
	document := testserver.CreateProjectDocument(t, f.handler, "CORE", "Notes", "# Notes\n\nA note.\n")
	for _, refused := range []struct {
		name, path string
		body       map[string]any
		code       string
	}{
		{"an anchored ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{
			"question": "Quoted?", "under": issueRef, "anchor": map[string]any{"artifact": f.spec, "quote": "A spec"},
		}, "INVALID_ASK"},
		{"an anchored comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Quoted.", "under": issueRef, "anchor": map[string]any{"artifact": f.spec, "quote": "A spec"},
		}, "INVALID_COMMENT"},
		{"a reply naming its parent twice", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Twice.", "under": issueRef, "reply_to": f.comment,
		}, "INVALID_COMMENT"},
		{"an ask reply naming its parent twice", "/api/v2/issues/" + f.issue + "/comments", map[string]any{
			"body": "Twice.", "under": issueRef, "ask_id": f.ask,
		}, "INVALID_COMMENT"},
		{"an ask on a project document", "/api/v2/artifacts/" + document.ID + "/asks", map[string]any{
			"question": "Noted?", "under": issueRef,
		}, "INVALID_ASK"},
		{"a comment on a project document", "/api/v2/artifacts/" + document.ID + "/comments", map[string]any{
			"body": "Noted.", "under": issueRef,
		}, "INVALID_COMMENT"},
	} {
		response := apitest.DispatchRequest(t, f.handler, http.MethodPost, refused.path, refused.body, "alice")
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"`+refused.code+`"`) {
			t.Errorf("%s: status=%d body=%s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
}

var (
	fingerprintUUID = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	fingerprintTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}(:\d{2})?)?`)
)

func fingerprintOf(value any, key string) any {
	switch held := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(held))
		for name, inner := range held {
			out[name] = fingerprintOf(inner, name)
		}
		return out
	case []any:
		out := make([]any, len(held))
		for index, inner := range held {
			out[index] = fingerprintOf(inner, key)
		}
		return out
	case string:
		return fingerprintTime.ReplaceAllString(fingerprintUUID.ReplaceAllString(held, "<uuid>"), "<time>")
	case float64:
		if key == "id" || key == "seq" || strings.HasSuffix(key, "_id") || strings.HasSuffix(key, "_event") {
			return "<n>"
		}
	}
	return value
}

func fingerprintJSON(t *testing.T, raw []byte) any {
	t.Helper()
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return fingerprintOf(value, "")
}

func storedFingerprint(t *testing.T, database *store.Store, kind, id, row string) map[string]any {
	t.Helper()
	ctx := context.Background()
	var stored, node, tuples, payload []byte
	if err := database.Pool.QueryRow(ctx, row, id).Scan(&stored); err != nil {
		t.Fatalf("read the %s row %s: %v", kind, id, err)
	}
	if err := database.Pool.QueryRow(ctx, `
		select jsonb_build_object('kind', n.kind, 'supertag', n.supertag, 'visibility', n.visibility, 'state', n.state,
		                          'attributes', n.attributes, 'project', n.project_key, 'parties', n.parties)
		from graph_nodes n where n.kind = $1 and n.id = $2
	`, kind, id).Scan(&node); err != nil {
		t.Fatalf("read the %s node %s: %v", kind, id, err)
	}
	created := kind + ".opened"
	if kind == "comment" {
		created = "comment.created"
	}
	if err := database.Pool.QueryRow(ctx, `
		with created as (select e.id, e.payload from events e where e.type = $3 and e.payload->>'id' = $2 order by e.id limit 1)
		select coalesce((
			select jsonb_agg(jsonb_build_array(t.kind, t.to_kind, t.to_id, t.asserted) order by t.kind, t.to_kind, t.to_id, t.seq)
			from graph_tuples t
			where t.from_kind = $1 and t.from_id = $2 and t.source_event = (select created.id from created)
		), '[]'::jsonb), (select created.payload from created)
	`, kind, id, created).Scan(&tuples, &payload); err != nil {
		t.Fatalf("read the facts of %s %s: %v", kind, id, err)
	}
	return map[string]any{
		"row": fingerprintJSON(t, stored), "node": fingerprintJSON(t, node),
		"tuples": fingerprintJSON(t, tuples), "event": fingerprintJSON(t, payload),
	}
}

const (
	askRowFingerprint = `select to_jsonb(a) from (
		select id, issue_key, artifact_id, author, question, options, multiple, urgency, anchor, kind, state,
		       created_at, node_kind, node_address, asked_of
		from asks where id = $1) a`
	commentRowFingerprint = `select to_jsonb(c) from (
		select id, issue_key, artifact_id, author, body, anchor, reply_to, ask_id, turn, suggestion, replies_to_block,
		       replies_to_quote, replies_to_occurrence, answers, node_kind, node_address, created_at
		from comments where id = $1) c`
)

// TestAWriteWithoutUnderAnswersAndStoresWhatItDidBefore holds the answer, the row, the node, the
// tuples and the event of each create that names no under to the fingerprint the same requests
// left before under existed, recorded in testdata/under_absent_fingerprint.json.
//
// If this test fails because it is brittle, delete it.
func TestAWriteWithoutUnderAnswersAndStoresWhatItDidBefore(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	got := map[string]any{}
	for _, write := range []struct {
		name, path, login, kind string
		body                    map[string]any
	}{
		{"ask v1", "/api/v1/issues/" + f.issue + "/asks", "", "ask", map[string]any{"question": "Which way?", "options": []map[string]string{{"label": "Left"}}, "actor": apitest.SessionActor()}},
		{"ask v2", "/api/v2/issues/" + f.issue + "/asks", "", "ask", map[string]any{"question": "Which way now?", "actor": apitest.SessionActor()}},
		{"comment v1", "/api/v1/issues/" + f.issue + "/comments", "alice", "comment", map[string]any{"body": "A root."}},
		{"comment v2", "/api/v2/issues/" + f.issue + "/comments", "alice", "comment", map[string]any{"body": "A root again."}},
		{"reply", "/api/v2/issues/" + f.issue + "/comments", "alice", "comment", map[string]any{"body": "A reply.", "reply_to": f.comment}},
		{"ask reply", "/api/v2/issues/" + f.issue + "/comments", "alice", "comment", map[string]any{"body": "An answer in words.", "ask_id": f.ask}},
	} {
		var response *httptest.ResponseRecorder
		if write.login == "" {
			response = apitest.SessionRequest(t, f.handler, http.MethodPost, write.path, write.body)
		} else {
			response = apitest.DispatchRequest(t, f.handler, http.MethodPost, write.path, write.body, write.login)
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", write.name, response.Code, response.Body.String())
		}
		id := apitest.DecodeBody[writtenUnder](t, response).ID
		row := askRowFingerprint
		if write.kind == "comment" {
			row = commentRowFingerprint
		}
		fingerprint := storedFingerprint(t, f.database, write.kind, id, row)
		fingerprint["answer"] = fingerprintJSON(t, response.Body.Bytes())
		got[write.name] = fingerprint
	}
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatalf("encode the fingerprint: %v", err)
	}
	want, err := os.ReadFile(filepath.Join("testdata", "under_absent_fingerprint.json"))
	if err != nil {
		t.Fatalf("read the fingerprint recorded before under: %v; this run's fingerprint is:\n%s", err, encoded)
	}
	if !bytes.Equal(bytes.TrimSpace(want), bytes.TrimSpace(encoded)) {
		t.Errorf("a write without under answers or stores otherwise than before under existed; this run's fingerprint is:\n%s", encoded)
	}
}

func TestTheCensusAgreesOverAsksAndCommentsWrittenUnderTheirIssue(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	for _, under := range []string{"dispatch://" + f.issue, f.askRef, f.commentRef, f.messageRef} {
		response := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
			"question": "What stands under " + under + "?", "under": under, "actor": apitest.SessionActor(),
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("open the ask under %s: status=%d body=%s", under, response.Code, response.Body.String())
		}
	}
	postUnderComment(t, f.handler, f.issue, "alice", map[string]any{"body": "At the top of the tree.", "under": "dispatch://" + f.issue})
	if rows := apitest.CountRows(t, f.database, `select count(*) from graph_tuples where kind = 'part_of' and from_kind in ('ask', 'comment')`); rows != 5 {
		t.Fatalf("the writes left %d part_of rows from asks and comments, want the 5 the census reads", rows)
	}
	apitest.RequireTheCensusAgreesOver(t, f.database, "over asks and a comment written under nodes of their issue")
}

func TestARepeatOfAWriteUnderItsIssueAnswersUnderAgain(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	under := "dispatch://" + f.issue
	for _, write := range []struct {
		name, path string
		body       map[string]any
	}{
		{"an ask", "/api/v2/issues/" + f.issue + "/asks", map[string]any{"question": "Asked once?", "under": under}},
		{"a comment", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "Said once.", "under": under}},
	} {
		t.Run(write.name, func(t *testing.T) {
			key := "under-repeat-" + uuid.NewString()
			first := apitest.KeyedRequest(t, f.handler, http.MethodPost, write.path, write.body, "alice", key)
			again := apitest.KeyedRequest(t, f.handler, http.MethodPost, write.path, write.body, "alice", key)
			if first.Code != http.StatusCreated || again.Code != http.StatusCreated {
				t.Fatalf("write and repeat: %d %s; %d %s", first.Code, first.Body.String(), again.Code, again.Body.String())
			}
			was, is := apitest.DecodeBody[writtenUnder](t, first), apitest.DecodeBody[writtenUnder](t, again)
			if is.ID != was.ID {
				t.Fatalf("the repeat answers %s, not the %s it wrote", is.ID, was.ID)
			}
			if is.Under == nil || *is.Under != under {
				t.Errorf("the repeat answers under %v, want %q as the write did: %s", is.Under, under, again.Body.String())
			}
		})
	}
}

func TestARepeatAfterALostAnswerOfACommentUnderItsIssueAnswersUnderAgain(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	ctx := context.Background()
	if _, err := f.database.Pool.Exec(ctx, `create function lose_under_answer() returns trigger language plpgsql as $$ begin raise exception 'the test loses the answer'; end $$;
		create trigger lose_under_answer before update on request_keys for each row when (new.idempotency_key like 'under-lost-%' and new.status is not null) execute function lose_under_answer()`); err != nil {
		t.Fatal(err)
	}
	under := "dispatch://" + f.issue
	writes := []struct {
		name, path string
		body       map[string]any
	}{
		{"a comment", "/api/v1/issues/" + f.issue + "/comments", map[string]any{"body": "Said once.", "under": under}},
		{"a comment by v2", "/api/v2/issues/" + f.issue + "/comments", map[string]any{"body": "Said once more.", "under": under}},
	}
	keys, ids := map[string]string{}, map[string]string{}
	for _, write := range writes {
		keys[write.name] = "under-lost-" + uuid.NewString()
		first := apitest.KeyedRequest(t, f.handler, http.MethodPost, write.path, write.body, "alice", keys[write.name])
		if first.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s, want 201", write.name, first.Code, first.Body.String())
		}
		ids[write.name] = apitest.DecodeBody[writtenUnder](t, first).ID
	}
	if _, err := f.database.Pool.Exec(ctx, `drop trigger lose_under_answer on request_keys; update request_keys set leased_at=now()-interval '1 hour' where idempotency_key like 'under-lost-%'`); err != nil {
		t.Fatal(err)
	}
	for _, write := range writes {
		again := apitest.KeyedRequest(t, f.handler, http.MethodPost, write.path, write.body, "alice", keys[write.name])
		if again.Code != http.StatusCreated {
			t.Fatalf("%s repeated: status=%d body=%s, want 201", write.name, again.Code, again.Body.String())
		}
		is := apitest.DecodeBody[writtenUnder](t, again)
		if is.ID != ids[write.name] {
			t.Errorf("%s: the repeat answers %s, not the %s it wrote", write.name, is.ID, ids[write.name])
		}
		if is.Under == nil || *is.Under != under {
			t.Errorf("%s: the repeat after a lost answer answers under %v, want %q: %s", write.name, is.Under, under, again.Body.String())
		}
	}
}

func TestUnderTakesANodeOfAListedKindThatNamesItsIssue(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	ctx := context.Background()
	const kind = "testnode"
	kinds := append(slices.Clone(conversationkit.UnderNodeKindsForTest), kind)
	alice := model.Actor{Kind: "user", ID: "alice"}
	seed := func(project, visibility, state string, parties []string, ofIssue ...bool) string {
		t.Helper()
		return seedUnderNode(t, f.database, f.issue, kind, project, visibility, state, parties, ofIssue...)
	}
	held := seed("CORE", "project", "live", nil, true)
	for _, refused := range []struct{ name, id string }{
		{"named by no node", uuid.NewString()},
		{"naming no issue", seed("CORE", "project", "live", nil)},
		{"moved off the issue", seed("CORE", "project", "live", nil, true, false)},
		{"gone", seed("CORE", "project", "gone", nil, true)},
		{"kept for its author alone", seed("CORE", "author", "live", nil, true)},
		{"kept for its parties", seed("CORE", "project", "live", []string{"person:alice"}, true)},
		{"of another project", seed("VAULT", "project", "live", nil, true)},
	} {
		if place, err := conversationkit.ResolveUnderForTest(ctx, f.database.Pool, alice, f.issue, "dispatch://"+kind+"/"+refused.id, kinds); err != nil || place != nil {
			t.Errorf("a %s node %s resolves to %+v (%v), want nothing", kind, refused.name, place, err)
		}
	}
	place, err := conversationkit.ResolveUnderForTest(ctx, f.database.Pool, alice, f.issue, "dispatch://"+kind+"/"+held, kinds)
	if err != nil || place == nil || place.FieldsForTest() != [3]string{kind, held, "dispatch://" + kind + "/" + held} {
		t.Fatalf("a live %s node of the issue resolves to %+v (%v), want it", kind, place, err)
	}
	if tuples := place.TuplesForTest(graphstore.KindComment, f.comment, alice, time.Now()); len(tuples) != 1 ||
		tuples[0].Kind != graphstore.TuplePartOf || tuples[0].ToKind != kind || tuples[0].ToID != held || !tuples[0].Asserted {
		t.Errorf("the place states %+v, want one asserted part_of to the %s node", tuples, kind)
	}
	if place, err := conversationkit.ResolveUnderForTest(ctx, f.database.Pool, alice, f.issue, "dispatch://"+kind+"/"+held, conversationkit.UnderNodeKindsForTest); err != nil || place != nil {
		t.Errorf("the kinds the routes pass take a %s node, which they do not list: %+v (%v)", kind, place, err)
	}
}

func seedUnderNode(t *testing.T, database *store.Store, issue, kind, project, visibility, state string, parties []string, ofIssue ...bool) string {
	t.Helper()
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := database.Pool.Exec(ctx, `
		insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, project_key, parties)
		values ($1, $2, $1, $3, $4, now(), '{"kind":"user","id":"alice"}', 0, $5, $6)
	`, kind, id, visibility, state, project, parties); err != nil {
		t.Fatalf("seed the %s node: %v", kind, err)
	}
	for _, asserted := range ofIssue {
		if _, err := database.Pool.Exec(ctx, `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'of_issue', 'issue', $3, now(), '{"kind":"user","id":"alice"}', 0, $4)
		`, kind, id, issue, asserted); err != nil {
			t.Fatalf("seed the of_issue of the %s node: %v", kind, err)
		}
	}
	return id
}

func TestAnAskAndACommentUnderARejectedRequirementOrCheckKeepTheirPlaceThroughItsRestore(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	requirement := rig.requirement("bob", rig.source())
	check := rig.check("bob", requirement.Address)
	goneCheck := rig.write("bob rejects the check", "bob", nodeOp("delete", check))[0]
	goneRequirement := rig.write("bob rejects the requirement", "bob", nodeOp("delete", requirement))[0]
	if goneCheck.State != graphstore.StateGone || goneRequirement.State != graphstore.StateGone {
		t.Fatalf("the rejected check and requirement are %s and %s, want gone", goneCheck.State, goneRequirement.State)
	}
	type reason struct{ name, kind, id, under string }
	var reasons []reason
	for _, node := range []nodeOperationAnswer{goneRequirement, goneCheck} {
		for _, write := range []struct {
			kind, path string
			body       map[string]any
		}{
			{graphstore.KindComment, "/api/v2/issues/" + rig.issue + "/comments", map[string]any{"body": "Why was it rejected?", "under": node.Address}},
			{graphstore.KindAsk, "/api/v2/issues/" + rig.issue + "/asks", map[string]any{"question": "Why was it rejected?", "under": node.Address, "actor": apitest.SessionActor()}},
		} {
			name := "a " + write.kind + " under the rejected " + node.Address
			var response *httptest.ResponseRecorder
			if write.kind == graphstore.KindAsk {
				response = apitest.SessionRequest(t, rig.handler, http.MethodPost, write.path, write.body)
			} else {
				response = apitest.DispatchRequest(t, rig.handler, http.MethodPost, write.path, write.body, "alice")
			}
			if response.Code != http.StatusCreated {
				t.Fatalf("%s: status=%d body=%s, want 201", name, response.Code, response.Body.String())
			}
			written := apitest.DecodeBody[writtenUnder](t, response)
			if written.Under == nil || *written.Under != node.Address {
				t.Errorf("%s answers under %v, want %s", name, core.Deref(written.Under), node.Address)
			}
			reasons = append(reasons, reason{name: name, kind: write.kind, id: written.ID, under: node.Address})
		}
	}
	rig.write("bob restores the requirement", "bob", nodeOp("restore", goneRequirement))
	rig.write("bob restores the check", "bob", nodeOp("restore", goneCheck))
	for _, held := range reasons {
		kind, id, _ := strings.Cut(strings.TrimPrefix(held.under, "dispatch://"), "/")
		if placed := currentPartOf(t, rig.database, held.kind, held.id); !slices.Equal(placed, []placedUnder{{Kind: kind, ID: id}}) {
			t.Errorf("after the restore, %s stands by part_of under %v, want %s", held.name, placed, held.under)
		}
	}
}

func TestUnderARemovedLensRiskOrConstraintIsRefusedWhereARejectedRequirementOrCheckTakesIt(t *testing.T) {
	t.Parallel()
	f := newUnderFixture(t)
	for _, target := range []struct {
		kind   string
		status int
	}{
		{graphstore.KindLens, http.StatusBadRequest},
		{graphstore.KindRisk, http.StatusBadRequest},
		{graphstore.KindConstraint, http.StatusBadRequest},
		{graphstore.KindRequirement, http.StatusCreated},
		{graphstore.KindCheck, http.StatusCreated},
	} {
		under := "dispatch://" + target.kind + "/" + seedUnderNode(t, f.database, f.issue, target.kind, "CORE", "project", graphstore.StateGone, nil, true)
		comment := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments", map[string]any{
			"body": "Why is it gone?", "under": under,
		}, "alice")
		ask := apitest.SessionRequest(t, f.handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/asks", map[string]any{
			"question": "Why is it gone?", "under": under, "actor": apitest.SessionActor(),
		})
		for name, response := range map[string]*httptest.ResponseRecorder{"comment": comment, "ask": ask} {
			if response.Code != target.status {
				t.Errorf("a %s under a gone %s: status=%d body=%s, want %d", name, target.kind, response.Code, response.Body.String(), target.status)
			}
			if target.status == http.StatusBadRequest && !strings.Contains(response.Body.String(), `"UNDER_INPUT"`) {
				t.Errorf("a %s under a gone %s is refused %s, want UNDER_INPUT", name, target.kind, response.Body.String())
			}
		}
	}
}

func postUnderOnRig(t *testing.T, rig nodeOperationsRig, kind, under string) *httptest.ResponseRecorder {
	t.Helper()
	if kind == graphstore.KindAsk {
		return apitest.SessionRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/asks", map[string]any{
			"question": "Why this one?", "under": under, "actor": apitest.SessionActor(),
		})
	}
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/comments", map[string]any{
		"body": "Because of the reason above.", "under": under,
	}, "alice")
}

func commentUnderOnRig(t *testing.T, rig nodeOperationsRig, under string) string {
	t.Helper()
	response := postUnderOnRig(t, rig, graphstore.KindComment, under)
	if response.Code != http.StatusCreated {
		t.Fatalf("a comment under %s: status=%d body=%s, want 201", under, response.Code, response.Body.String())
	}
	return "dispatch://" + rig.issue + "/comment/" + apitest.DecodeBody[writtenUnder](t, response).ID
}

func addressedNode(address string) placedUnder {
	rest := strings.TrimPrefix(address, "dispatch://")
	index := strings.LastIndex(rest, "/")
	if index < 0 {
		return placedUnder{Kind: graphstore.KindIssue, ID: rest}
	}
	head, id := rest[:index], rest[index+1:]
	if slash := strings.LastIndex(head, "/"); slash >= 0 {
		head = head[slash+1:]
	}
	return placedUnder{Kind: head, ID: id}
}

func TestAnAskAndACommentStandUnderARequirementOrCheckThatIsAcceptedProposedOrRejected(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	source := rig.source()
	accepted := rig.requirement("bob", source)
	proposed := rig.requirement(nodeOperationsAgent, source)
	rejected := rig.requirement("bob", source)
	acceptedCheck := rig.check("bob", accepted.Address)
	proposedCheck := rig.check(nodeOperationsAgent, accepted.Address)
	rejectedCheck := rig.check("bob", accepted.Address)
	gone := rig.write("bob rejects a requirement and a check", "bob", nodeOp("delete", rejected), nodeOp("delete", rejectedCheck))
	for _, node := range []struct {
		name  string
		node  nodeOperationAnswer
		state string
	}{
		{"an accepted requirement", accepted, graphstore.StateSettled},
		{"a proposed requirement", proposed, graphstore.StateProposed},
		{"a rejected requirement", gone[0], graphstore.StateGone},
		{"an accepted check", acceptedCheck, graphstore.StateSettled},
		{"a proposed check", proposedCheck, graphstore.StateProposed},
		{"a rejected check", gone[1], graphstore.StateGone},
	} {
		if node.node.State != node.state {
			t.Fatalf("%s is %s, want %s", node.name, node.node.State, node.state)
		}
		for _, kind := range []string{graphstore.KindAsk, graphstore.KindComment} {
			response := postUnderOnRig(t, rig, kind, node.node.Address)
			if response.Code != http.StatusCreated {
				t.Errorf("a %s under %s: status=%d body=%s, want 201", kind, node.name, response.Code, response.Body.String())
				continue
			}
			written := apitest.DecodeBody[writtenUnder](t, response)
			if written.Under == nil || *written.Under != node.node.Address {
				t.Errorf("a %s under %s answers under %v, want %s", kind, node.name, core.Deref(written.Under), node.node.Address)
			}
			if placed := currentPartOf(t, rig.database, kind, written.ID); !slices.Equal(placed, []placedUnder{addressedNode(node.node.Address)}) {
				t.Errorf("a %s under %s stands by part_of under %v, want %s", kind, node.name, placed, node.node.Address)
			}
		}
	}
}

func TestUnderARequirementOrCheckOfAnotherIssueOrTakenOffItsIssueIsRefused(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	issued := apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TREE", "title": "Another tree", "spec": "The lazy dog sleeps.\n",
	}, "alice")
	if issued.Code != http.StatusCreated {
		t.Fatalf("create another issue of TREE: status=%d body=%s", issued.Code, issued.Body.String())
	}
	other := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issued)
	otherSource := "dispatch://" + other.Key + "/message/" + rig.item("message", "/api/v1/issues/"+other.Key+"/messages", map[string]any{"body": "Another rule."}, "alice")
	created := rig.sendTo(other.Key, "bob", map[string]any{"op": "create", "kind": "requirement", "text": "Another rule holds.", "under": otherSource})
	if created.Code != http.StatusOK {
		t.Fatalf("create a requirement of %s: status=%d body=%s", other.Key, created.Code, created.Body.String())
	}
	elsewhere := apitest.DecodeBody[nodeOperationsAnswer](t, created).Nodes[0].Address
	partOf := `select count(*) from graph_tuples where kind = 'part_of' and from_kind in ('ask', 'comment')`
	before := apitest.CountRows(t, rig.database, partOf)
	for _, target := range []struct{ name, under string }{
		{"a requirement of another issue", elsewhere},
		{"a requirement whose of_issue was taken back", "dispatch://requirement/" + seedUnderNode(t, rig.database, rig.issue, graphstore.KindRequirement, "TREE", "project", graphstore.StateSettled, nil, true, false)},
		{"a check whose of_issue was taken back", "dispatch://check/" + seedUnderNode(t, rig.database, rig.issue, graphstore.KindCheck, "TREE", "project", graphstore.StateSettled, nil, true, false)},
	} {
		for _, kind := range []string{graphstore.KindAsk, graphstore.KindComment} {
			response := postUnderOnRig(t, rig, kind, target.under)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"UNDER_INPUT"`) {
				t.Errorf("a %s under %s: status=%d body=%s, want 400 UNDER_INPUT", kind, target.name, response.Code, response.Body.String())
			}
		}
	}
	if after := apitest.CountRows(t, rig.database, partOf); after != before {
		t.Errorf("the refusals left %d part_of rows from asks and comments, and %d were there before", after, before)
	}
}

func TestAMoveUnderTheNodeItselfOrAPostWrittenUnderItIsRefused(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	requirement := rig.requirement("bob", post)
	reason := commentUnderOnRig(t, rig, requirement.Address)
	for _, move := range []struct{ name, under string }{
		{"under itself", requirement.Address},
		{"under a person's comment written under it", reason},
	} {
		rig.refused("an agent moves the requirement "+move.name, rig.send(nodeOperationsAgent, nodeOp("move", requirement, "under", move.under)),
			http.StatusConflict, "NODE_UNDER_ITSELF")
	}
	if placed := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(requirement.Address).ID); !slices.Equal(placed, []placedUnder{addressedNode(post)}) {
		t.Errorf("after the refused moves, the requirement stands under %v, want %s", placed, post)
	}
}

func TestAMoveUnderANodeFarBeneathItIsRefusedAndOneBesideItIsNot(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	top := rig.requirement("bob", post)
	under, deepest := top.Address, top
	for range 20 {
		reason := commentUnderOnRig(t, rig, under)
		deepest = rig.requirement("bob", reason)
		under = commentUnderOnRig(t, rig, deepest.Address)
	}
	rig.refused("move the top requirement under a comment 60 levels beneath it", rig.send("bob", nodeOp("move", top, "under", under)),
		http.StatusConflict, "NODE_UNDER_ITSELF")
	if placed := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(top.Address).ID); !slices.Equal(placed, []placedUnder{addressedNode(post)}) {
		t.Errorf("after the refused move, the top requirement stands under %v, want %s", placed, post)
	}
	moved := rig.write("move the deepest requirement up beside the top one", "bob", nodeOp("move", deepest, "under", post))
	if len(moved) != 1 || moved[0].Address != deepest.Address {
		t.Errorf("the move beside the top answers %+v, want %s", moved, deepest.Address)
	}
}

func TestTwoMovesThatTogetherWouldCloseALoopTakeTheIssueInTurn(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	ctx := context.Background()
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	upper := rig.requirement("bob", post)
	upperReason := commentUnderOnRig(t, rig, upper.Address)
	lower := rig.requirement("bob", post)
	lowerReason := commentUnderOnRig(t, rig, lower.Address)
	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner(rig.issue)); err != nil {
		t.Fatalf("hold the issue: %v", err)
	}
	elsewhere := rig
	elsewhere.handler = testserver.AnotherProcess(t, rig.database)
	answered := make(chan *httptest.ResponseRecorder, 2)
	go func() { answered <- rig.send(nodeOperationsAgent, nodeOp("move", upper, "under", lowerReason)) }()
	go func() { answered <- elsewhere.send(nodeOperationsAgent, nodeOp("move", lower, "under", upperReason)) }()
	apitest.AwaitLockWaiters(t, rig.database, 2)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the moves go: %v", err)
	}
	var moved, refused int
	for _, response := range []*httptest.ResponseRecorder{apitest.AwaitAnswer(t, answered, "a move"), apitest.AwaitAnswer(t, answered, "the other move")} {
		switch {
		case response.Code == http.StatusOK:
			moved++
		case response.Code == http.StatusConflict && strings.Contains(response.Body.String(), `"code":"NODE_UNDER_ITSELF"`):
			refused++
		default:
			t.Errorf("a move answers status=%d body=%s, want 200 or 409 NODE_UNDER_ITSELF", response.Code, response.Body.String())
		}
	}
	if moved != 1 || refused != 1 {
		t.Errorf("of two moves that close a loop together, %d moved and %d were refused, want one of each", moved, refused)
	}
	upperPlace := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(upper.Address).ID)
	lowerPlace := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(lower.Address).ID)
	if slices.Equal(upperPlace, []placedUnder{addressedNode(lowerReason)}) && slices.Equal(lowerPlace, []placedUnder{addressedNode(upperReason)}) {
		t.Errorf("the requirements stand in a loop: %v and %v", upperPlace, lowerPlace)
	}
}

func TestAMoveUnderAReplyThatStandsBeneathTheNodeIsRefused(t *testing.T) {
	t.Parallel()
	rig := newNodeOperationsRig(t)
	post := rig.comment("alice", map[string]any{"body": "Every write keeps its order."})
	beside := rig.comment("alice", map[string]any{"body": "Another thought."})
	askUnder := func(requirement nodeOperationAnswer) string {
		t.Helper()
		asked := postUnderOnRig(t, rig, graphstore.KindAsk, requirement.Address)
		if asked.Code != http.StatusCreated {
			t.Fatalf("an ask under the requirement: status=%d body=%s, want 201", asked.Code, asked.Body.String())
		}
		return apitest.DecodeBody[writtenUnder](t, asked).ID
	}
	for _, shape := range []struct {
		name  string
		reply func(requirement nodeOperationAnswer) string
	}{
		{"a reply to a comment written under it", func(requirement nodeOperationAnswer) string {
			comment := commentUnderOnRig(t, rig, requirement.Address)
			return rig.comment("alice", map[string]any{"body": "Agreed.", "reply_to": addressedNode(comment).ID})
		}},
		{"a reply to an ask written under it", func(requirement nodeOperationAnswer) string {
			return rig.comment("alice", map[string]any{"body": "Yes.", "ask_id": askUnder(requirement)})
		}},
		{"a reply to the answer to an ask written under it", func(requirement nodeOperationAnswer) string {
			answer := rig.comment("alice", map[string]any{"body": "Yes.\n\nTonight.", "ask_id": askUnder(requirement)})
			return rig.comment("alice", map[string]any{"body": "Tonight it is.", "reply_to": addressedNode(answer).ID, "reply_to_block": "b2"})
		}},
	} {
		requirement := rig.requirement("bob", post)
		reply := shape.reply(requirement)
		response := rig.send("bob", nodeOp("move", requirement, "under", reply))
		if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"code":"NODE_UNDER_ITSELF"`) {
			t.Errorf("move a requirement under %s: status=%d body=%s, want 409 NODE_UNDER_ITSELF", shape.name, response.Code, response.Body.String())
			continue
		}
		if placed := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(requirement.Address).ID); !slices.Equal(placed, []placedUnder{addressedNode(post)}) {
			t.Errorf("after the refused move under %s, the requirement stands under %v, want %s", shape.name, placed, post)
		}
		rig.write("move the requirement under a comment beside it", "bob", nodeOp("move", requirement, "under", beside))
		if placed := currentPartOf(t, rig.database, graphstore.KindRequirement, addressedNode(requirement.Address).ID); !slices.Equal(placed, []placedUnder{addressedNode(beside)}) {
			t.Errorf("the move beside leaves the requirement of %s under %v, want %s", shape.name, placed, beside)
		}
	}
}
