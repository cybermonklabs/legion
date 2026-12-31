//go:build testhooks

package routes_test

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/sessionanswers"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func requireNamedAbsent(t *testing.T, place string, object map[string]any, absent []string, members ...string) {
	t.Helper()
	for _, member := range members {
		if value, held := apitest.MemberOf(object, strings.Split(member, "/")...); held {
			t.Errorf("%s/%s at the cut is %s, which no record at the cut gives: the answer leaves it out", place, member, apitest.AbbreviateValue(value))
		}
		if !apitest.NamedAbsent(absent, place+"/"+member) {
			t.Errorf("the answer at the cut names %v absent, want %s", absent, place+"/"+member)
		}
	}
}

func replyBlockIn(t *testing.T, doc any, id, blockID string) (string, map[string]any) {
	t.Helper()
	posts := apitest.PostsByID(doc)[id]
	if len(posts) != 1 {
		t.Fatalf("the answer holds the reply %s %d times, want once: %s", id, len(posts), apitest.AbbreviateValue(doc))
	}
	block, _ := posts[0].Object["reply_block"].(map[string]any)
	if block == nil || block["block_id"] != blockID || block["node"] == nil {
		t.Fatalf("%s/reply_block is %s, want the block %s the reply names, with its node",
			posts[0].Path, apitest.AbbreviateValue(posts[0].Object["reply_block"]), blockID)
	}
	return apitest.PointerJoin(posts[0].Path, "reply_block"), block
}

func answerAtCut(t *testing.T, handler http.Handler, target string, cut asof.Cut, trees bool) (response *httptest.ResponseRecorder, doc any, absent []string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, testserver.WithAsOf(t, target, cut), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if trees {
		request.Header.Set(texttrees.Header, "1")
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	apitest.RequireTaken(t, "GET "+target+" as of the cut", response, http.StatusOK)
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s as of the cut: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	return response, apitest.DecodeAsOfAnswer(t, target, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}

func requireAskPartsNow(t *testing.T, handler http.Handler, id string) {
	t.Helper()
	target := "/api/v1/asks/" + id
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s at the present: status=%d body=%s", target, response.Code, response.Body.String())
	}
	read, _ := apitest.DecodeAsOfAnswer(t, target, response).(map[string]any)
	ask, _ := read["ask"].(map[string]any)
	revision, _ := strconv.Atoi(fmt.Sprint(ask["revision"]))
	shown := revision > 0
	options, _ := ask["options"].([]any)
	for _, element := range options {
		option, _ := element.(map[string]any)
		part, _ := option["id"].(string)
		shown = shown && part != ""
	}
	if answer, answered := ask["answer"].(map[string]any); answered {
		part, _ := answer["id"].(string)
		shown = shown && part != ""
	}
	if !shown {
		t.Fatalf("the present read of ask %s does not show its revision and each part id: %s",
			id, apitest.AbbreviateValue(ask))
	}
}

// TestAPostDeletedAfterTheCutReadsAsDeletedInEveryThread: a post its author deletes after the cut
// reads at the cut as deleted, with no part of its body, in every thread of a post or ask route
// (decision 14). The comment and message routes, and the threads of the ask routes and of the
// inbox, leave its body out and name it absent (reason T); an agent's answers give the deleted
// mark and an empty text; the history routes give the post's present mark and every body empty
// (decision 17). The posts: a reply in an issue's comment thread, a reply in an open ask's
// thread, a comment on a project document, and an issue message sent to a live session that a
// person quoted in a reply, each edited before the cut so its history holds an entry then.
func TestAPostDeletedAfterTheCutReadsAsDeletedInEveryThread(t *testing.T) {
	t.Parallel()
	const project = "ASOD"
	world, takeCut := testserver.NewAsOfThreadWorld(t, project)
	handler := world.Handler
	root := world.Comment(t, map[string]any{"body": "The thread's root stands."})
	reply := world.Comment(t, map[string]any{"body": "A reply its author withdraws later: pelican.", "reply_to": root})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+reply, map[string]any{"body": "A reply its author withdraws later, corrected: pelican."}, "alice")
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks",
		map[string]any{"question": "Is the withdrawn reply gone at the cut?"})).ID
	askReply := world.Comment(t, map[string]any{"body": "An answer its author withdraws later: ocelot.", "ask_id": ask})
	document := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nThe notes.\n"}, "alice")).Artifact.ID
	remark := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": "A remark its author withdraws later: walrus."}, "alice")).ID
	message := world.Message(t, map[string]any{
		"body": "A message its author withdraws later: narwhal.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
	}, "alice").ID
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "A message its author withdraws later, corrected: narwhal."}, "alice")
	quote := world.Message(t, map[string]any{"body": "Bob answers the message.", "in_reply_to": message}, "bob").ID
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	for _, id := range []string{reply, askReply, remark} {
		apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+id, nil, "alice")
	}
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/messages/"+message, nil, "alice")
	world.Settle(t)
	deleted := map[string]string{reply: "pelican", askReply: "ocelot", remark: "walrus", message: "narwhal"}
	words := testserver.AsOfComparison{World: &testserver.AsOfWorld{Deleted: deleted}}

	issue := "/api/v1/issues/" + world.Issue
	for _, read := range []struct {
		name   string
		target string
		named  bool
		posts  []string
	}{
		{"the issue's comments", issue + "/comments", true, []string{reply, askReply}},
		{"the document's comments", "/api/v1/artifacts/" + document + "/comments", true, []string{remark}},
		{"the thread root's own read", "/api/v1/comments/" + root, true, []string{reply}},
		{"the deleted reply's own read", "/api/v1/comments/" + reply, true, []string{reply}},
		{"the deleted ask reply's own read", "/api/v1/comments/" + askReply, true, []string{askReply}},
		{"the issue's messages", issue + "/messages", true, []string{message}},
		{"the deleted message under its issue", issue + "/messages/" + message, true, []string{message}},
		{"the deleted message's own read", "/api/v1/messages/" + message, true, []string{message}},
		{"the quoting message's own read", "/api/v1/messages/" + quote, true, []string{message}},
		{"the issue's asks with their threads", issue + "/asks?thread=1", true, []string{askReply}},
		{"the ask's own read", "/api/v1/asks/" + ask, true, []string{askReply}},
		{"the inbox", "/api/v1/inbox?assignee=me", true, []string{askReply}},
		{"open asks", "/api/v1/asks/open?project=" + project, false, nil},
	} {
		t.Run(read.name, func(t *testing.T) {
			doc, absent := world.ReadAt(t, read.target, cut)
			for _, problem := range words.DeletedBodies(doc) {
				t.Error(problem)
			}
			posts := apitest.PostsByID(doc)
			for _, id := range read.posts {
				if len(posts[id]) == 0 {
					t.Errorf("post %s, deleted after the cut, is not in the answer at the cut: %s", id, apitest.AbbreviateValue(doc))
				}
			}
			for id := range deleted {
				for _, post := range posts[id] {
					if post.Object["deleted_at"] == nil {
						t.Errorf("%s is post %s, deleted after the cut, and reads at the cut with no deleted_at", apitest.OrRoot(post.Path), id)
					}
					body, holdsBody := post.Object["body"]
					member := apitest.PointerJoin(post.Path, "body")
					switch {
					case read.named && holdsBody:
						t.Errorf("%s is post %s, deleted after the cut, and gives a body %v at the cut: the route leaves it out", apitest.OrRoot(post.Path), id, body)
					case read.named && !apitest.NamedAbsent(absent, member):
						t.Errorf("%s is post %s, deleted after the cut, and leaves out its body without naming %s in %s %v",
							apitest.OrRoot(post.Path), id, member, contracts.DispatchAsOfAbsentHeader, absent)
					case !read.named && body != "":
						t.Errorf("%s is post %s, deleted after the cut, and gives the body %v at the cut, want the empty body of a deleted post",
							apitest.OrRoot(post.Path), id, body)
					}
				}
			}
		})
	}

	t.Run("the session's answers", func(t *testing.T) {
		doc, _ := world.ReadAt(t, "/api/v1/agents/"+apitest.AsOfListenerSession+"/answers", cut)
		for _, problem := range words.DeletedBodies(doc) {
			t.Error(problem)
		}
		items, _ := doc.(map[string]any)["items"].([]any)
		found := false
		for _, element := range items {
			item, _ := element.(map[string]any)
			if item["id"] != message {
				continue
			}
			found = true
			if item["deleted_at"] == nil || item["text"] != "" {
				t.Errorf("the message deleted after the cut answers %s at the cut, want its deleted_at and an empty text", apitest.AbbreviateValue(item))
			}
		}
		if !found {
			t.Errorf("the session's answers at the cut do not list the message it took before the cut: %s", apitest.AbbreviateValue(doc))
		}
	})

	for _, history := range []struct{ name, target string }{
		{"the deleted reply's history", "/api/v1/comments/" + reply + "/history"},
		{"the deleted message's history", "/api/v1/messages/" + message + "/history"},
	} {
		t.Run(history.name, func(t *testing.T) {
			doc, _ := world.ReadAt(t, history.target, cut)
			read, _ := doc.(map[string]any)
			entries, _ := read["entries"].([]any)
			if read["deleted_at"] == nil || len(entries) != 1 {
				t.Fatalf("the history at the cut is %s, want the post's deleted_at and the one entry its edit before the cut wrote", apitest.AbbreviateValue(doc))
			}
			if body := entries[0].(map[string]any)["body"]; body != "" {
				t.Errorf("the entry at the cut gives the body %v, want the empty body of a deleted post", body)
			}
		})
	}
}

// TestAnIssueMessageEditedBeforeAndAfterTheCutReadsItsTextThen: an issue message its author edits
// before the cut, to a body longer than an event carries whole (32,000 UTF-16 units), and again
// after the cut reads at the cut, on every message route, with the text of the first edit and
// that edit's time, and its history at the cut holds the one body that edit replaced.
func TestAnIssueMessageEditedBeforeAndAfterTheCutReadsItsTextThen(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOE")
	paragraph := strings.Repeat("harbour ", 2500)
	long := "The draft as edited before the cut.\n\n" + paragraph + "\n\n" + paragraph
	if _, truncated := model.EventBody(long); !truncated {
		t.Fatalf("a body of %d bytes rides whole in an event; the test needs one the event cuts", len(long))
	}
	message := world.Message(t, map[string]any{"body": "The draft as first written."}, "alice").ID
	edited := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": long}, "alice"))
	if edited.EditedAt == nil {
		t.Fatalf("the edit before the cut answers no edited_at: %+v", edited)
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "The draft as edited after the cut."}, "alice")
	world.Settle(t)

	issue := "/api/v1/issues/" + world.Issue
	for _, read := range []struct{ name, target string }{
		{"the issue's messages", issue + "/messages"},
		{"the message under its issue", issue + "/messages/" + message},
		{"the message's own read", "/api/v1/messages/" + message},
	} {
		t.Run(read.name, func(t *testing.T) {
			if posts := apitest.PostsByID(world.ReadNow(t, read.target))[message]; len(posts) != 1 || posts[0].Object["body"] != "The draft as edited after the cut." {
				t.Fatalf("the present read gives %v, want the body of the edit after the cut", posts)
			}
			doc, absent := world.ReadAt(t, read.target, cut)
			posts := apitest.PostsByID(doc)[message]
			if len(posts) != 1 {
				t.Fatalf("the answer at the cut holds the message %d times, want once: %s", len(posts), apitest.AbbreviateValue(doc))
			}
			post := posts[0]
			if body, _ := post.Object["body"].(string); body != long {
				t.Errorf("%s/body at the cut is %q, want the body of the edit before the cut (%d bytes)", post.Path, apitest.AbbreviateAnswer([]byte(body)), len(long))
			}
			if !apitest.NamesInstant(fmt.Sprint(post.Object["edited_at"]), *edited.EditedAt) {
				t.Errorf("%s/edited_at at the cut is %v, want the time of the edit before the cut, %s", post.Path, post.Object["edited_at"], edited.EditedAt.Format(time.RFC3339Nano))
			}
			if len(absent) != 0 {
				t.Errorf("the answer at the cut names %v absent, want nothing: the message's body at the cut is kept", absent)
			}
		})
	}
	t.Run("its history", func(t *testing.T) {
		doc, _ := world.ReadAt(t, "/api/v1/messages/"+message+"/history", cut)
		entries, _ := doc.(map[string]any)["entries"].([]any)
		if len(entries) != 1 || entries[0].(map[string]any)["body"] != "The draft as first written." {
			t.Errorf("the history at the cut is %s, want the one body the edit before the cut replaced", apitest.AbbreviateValue(doc))
		}
	})
}

// TestAPostsHistoryAtACutHoldsTheEntriesThen: both history routes answer at a cut the entries the
// post's edit and delete events at or before the cut wrote, newest first, paged by ?before=
// within them (decision 17). A comment and an issue message edited before the cut and again after
// it hold one entry at the cut; a comment deleted after the cut answers its present mark with
// every body empty; and a comment an older build edited, before post_body_history began (a
// comment.edited event older than the time schema_migrations records for the history's
// migration, with no history row), and edited again after the cut holds no entry at the cut, and
// reads at the cut with the body of the older build's edit.
func TestAPostsHistoryAtACutHoldsTheEntriesThen(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOH")
	handler := world.Handler
	database := api.ServerDepsForTest(world.Served).Store

	legacy := world.Comment(t, map[string]any{"body": "The comment as first written."})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+legacy, map[string]any{"body": "The comment as an older build edited it."}, "alice")
	world.Settle(t)
	if _, err := database.Pool.Exec(context.Background(), `delete from post_body_history where comment_id = $1`, legacy); err != nil {
		t.Fatalf("take out the history row of the older build's edit: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update schema_migrations set applied_at = clock_timestamp() where version = 20261110224508`); err != nil {
		t.Fatalf("begin the history after the older build's edit: %v", err)
	}

	comment := world.Comment(t, map[string]any{"body": "The comment as first written."})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "The comment as edited before the cut."}, "alice")
	message := world.Message(t, map[string]any{"body": "The message as first written."}, "alice").ID
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "The message as edited before the cut."}, "alice")
	doomed := world.Comment(t, map[string]any{"body": "The comment its author deletes later."})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+doomed, map[string]any{"body": "The comment its author deletes later, edited."}, "alice")
	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "The comment as edited after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "The message as edited after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+doomed, nil, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+legacy, map[string]any{"body": "The comment as edited after the cut."}, "alice")
	world.Settle(t)

	bodies := func(doc any) []any {
		entries, _ := doc.(map[string]any)["entries"].([]any)
		bodies := []any{}
		for _, entry := range entries {
			bodies = append(bodies, entry.(map[string]any)["body"])
		}
		return bodies
	}
	later := apitest.DatabaseClock(t, database).Add(time.Minute)
	for _, row := range []struct {
		what, target  string
		present, then []any
		deleted       bool
	}{
		{"a comment edited before and after the cut", "/api/v1/comments/" + comment + "/history",
			[]any{"The comment as edited before the cut.", "The comment as first written."}, []any{"The comment as first written."}, false},
		{"a message edited before and after the cut", "/api/v1/messages/" + message + "/history",
			[]any{"The message as edited before the cut.", "The message as first written."}, []any{"The message as first written."}, false},
		{"a comment deleted after the cut", "/api/v1/comments/" + doomed + "/history", []any{"", ""}, []any{""}, true},
		{"a comment an older build edited before the history began", "/api/v1/comments/" + legacy + "/history",
			[]any{"The comment as an older build edited it."}, []any{}, false},
	} {
		t.Run(row.what, func(t *testing.T) {
			if got := bodies(world.ReadNow(t, row.target)); !slices.Equal(got, row.present) {
				t.Fatalf("the present history is %v, want %v", got, row.present)
			}
			doc, _ := world.ReadAt(t, row.target, cut)
			if got := bodies(doc); !slices.Equal(got, row.then) {
				t.Errorf("the history at the cut is %v, want %v: the entries the events at the cut wrote", got, row.then)
			}
			if marked := doc.(map[string]any)["deleted_at"] != nil; marked != row.deleted {
				t.Errorf("the history at the cut carries a deleted_at %t, want %t: the mark is the post's present one", marked, row.deleted)
			}
			paged, _ := world.ReadAt(t, row.target+"?"+url.Values{"before": {later.Format(time.RFC3339Nano)}}.Encode(), cut)
			if got := bodies(paged); !slices.Equal(got, row.then) {
				t.Errorf("the page before a later time at the cut is %v, want %v", got, row.then)
			}
		})
	}
	t.Run("the older build's edit is the body at the cut", func(t *testing.T) {
		doc, _ := world.ReadAt(t, "/api/v1/comments/"+legacy, cut)
		if body := doc.(map[string]any)["comment"].(map[string]any)["body"]; body != "The comment as an older build edited it." {
			t.Errorf("the comment's body at the cut is %v, want the body of the older build's edit", body)
		}
	})
}

// TestAnInboxAtACutListsTheAsksOpenThen: the inbox at a cut lists the asks open at the cut
// (decision 10). An ask answered after the cut is listed, one opened after the cut is not, and
// the ask's waiting_on follows its thread's newest reply at the cut, a person's (the agent's
// turn), not the session's reply after the cut. Snoozes keep no history, so the snooze is left
// out and named absent.
func TestAnInboxAtACutListsTheAsksOpenThen(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOI")
	handler := world.Handler
	asks := "/api/v1/issues/" + world.Issue + "/asks"
	answered := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Which cut does the inbox read?"})).ID
	world.Comment(t, map[string]any{"body": "Let me look at the cut first.", "ask_id": answered})
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/me/marks/ask/"+answered,
		map[string]any{"snoozed_until": apitest.DatabaseClock(t, api.ServerDepsForTest(world.Served).Store).Add(48 * time.Hour).Format(time.RFC3339)}, "alice")
	world.Settle(t)
	waitingOn := func(doc any) map[string]any {
		turns := map[string]any{}
		rows, _ := doc.([]any)
		for _, element := range rows {
			row, _ := element.(map[string]any)
			turns[fmt.Sprint(row["id"])] = row["waiting_on"]
		}
		return turns
	}
	if turn := waitingOn(world.ReadNow(t, "/api/v1/inbox?assignee=me"))[answered]; turn != "agent" {
		t.Fatalf("the ask's waiting_on is %v after the person's reply, want agent", turn)
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/comments",
		map[string]any{"body": "The cut is the database's clock.", "ask_id": answered})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"text": "Read it at the cut."}, "alice")
	opened := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, asks,
		map[string]any{"question": "Is an ask opened after the cut in the inbox at it?"})).ID
	world.Settle(t)

	present := waitingOn(world.ReadNow(t, "/api/v1/inbox?assignee=me"))
	if _, listed := present[answered]; listed || present[opened] == nil {
		t.Fatalf("the present inbox lists %v, want the ask opened after the cut and not the one answered", present)
	}
	for _, target := range []string{"/api/v1/inbox?assignee=me", "/api/v1/inbox"} {
		t.Run(target, func(t *testing.T) {
			doc, absent := world.ReadAt(t, target, cut)
			if got := waitingOn(doc); len(got) != 1 || got[answered] != "agent" {
				t.Errorf("the inbox at the cut lists %v (by waiting_on), want only the ask open at the cut, %s, on the agent's turn: the person's reply is its newest at the cut",
					got, answered)
			}
			if !slices.Contains(absent, "/*/snoozed_until") {
				t.Errorf("the inbox at the cut names %v absent, want /*/snoozed_until: a snooze keeps no history", absent)
			}
			if rows, _ := doc.([]any); len(rows) == 1 {
				if _, given := rows[0].(map[string]any)["snoozed_until"]; given {
					t.Errorf("the inbox at the cut gives the snooze %v, which keeps no history", rows[0].(map[string]any)["snoozed_until"])
				}
			}
		})
	}
}

// TestALongCommentEditedAfterTheCutNamesItsBodyAbsent: a comment as an older build wrote it, before
// post_body_history began: its edit before the cut was longer than an event carries whole, so the
// comment.edited event carries the body cut at 32,000 UTF-16 units (body_truncated), and its edit
// after the cut kept no history row. No record holds its body at the cut, so the comment routes
// leave the body out and name it absent (reason T), and give no part of either body. The comment
// is a reply in an open ask's thread, so the ask's read, the issue's ask list with its threads and
// the inbox leave it out of the thread too.
func TestALongCommentEditedAfterTheCutNamesItsBodyAbsent(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOT")
	database := api.ServerDepsForTest(world.Served).Store
	long := func(word string) string {
		paragraph := strings.Repeat(word+" ", 2500)
		return "A long comment.\n\n" + paragraph + "\n\n" + paragraph
	}
	if _, truncated := model.EventBody(long("puffin")); !truncated {
		t.Fatalf("a body of %d bytes rides whole in an event; the test needs one the event cuts", len(long("puffin")))
	}
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks",
		map[string]any{"question": "Which body did the long reply hold?"})).ID
	comment := world.Comment(t, map[string]any{"body": long("gannet"), "ask_id": ask})
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": long("puffin")}, "alice")
	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "Cut short after the cut: cormorant."}, "alice")
	world.Settle(t)
	if _, err := database.Pool.Exec(context.Background(), `delete from post_body_history where comment_id = $1`, comment); err != nil {
		t.Fatalf("take out the comment's history rows: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update schema_migrations set applied_at = clock_timestamp() where version = 20261110224508`); err != nil {
		t.Fatalf("begin the history after the edits: %v", err)
	}

	issue := "/api/v1/issues/" + world.Issue
	for _, read := range []struct{ name, target string }{
		{"the issue's comments", issue + "/comments"},
		{"the comment's own read", "/api/v1/comments/" + comment},
		{"the ask's own read", "/api/v1/asks/" + ask},
		{"the issue's asks with their threads", issue + "/asks?thread=1"},
		{"the inbox", "/api/v1/inbox"},
	} {
		t.Run(read.name, func(t *testing.T) {
			doc, absent := world.ReadAt(t, read.target, cut)
			for _, held := range apitest.StringsHolding(doc, "gannet", "puffin", "cormorant") {
				t.Errorf("%s gives part of a body the comment did not hold at the cut, or that no record holds", held)
			}
			posts := apitest.PostsByID(doc)[comment]
			if len(posts) != 1 {
				t.Fatalf("the answer at the cut holds the comment %d times, want once: %s", len(posts), apitest.AbbreviateValue(doc))
			}
			post := posts[0]
			if body, given := post.Object["body"]; given {
				t.Errorf("%s/body at the cut is %s, which no record holds: the answer leaves it out", post.Path, apitest.AbbreviateValue(body))
			}
			if member := apitest.PointerJoin(post.Path, "body"); !apitest.NamedAbsent(absent, member) {
				t.Errorf("the answer at the cut names %v absent, want %s", absent, member)
			}
			if post.Object["deleted_at"] != nil {
				t.Errorf("%s reads as deleted at the cut; nobody deleted it", post.Path)
			}
		})
	}
}

// TestADeliveryWhoseStateNoEventDatesIsNamedAbsent: a delivery attempt that no receipt event and no
// reply event dates, as attempts written before the receipts read (here stored as sent with an
// envelope and no event), holds no state the records at the cut give. The comment and message
// routes leave out every member of it the send writes, and name each absent (reason E): state,
// reply_id, envelope_id, created_at and the comment's resolve_error or the message's
// requested_by, with the delivery mode and the session the send resolves. Its place (the comment
// or message, the target and the attempt) and what an unsettled attempt holds (no error, no
// duplicate) are given. An attempt its receipt dates is given whole. The comment is a reply in an
// open ask's thread, so the ask's read, the issue's ask list with its threads and the inbox leave
// out the same members of it.
func TestADeliveryWhoseStateNoEventDatesIsNamedAbsent(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOS")
	database := api.ServerDepsForTest(world.Served).Store
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks",
		map[string]any{"question": "Was the mention sent?"})).ID
	comment := world.Comment(t, map[string]any{"body": "A mention sent before the receipts.", "ask_id": ask})
	message := world.Message(t, map[string]any{"body": "A message sent before the receipts."}, "alice").ID
	dated := world.Message(t, map[string]any{
		"body": "A message its receipt dates.", "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw",
	}, "alice").ID
	if _, err := database.Pool.Exec(context.Background(), `
		with mention as (
			insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
			values ($1, 'session:' || $2, 'steer', $2)
		)
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, envelope_id, state)
		values ($1, 'session:' || $2, 1, 'steer', $2, 'asof-legacy-envelope', 'sent')
	`, comment, apitest.AsOfListenerSession); err != nil {
		t.Fatalf("store the mention's attempt with no event: %v", err)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into message_deliveries (message_id, attempt, delivery, session_id, envelope_id, state)
		values ($1, 1, 'steer', $2, 'asof-legacy-envelope', 'sent')
	`, message, apitest.AsOfListenerSession); err != nil {
		t.Fatalf("store the message's attempt with no event: %v", err)
	}
	cut := takeCut()

	commentMembers := []string{"state", "reply_id", "envelope_id", "resolve_error", "created_at", "delivery", "session_id"}
	messageMembers := []string{"state", "reply_id", "envelope_id", "created_at", "requested_by", "delivery", "session_id"}
	issue := "/api/v1/issues/" + world.Issue
	for _, read := range []struct {
		name            string
		target, post    string
		left, given     []string
		datedAttemptsOf string
	}{
		{"the issue's comments", issue + "/comments", comment, commentMembers, []string{"comment_id", "target", "attempt", "duplicate", "error"}, ""},
		{"the comment's own read", "/api/v1/comments/" + comment, comment, commentMembers, []string{"comment_id", "target", "attempt", "duplicate", "error"}, ""},
		{"the ask's own read", "/api/v1/asks/" + ask, comment, commentMembers, []string{"comment_id", "target", "attempt", "duplicate", "error"}, ""},
		{"the issue's asks with their threads", issue + "/asks?thread=1", comment, commentMembers, []string{"comment_id", "target", "attempt", "duplicate", "error"}, ""},
		{"the inbox", "/api/v1/inbox", comment, commentMembers, []string{"comment_id", "target", "attempt", "duplicate", "error"}, ""},
		{"the issue's messages", issue + "/messages", message, messageMembers, []string{"message_id", "attempt", "duplicate", "error"}, dated},
		{"the message under its issue", issue + "/messages/" + message, message, messageMembers, []string{"message_id", "attempt", "duplicate", "error"}, ""},
		{"the message's own read", "/api/v1/messages/" + message, message, messageMembers, []string{"message_id", "attempt", "duplicate", "error"}, ""},
	} {
		t.Run(read.name, func(t *testing.T) {
			attemptsOf := func(doc any, id string) (string, []any) {
				posts := apitest.PostsByID(doc)[id]
				if len(posts) != 1 {
					t.Fatalf("the answer holds post %s %d times, want once: %s", id, len(posts), apitest.AbbreviateValue(doc))
				}
				attempts, _ := posts[0].Object["deliveries"].([]any)
				return posts[0].Path, attempts
			}
			if _, attempts := attemptsOf(world.ReadNow(t, read.target), read.post); len(attempts) != 1 || attempts[0].(map[string]any)["state"] != "sent" {
				t.Fatalf("the present read gives the attempts %s, want the one stored as sent", apitest.AbbreviateValue(attempts))
			}
			doc, absent := world.ReadAt(t, read.target, cut)
			path, attempts := attemptsOf(doc, read.post)
			if len(attempts) != 1 {
				t.Fatalf("the answer at the cut gives the attempts %s, want the one stored before the cut", apitest.AbbreviateValue(attempts))
			}
			attempt := attempts[0].(map[string]any)
			place := apitest.PointerJoin(apitest.PointerJoin(path, "deliveries"), "0")
			for _, member := range read.left {
				if value, given := attempt[member]; given {
					t.Errorf("%s/%s at the cut is %s, which no event at the cut dates: the answer leaves it out", place, member, apitest.AbbreviateValue(value))
				}
				if !apitest.NamedAbsent(absent, apitest.PointerJoin(place, member)) {
					t.Errorf("the answer at the cut names %v absent, want %s", absent, apitest.PointerJoin(place, member))
				}
			}
			for _, member := range read.given {
				if _, given := attempt[member]; !given {
					t.Errorf("%s/%s is not in the answer at the cut: the attempt's place and its unsettled members are given", place, member)
				}
			}
			if read.datedAttemptsOf != "" {
				_, attempts := attemptsOf(doc, read.datedAttemptsOf)
				if len(attempts) != 1 || attempts[0].(map[string]any)["state"] != "sent" {
					t.Errorf("the attempt its receipt dates reads at the cut as %s, want it whole, sent", apitest.AbbreviateValue(attempts))
				}
			}
		})
	}
}

// TestAPostKeptForARoleNamesTheAgentThatAnsweredItAtACut: a role with no holder has its mention
// and its message kept, so each one's receipt names no agent, and the holder's reply writes the
// agent on the attempt with no receipt of its own. Every read at a cut gives the agent the present
// read gave at that time, none before the reply and the holder after it, and the holder's answers
// list both posts only after it. A person's Retry opens a second attempt, kept as the first is: the
// reply to it names the holder on that attempt alone.
func TestAPostKeptForARoleNamesTheAgentThatAnsweredItAtACut(t *testing.T) {
	t.Parallel()
	for name, answered := range map[string]int{"answered on its first attempt": 1, "answered on the attempt of a retry": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireKeptPostsNameTheirAgentAtACut(t, answered)
		})
	}
}

func requireKeptPostsNameTheirAgentAtACut(t *testing.T, answeredAttempt int) {
	t.Helper()
	const holder, role = "asof-role-holder", "role:" + apitest.UnstartedRole
	listener := apitest.NewStoppedAgentListener(t)
	world, takeCut := testserver.NewAsOfThreadWorldOn(t, "ASOK", listener.URL)
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks",
		map[string]any{"question": "Who reviews this?"})).ID
	comment := world.Comment(t, map[string]any{"body": "The reviewer decides.", "ask_id": ask, "mentions": []map[string]any{{"target": role}}})
	message := world.Message(t, map[string]any{"body": "Please review this.", "target": role, "delivery": "aside"}, "alice").ID
	for range answeredAttempt - 1 {
		for _, post := range []string{"comments/" + comment, "messages/" + message} {
			apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/"+post+"/deliveries", map[string]any{"delivery": "aside"}, "alice")
		}
	}

	issue := "/api/v1/issues/" + world.Issue
	reads := []struct{ name, target, post string }{
		{"the issue's comments", issue + "/comments", comment},
		{"the comment's own read", "/api/v1/comments/" + comment, comment},
		{"the ask's own read", "/api/v1/asks/" + ask, comment},
		{"the issue's asks with their threads", issue + "/asks?thread=1", comment},
		{"the inbox", "/api/v1/inbox", comment},
		{"the issue's messages", issue + "/messages", message},
		{"the message's own read", "/api/v1/messages/" + message, message},
	}
	agentOf := func(t *testing.T, doc any, post string) string {
		t.Helper()
		posts := apitest.PostsByID(doc)[post]
		if len(posts) != 1 {
			t.Fatalf("the answer holds post %s %d times, want once: %s", post, len(posts), apitest.AbbreviateValue(doc))
		}
		attempts, _ := posts[0].Object["deliveries"].([]any)
		if len(attempts) != answeredAttempt {
			t.Fatalf("post %s has the attempts %s, want %d", post, apitest.AbbreviateValue(attempts), answeredAttempt)
		}
		named := ""
		for index, attempt := range attempts {
			agent, given := attempt.(map[string]any)["session_id"]
			if !given {
				t.Fatalf("attempt %d of post %s leaves out its agent: %s", index+1, post, apitest.AbbreviateValue(attempts))
			}
			if named, _ = agent.(string); named != "" && index+1 < answeredAttempt {
				t.Fatalf("attempt %d of post %s names the agent %q, which answered attempt %d", index+1, post, named, answeredAttempt)
			}
		}
		return named
	}
	answers := "/api/v1/agents/" + holder + "/answers"
	listed := func(doc any) []string {
		items, _ := doc.(map[string]any)["items"].([]any)
		ids := []string{}
		for _, item := range items {
			ids = append(ids, item.(map[string]any)["id"].(string))
		}
		slices.Sort(ids)
		return ids
	}
	both := []string{comment, message}
	slices.Sort(both)
	type moment struct {
		name  string
		cut   asof.Cut
		agent string
		items []string
	}
	take := func(name, agent string, items []string) moment {
		t.Helper()
		cut := takeCut()
		for _, read := range reads {
			if named := agentOf(t, world.ReadNow(t, read.target), read.post); named != agent {
				t.Fatalf("%s, %s names the agent %q at the present, want %q", name, read.name, named, agent)
			}
		}
		if ids := listed(world.ReadNow(t, answers)); !slices.Equal(ids, items) {
			t.Fatalf("%s, the agent's answers at the present list %v, want %v", name, ids, items)
		}
		apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time().Add(time.Millisecond))
		return moment{name, cut, agent, items}
	}
	kept := take("before the reply", "", []string{})
	listener.RoleHolder.Store(new(holder))
	for _, post := range []string{"comments/" + comment, "messages/" + message} {
		if reply := apitest.BearerRequest(t, world.Handler, http.MethodPost, "/api/v1/"+post+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": holder}, "attempt": answeredAttempt, "body": "Reviewed.",
		}); reply.Code != http.StatusCreated {
			t.Fatalf("the holder's reply to %s: status=%d body=%s", post, reply.Code, reply.Body.String())
		}
	}
	answered := take("after the reply", holder, both)

	for _, at := range []moment{kept, answered} {
		for _, read := range reads {
			t.Run(at.name+", "+read.name, func(t *testing.T) {
				doc, _ := world.ReadAt(t, read.target, at.cut)
				if named := agentOf(t, doc, read.post); named != at.agent {
					t.Fatalf("the attempt at the cut names the agent %q, want %q", named, at.agent)
				}
			})
		}
		t.Run(at.name+", the agent's answers", func(t *testing.T) {
			doc, _ := world.ReadAt(t, answers, at.cut)
			if ids := listed(doc); !slices.Equal(ids, at.items) {
				t.Fatalf("the answers at the cut list %v, want %v: the comment is %s, the message %s", ids, at.items, comment, message)
			}
		})
	}
}

// TestTheOpenAsksAtACutAreTheOnesOpenThen: an ask closed after the cut is open at it, whatever its
// row says now, and one closed before it is not. Two rows are written as no write today leaves
// them: one closed half an hour before the cut, as a server whose clock runs behind the database's
// would stamp it, and one closed with no time. A third is dated half an hour after the cut, and its
// event before it. since takes an ask that opened at its very time.
func TestTheOpenAsksAtACutAreTheOnesOpenThen(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOO")
	database := api.ServerDepsForTest(world.Served).Store
	exec := func(statement string, args ...any) {
		t.Helper()
		if tag, err := database.Pool.Exec(t.Context(), statement, args...); err != nil || tag.RowsAffected() == 0 {
			t.Fatalf("%s: %d rows, %v", statement, tag.RowsAffected(), err)
		}
	}
	names := map[string]string{}
	open := func(issue, name string) string {
		t.Helper()
		id := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
			map[string]any{"question": "Is this one open: " + name + "?"})).ID
		names[id] = name
		return id
	}
	answer := func(ask string) {
		t.Helper()
		apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"text": "Yes."}, "alice")
	}
	reopen := func(issue string) {
		t.Helper()
		apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/issues/"+issue, map[string]any{"status": "todo"}, "alice")
	}
	issue := func(project, title string) string {
		t.Helper()
		return apitest.AsOfIssue(t, world.Handler, map[string]any{"project": project, "title": title}).Key
	}

	open(world.Issue, "never closed")
	answered := open(world.Issue, "answered after the cut")
	resolved := open(world.Issue, "resolved after the cut")
	stampedEarly := open(world.Issue, "its row closed before the cut, its event after it")
	unstamped := open(world.Issue, "closed after the cut with no time on its row")
	datedLate := open(world.Issue, "its row dated after the cut, its event before it")
	answer(open(world.Issue, "answered before the cut"))
	twice, late := issue("ASOO", "Closed and reopened before the cut"), issue("ASOO", "Reopened after the cut")
	closedTwice := open(twice, "closed and reopened before the cut, closed again after it")
	open(late, "closed before the cut, reopened after it")
	apitest.CloseIssue(t, world.Handler, twice)
	reopen(twice)
	apitest.CloseIssue(t, world.Handler, late)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOP", "name": "One closed ask"}, "alice")
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOQ", "name": "Kept from alice"}, "alice")
	setAuthor := func(ask, session string) {
		t.Helper()
		exec(`update asks set author = jsonb_set(author, '{id}', to_jsonb($2::text)) where id = $1`, ask, session)
	}
	setAuthor(open(issue("ASOQ", "Kept from alice"), "in a project that alice may not see"), "asks-out-of-sight")
	exec(`update projects set owner = 'bob', visibility = 'private' where key = 'ASOQ'`)
	alone := open(issue("ASOP", "One closed ask"), "opened and closed three hours before the cut")
	answer(alone)
	exec(`update events set created_at = created_at - interval '3 hours' where type in ('ask.opened', 'ask.answered') and payload->>'id' = $1`, alone)
	exec(`update asks set created_at = created_at - interval '3 hours',
		answer = jsonb_set(answer, '{at}', to_jsonb((answer->>'at')::timestamptz - interval '3 hours')) where id = $1`, alone)

	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	for _, ask := range []string{answered, stampedEarly, closedTwice} {
		answer(ask)
	}
	for _, ask := range []string{resolved, unstamped} {
		apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/resolve",
			map[string]any{"kind": "resolved", "reason": "Settled elsewhere."})
	}
	reopen(late)
	setAuthor(open(late, "opened after the cut"), "asks-after-the-cut")
	exec(`update asks set answer = jsonb_set(answer, '{at}', to_jsonb($2::timestamptz)) where id = $1`, stampedEarly, cut.Time().Add(-30*time.Minute))
	exec(`update asks set resolution = resolution - 'at' where id = $1`, unstamped)
	exec(`update asks set created_at = $2 where id = $1`, datedLate, cut.Time().Add(30*time.Minute))
	world.Settle(t)

	listed := func(doc any) []string {
		asks, _ := doc.(map[string]any)["asks"].([]any)
		found := []string{}
		for _, ask := range asks {
			found = append(found, names[ask.(map[string]any)["id"].(string)])
		}
		slices.Sort(found)
		return found
	}
	atTheCut := []string{
		"answered after the cut", "closed after the cut with no time on its row",
		"closed and reopened before the cut, closed again after it", "its row closed before the cut, its event after it",
		"its row dated after the cut, its event before it", "never closed", "resolved after the cut",
	}
	now := []string{"closed before the cut, reopened after it", "its row dated after the cut, its event before it", "never closed"}
	nowInTheProject := append(slices.Clone(now), "opened after the cut")
	session := apitest.SessionActor()["id"].(string)
	for target, now := range map[string][]string{"/api/v1/asks/open?project=ASOO": nowInTheProject, "/api/v1/asks/open?author_session=" + session: now} {
		if got := listed(world.ReadNow(t, target)); !slices.Equal(got, now) {
			t.Fatalf("GET %s at the present lists %q, want %q", target, got, now)
		}
		doc, _ := world.ReadAt(t, target, cut)
		if got := listed(doc); !slices.Equal(got, atTheCut) {
			t.Errorf("GET %s at the cut lists %q, want %q", target, got, atTheCut)
		}
	}
	since := url.QueryEscape(cut.Time().Add(-4 * time.Hour).Format(time.RFC3339))
	for _, scope := range []struct {
		target, what string
		opened       bool
	}{
		{"/api/v1/asks/open?project=ASOP", "a project whose one ask opened after since and closed", true},
		{"/api/v1/asks/open?author_session=asks-out-of-sight", "an agent whose one ask is in a project that the reader may not see", false},
		{"/api/v1/asks/open?author_session=asks-after-the-cut", "an agent whose one ask opened after the cut", false},
	} {
		doc, _ := world.ReadAt(t, scope.target+"&since="+since, cut)
		if answer := doc.(map[string]any); answer["opened_since"] != scope.opened || len(listed(doc)) != 0 {
			t.Errorf("at the cut, %s answers opened_since %v and lists %q, want %v and none", scope.what, answer["opened_since"], listed(doc), scope.opened)
		}
	}
	var opened time.Time
	if err := database.Pool.QueryRow(t.Context(), `select created_at from asks where id = $1`, alone).Scan(&opened); err != nil {
		t.Fatal(err)
	}
	for _, from := range []struct {
		what   string
		since  time.Time
		opened bool
	}{{"the time its one ask opened", opened, true}, {"a microsecond after it", opened.Add(time.Microsecond), false}} {
		target := "/api/v1/asks/open?project=ASOP&since=" + url.QueryEscape(from.since.UTC().Format(time.RFC3339Nano))
		then, _ := world.ReadAt(t, target, cut)
		for when, doc := range map[string]any{"at the cut": then, "at the present": world.ReadNow(t, target)} {
			if given := doc.(map[string]any)["opened_since"]; given != from.opened {
				t.Errorf("%s, a project read since %s answers opened_since %v, want %v", when, from.what, given, from.opened)
			}
		}
	}
	for login, sees := range map[string]bool{"alice": false, "bob": true} {
		response := apitest.DispatchRequest(t, world.Handler, http.MethodGet, testserver.WithAsOf(t, "/api/v1/asks/open?author_session=asks-out-of-sight&since="+since, cut), nil, login)
		if answer := apitest.DecodeBody[askroutes.OpenAsksResponse](t, response); answer.OpenedSince != sees || (answer.Count == 1) != sees {
			t.Errorf("at the cut, the private project's ask as %s: opened_since %v and %d asks, want it seen: %v", login, answer.OpenedSince, answer.Count, sees)
		}
	}
}

const deliveredPosts = apitest.DeliveredPosts

// TestAnIssuesCommentsAndAnAgentsAnswersAtACutReadNoMoreOfALongerLog: neither read at a cut reads
// more rows of events, nor of the attempts of mentions and of messages, once its issue has
// thousands more events of a kind the read is not built from, and other agents have thousands more
// attempts on another issue's posts, half of each before the cut and half after it. The first count
// is of a log that already holds twice as many of each, since on a shorter log the planner takes
// other scans of the same rows, which read more. The agent has 700 attempts of each kind from
// before the window of its answers: with the few in the window alone, the planner looks each up by
// its key whether or not the statement holds it to that.
func TestAnIssuesCommentsAndAnAgentsAnswersAtACutReadNoMoreOfALongerLog(t *testing.T) {
	t.Parallel()
	postModes, postRelations := cutFixtureWriteInventory(t, "comments", "messages", "comment_deliveries", "events")
	readRelations := make(map[string]bool)
	recorder := &testserver.EventReads{
		ForbiddenRelations: postRelations,
		ObserveRelation:    func(relation string) { readRelations[relation] = true },
	}
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.NewAsOfListener(t), Tracer: recorder, Clock: clock.Real()})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASOL", "name": "A long log"}, "alice")
	world := &testserver.AsOfThreadWorld{Handler: handler, Served: served}
	world.Issue = apitest.AsOfIssue(t, handler, map[string]any{"project": "ASOL", "title": "The issue read"}).Key
	other := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASOL", "title": "Another issue"}).Key
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	now := apitest.DatabaseClock(t, database)
	exec(deliveredPosts, other, 700, now.Add(-sessionanswers.Window-2*time.Hour), apitest.AsOfListenerSession, false)
	exec(deliveredPosts, world.Issue, 40, now.Add(-time.Minute), apitest.AsOfListenerSession, false)
	world.Settle(t)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	targets := []string{apitest.CommentListOf(world.Issue), "/api/v1/agents/" + apitest.AsOfListenerSession + "/answers"}
	read := func(target string) apitest.RowsRead {
		t.Helper()
		took := recorder.ReadAtTheCut(t, handler, database, target, cut, "events", "comment_deliveries", "message_deliveries")
		if strings.Count(took.Answer, "A mention.") != 40 {
			t.Fatalf("GET %s as of the cut lists other than the 40 mentions: %s", target, apitest.AbbreviateAnswer([]byte(took.Answer)))
		}
		return took
	}
	const added = 1000
	lengthen := func() {
		t.Helper()
		for _, from := range []time.Time{cut.Time().Add(-10 * time.Minute), cut.Time().Add(time.Millisecond)} {
			exec(commentsCutResults, world.Issue, added, from)
			writeCommentsCutGrowth(t, database, deliveredPosts, other, added, from, true)
		}
		maintainCommentsCutFixture(t, database)
	}
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze)`); err != nil {
		t.Fatal(err)
	}
	postTriggers := slices.Sorted(maps.Keys(postModes))
	requirePostModes := func() {
		t.Helper()
		actual := readCutFixtureTriggerModes(t, database.Pool.QueryRow, postTriggers, postRelations)
		var changes []string
		for _, name := range postTriggers {
			if actual[name] != postModes[name] {
				changes = append(changes, fmt.Sprintf("%s %s to %s", name, postModes[name], actual[name]))
			}
		}
		if len(changes) != 0 {
			t.Fatalf("the posts write changed trigger modes: %s", strings.Join(changes, ", "))
		}
	}
	requirePostModes()
	lengthen()
	exec(`alter table public.comments enable trigger comments_scope_marks, enable trigger comments_watermark`)
	exec(`alter table public.messages enable trigger messages_scope_marks`)
	exec(`alter table public.comment_deliveries enable trigger comment_deliveries_watermark`)
	requirePostModes()
	apitest.RequireNoMoreWork(t, targets, 0, read, lengthen)
	matchCommentsCutGrowth(t, cut.Time(), readRelations)
}

const commentsCutResults = `insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
	select $1, (select max(seq) from events where issue_key = $1) + g, 'result.recorded', '{"kind":"user","id":"alice"}',
		jsonb_build_object('id', gen_random_uuid()), false, $3::timestamptz + g * interval '1 millisecond', $3::timestamptz + g * interval '1 millisecond'
	from generate_series(1, $2::int) g`

var commentsCutGrowthTriggers = []string{
	"public.comments.comments_scope_marks",
	"public.comments.comments_watermark",
	"public.comments.comments_item_blocks_owed",
	"public.messages.messages_scope_marks",
	"public.messages.messages_item_blocks_owed",
	"public.comment_deliveries.comment_deliveries_watermark",
	"public.events.events_issue_sessions_inserted",
	"public.events.zz_row_security_stamp",
	"public.comments.zz_row_security_propagate",
	"public.messages.zz_row_security_propagate",
}

func writeCommentsCutGrowth(t *testing.T, database *store.Store, fixture, issue string, count int, from time.Time, suspend bool) time.Time {
	t.Helper()
	ctx := t.Context()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	write := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("write the growth fixture: %v\n%s", err, statement)
		}
	}
	if suspend {
		write(`set local plan_cache_mode = force_generic_plan`)
		bulk, stamps := commentsCutStampedPosts(t, tx, write, fixture, issue, count, from)
		restore := suspendCommentsCutGrowthTriggers(t, tx, write)
		write(bulk, issue, count, from, "another-agent", true, stamps)
		write(`set constraints all immediate`)
		write(`select public.recompute_issue_session($1, 'another-author')`, issue)
		restore()
	} else {
		write(fixture, issue, count, from, "another-agent", true)
	}
	var began time.Time
	if err := tx.QueryRow(ctx, `select transaction_timestamp()`).Scan(&began); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return began
}

// Sample the first and last generated event of each kind with the ordinary stamp
// function on a temporary copy of the events layout. The growth events share an
// issue and actor. Each kind must yield a single stamp across those two samples.
// matchCommentsCutGrowth checks the full resulting rows against ordinary writes.
func commentsCutStampedPosts(t *testing.T, tx pgx.Tx, write func(string, ...any), fixture, issue string, count int, from time.Time) (string, json.RawMessage) {
	t.Helper()
	const eventColumns = "issue_key, seq, type, actor, payload, notify, created_at, published_at"
	posts, events, ok := strings.Cut(fixture, "\n\tinsert into events ("+eventColumns+")")
	inputs, _, haveInputs := strings.Cut(posts, "), commented as (")
	const eventInputs = "from post cross join lateral (values"
	if !ok || !haveInputs || strings.Count(events, eventInputs) != 1 || count < 2 {
		t.Fatal("the post fixture no longer has the inputs needed to sample its event stamps")
	}
	events = strings.NewReplacer("$1,", "$1::text,", "$1)", "$1::text)").Replace(events)
	write(`create temporary table comments_cut_stamps (like public.events including defaults) on commit drop`)
	write(`create trigger comments_cut_stamp before insert on comments_cut_stamps
		for each row execute function public.events_row_security_stamp()`)
	ends := strings.Replace(events, eventInputs, "from (select * from post where g in (1, $2::int)) post cross join lateral (values", 1)
	sample := inputs + `), event_rows (` + eventColumns + `) as (` + ends + `), stamped as (
		insert into pg_temp.comments_cut_stamps (id, ` + eventColumns + `)
		select -row_number() over (order by seq), e.* from event_rows e returning *
	), by_kind as (
		select type, count(*) as rows, jsonb_agg(distinct to_jsonb(stamped) - array[
			'id', 'issue_key', 'seq', 'type', 'actor', 'payload', 'notify', 'created_at', 'published_at'
		]) as stamps from stamped group by type
	)
	select count(*), coalesce(jsonb_object_agg(type, stamps -> 0), '{}'::jsonb)
	from by_kind where rows = 2 and jsonb_array_length(stamps) = 1`
	var kinds int
	var stamps json.RawMessage
	if err := tx.QueryRow(t.Context(), sample, issue, count, from, "another-agent", true).Scan(&kinds, &stamps); err != nil || kinds != 4 {
		t.Fatalf("sample four uniform growth event stamps, got %d: %v", kinds, err)
	}
	bulk := posts + `, event_rows (` + eventColumns + `) as (` + events + `)
	insert into public.events (` + eventColumns + `,
		copied_owner_required, copied_parties, copied_project_keys, owner, parties, recipient_project,
		subject_project, target_owner_required, target_parties, target_project_keys, writer_decides,
		writer_origin, writer_person, writer_project, writer_project_known, writer_recorded)
	select e.*, s.copied_owner_required, s.copied_parties, s.copied_project_keys, s.owner, s.parties,
		s.recipient_project, s.subject_project, s.target_owner_required, s.target_parties, s.target_project_keys,
		s.writer_decides, s.writer_origin, s.writer_person, s.writer_project, s.writer_project_known, s.writer_recorded
	from event_rows e
	cross join lateral jsonb_populate_record(null::public.events, $6::jsonb -> e.type) s
	order by e.seq`
	return bulk, stamps
}

func suspendCommentsCutGrowthTriggers(t *testing.T, tx pgx.Tx, write func(string, ...any)) func() {
	t.Helper()
	before := readCutFixtureTriggerModes(t, tx.QueryRow, commentsCutGrowthTriggers, nil)
	var restore []string
	for _, name := range commentsCutGrowthTriggers {
		parts := strings.Split(name, ".")
		table := pgx.Identifier(parts[:2]).Sanitize()
		trigger := pgx.Identifier(parts[2:]).Sanitize()
		var mode string
		switch before[name] {
		case "A":
			mode = "enable always"
		case "O":
			mode = "enable"
		default:
			t.Fatalf("unexpected growth fixture trigger mode %s: %q", name, before[name])
		}
		write("alter table " + table + " disable trigger " + trigger)
		restore = append(restore, "alter table "+table+" "+mode+" trigger "+trigger)
	}
	return func() {
		t.Helper()
		for _, statement := range restore {
			write(statement)
		}
		after := readCutFixtureTriggerModes(t, tx.QueryRow, commentsCutGrowthTriggers, nil)
		if !maps.Equal(before, after) {
			t.Fatalf("growth fixture changed trigger modes from %v to %v", before, after)
		}
	}
}

const commentsCutMaintenance = `vacuum (analyze) events, comments, messages, comment_deliveries, message_deliveries, post_body_history, session_projects`

func maintainCommentsCutFixture(t *testing.T, database *store.Store) {
	t.Helper()
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, commentsCutMaintenance); err != nil {
		t.Fatal(err)
	}
}

func matchCommentsCutGrowth(t *testing.T, cut time.Time, readRelations map[string]bool) {
	t.Helper()
	for _, relation := range []string{"events", "comment_deliveries", "message_deliveries"} {
		if !readRelations[relation] {
			t.Fatalf("no historical read plan named %s", relation)
		}
	}
	for _, relation := range []string{"comments", "messages", "post_body_history", "issue_sessions", "session_projects"} {
		readRelations[relation] = true
	}
	relations := slices.Sorted(maps.Keys(readRelations))
	const startPosts = "gen_random_uuid() as id, gen_random_uuid() as message_id"
	const repeatablePosts = "md5('comment:' || $1::text || extract(epoch from $3::timestamptz)::text || g)::uuid as id, md5('message:' || $1::text || extract(epoch from $3::timestamptz)::text || g)::uuid as message_id"
	const startResults = "jsonb_build_object('id', gen_random_uuid())"
	const repeatableResults = "jsonb_build_object('id', md5('result:' || $1::text || extract(epoch from $3::timestamptz)::text || g)::uuid)"
	if strings.Count(deliveredPosts, startPosts) != 1 || strings.Count(commentsCutResults, startResults) != 1 {
		t.Fatal("the growth fixture no longer assigns the IDs that the slice replays")
	}
	posts := strings.Replace(deliveredPosts, startPosts, repeatablePosts, 1)
	results := strings.Replace(commentsCutResults, startResults, repeatableResults, 1)

	type digest struct {
		rows int
		hash string
	}
	replay := func(t *testing.T, suspend bool) map[string]digest {
		t.Helper()
		ctx := t.Context()
		database := storetest.Open(t)
		exec := func(statement string, args ...any) {
			t.Helper()
			if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
				t.Fatalf("write the slice: %v\n%s", err, statement)
			}
		}
		const issue, other = "ASOL-1", "ASOL-2"
		created := cut.Add(-sessionanswers.Window - 3*time.Hour)
		exec(`insert into projects(key, name, owner, default_assignee, created_at)
			values ('ASOL', 'A long log', 'alice', 'alice', $1)`, created)
		exec(`insert into issues(key, title, project_key, number, created_by, rank, created_at, updated_at) values
			('ASOL-1', 'The issue read', 'ASOL', 1, '{"kind":"user","id":"alice"}', 'a0', $1, $1),
			('ASOL-2', 'Another issue', 'ASOL', 2, '{"kind":"user","id":"alice"}', 'a1', $1, $1)`, created)
		const size = 2
		exec(posts, other, size, cut.Add(-sessionanswers.Window-2*time.Hour), apitest.AsOfListenerSession, false)
		exec(posts, issue, size, cut.Add(-time.Minute), apitest.AsOfListenerSession, false)
		var firstGrowth time.Time
		for _, from := range []time.Time{cut.Add(-10 * time.Minute), cut.Add(time.Millisecond)} {
			exec(results, issue, size, from)
			began := writeCommentsCutGrowth(t, database, posts, other, size, from, suspend)
			if firstGrowth.IsZero() {
				firstGrowth = began
			}
		}
		var firstAt time.Time
		if err := database.Pool.QueryRow(ctx, `select first_at from public.session_projects
			where session_id = 'another-author' and project_key = 'ASOL'`).Scan(&firstAt); err != nil || !firstAt.Equal(firstGrowth) {
			t.Fatalf("the slice's session-project row must date its first growth transaction: got %v and %v, want %v", firstAt, err, firstGrowth)
		}
		maintainCommentsCutFixture(t, database)
		observed := make(map[string]digest, len(relations))
		for _, relation := range relations {
			var value digest
			projection := `to_jsonb(r)`
			var args []any
			if relation == "session_projects" {
				projection = `case when r.session_id = 'another-author' and r.project_key = 'ASOL'
					then jsonb_set(to_jsonb(r), '{first_at}', to_jsonb(r.first_at - $1::timestamptz))
					else to_jsonb(r) end`
				args = append(args, firstGrowth)
			}
			statement := `select count(*), encode(sha256(convert_to(
				coalesce(jsonb_agg(record_value order by record_value), '[]'::jsonb)::text, 'UTF8')), 'hex')
				from (select ` + projection + ` as record_value from ` + pgx.Identifier{"public", relation}.Sanitize() + ` r) digested`
			if err := database.Pool.QueryRow(ctx, statement, args...).Scan(&value.rows, &value.hash); err != nil {
				t.Fatalf("digest the slice's %s: %v", relation, err)
			}
			observed[relation] = value
		}
		for relation, rows := range map[string]int{
			"comments": 4 * size, "messages": 4 * size, "comment_deliveries": 4 * size,
			"message_deliveries": 4 * size, "events": 18 * size,
		} {
			if observed[relation].rows != rows {
				t.Fatalf("the slice has %d rows of %s, want %d", observed[relation].rows, relation, rows)
			}
		}
		return observed
	}

	var stock, optimized map[string]digest
	if !t.Run("ordinary_fixture_slice", func(t *testing.T) { stock = replay(t, false) }) {
		return
	}
	if !t.Run("suspended_fixture_slice", func(t *testing.T) { optimized = replay(t, true) }) {
		return
	}
	for _, relation := range relations {
		if stock[relation] != optimized[relation] {
			t.Errorf("growth fixture digest for %s differs with triggers on (%+v) and suspended (%+v)", relation, stock[relation], optimized[relation])
		}
	}
	t.Logf("compared growth fixture digests for %s", strings.Join(relations, ", "))
}

type unindexedWriteTrigger struct {
	name   string
	writes []string
	always bool
}

var unindexedWriteTriggers = map[string][]unindexedWriteTrigger{
	"asks": {
		{name: "asks_search_items_queue", writes: []string{"search_items_queue"}},
		{name: "asks_search_term_queue", writes: []string{"search_term_queue"}},
		{name: "meaning_vectors_ask_insert", writes: []string{"meaning_vectors_owner_repairs"}},
		{name: "user_threads_ask", writes: []string{"user_threads"}},
	},
	"comments": {
		{name: "comments_search_items_queue", writes: []string{"search_items_queue"}},
		{name: "comments_search_term_queue", writes: []string{"search_term_queue"}},
		{name: "meaning_vectors_comment_insert", writes: []string{"meaning_vectors_owner_repairs"}},
		{name: "user_threads_comment", writes: []string{"user_threads"}},
		{name: "comments_item_blocks_owed", writes: []string{"comment_block_state"}},
		{name: "comments_refs_forms_owed_insert", writes: []string{"refs_forms_owed"}},
		{name: "comments_refs_grammar_owed_insert", writes: []string{"refs_grammar_owed"}},
		{name: "comments_scope_marks", writes: []string{"comment_list_marks", "comment_watermarks"}, always: true},
		{name: "comments_watermark", writes: []string{"comment_list_marks", "comment_watermarks"}, always: true},
	},
	"messages": {
		{name: "messages_search_items_queue", writes: []string{"search_items_queue"}},
		{name: "messages_search_term_queue", writes: []string{"search_term_queue"}},
		{name: "meaning_vectors_message_insert", writes: []string{"meaning_vectors_owner_repairs"}},
		{name: "user_threads_message", writes: []string{"user_threads"}},
		{name: "messages_item_blocks_owed", writes: []string{"message_block_state"}},
		{name: "messages_refs_forms_owed", writes: []string{"refs_forms_owed"}},
		{name: "messages_refs_grammar_owed", writes: []string{"refs_grammar_owed"}},
		{name: "messages_scope_marks", writes: []string{"comment_list_marks", "comment_watermarks"}, always: true},
	},
	"comment_deliveries": {
		{name: "comment_deliveries_watermark", writes: []string{"comment_list_marks", "comment_watermarks"}, always: true},
	},
	"events": {
		{name: "events_issue_sessions_inserted", writes: []string{"issue_sessions"}},
	},
}

func readCutFixtureTriggerModes(t *testing.T, query func(context.Context, string, ...any) pgx.Row, names, relations []string) map[string]string {
	t.Helper()
	var modes map[string]string
	var missingRelations []string
	err := query(t.Context(), `
		select coalesce(jsonb_object_agg(n.nspname || '.' || c.relname || '.' || t.tgname, t.tgenabled::text), '{}'::jsonb),
		       array(select name from unnest($2::text[]) as supplied(name)
		             where to_regclass('public.' || quote_ident(name)) is null)
		from pg_catalog.pg_trigger t
		join pg_catalog.pg_class c on c.oid = t.tgrelid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and (n.nspname || '.' || c.relname || '.' || t.tgname) = any($1::text[])`,
		names, relations).Scan(&modes, &missingRelations)
	if err != nil {
		t.Fatalf("read the growth fixture's trigger modes: %v", err)
	}
	if len(modes) == 0 || len(modes) != len(names) || len(missingRelations) != 0 {
		t.Fatalf("read %d of %d growth trigger modes, with missing write relations %v", len(modes), len(names), missingRelations)
	}
	return modes
}

func cutFixtureWriteInventory(t *testing.T, tables ...string) (map[string]string, []string) {
	t.Helper()
	modes := map[string]string{}
	relations := map[string]bool{}
	for _, table := range tables {
		triggers := unindexedWriteTriggers[table]
		if len(triggers) == 0 {
			t.Fatalf("no unindexed write triggers are listed for %s", table)
		}
		for _, trigger := range triggers {
			if len(trigger.writes) == 0 {
				t.Fatalf("no write relations are listed for trigger %s.%s", table, trigger.name)
			}
			name := "public." + table + "." + trigger.name
			if _, exists := modes[name]; exists {
				t.Fatalf("duplicate growth fixture trigger %s", name)
			}
			mode := "O"
			if trigger.always {
				mode = "A"
			}
			modes[name] = mode
			for _, relation := range trigger.writes {
				relations[relation] = true
			}
		}
	}
	return modes, slices.Sorted(maps.Keys(relations))
}

const askedQuestions = apitest.AskedQuestions

// TestTheOpenAsksAtACutBuildNoAskOfAnotherScope: the open asks of a project and of an agent at a
// cut build none of the thousand more asks of another agent that are open at the cut in another
// project, nor of the thousand more, there and in the project read, that opened after since and
// closed hours before the cut. Of those the read asks only if there is one. A read that builds an
// ask reads a row of events for it, so one that builds a group of them reads a thousand more. Nor
// does either read a row, of any table, of the documents and issues that another project has with
// no ask on them, or write a temporary file. Thousands of other issues have an ask each: with every
// ask on a few issues, the planner looks an issue up once and keeps it, whatever the statement
// says. On a longer log the planner can take the 40 asks of the scope through a few more scans, so
// a count may rise by less than half a group. The first count is of a database that already holds
// as many of each.
func TestTheOpenAsksAtACutBuildNoAskOfAnotherScope(t *testing.T) {
	t.Parallel()
	_, askRelations := cutFixtureWriteInventory(t, "asks")
	recorder := &testserver.EventReads{ForbiddenRelations: askRelations}
	handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Tracer: recorder, Clock: clock.Real()})
	issues := map[string]string{}
	for _, project := range []string{"BUSY", "QUIET", "OTHER"} {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Asks at a cut"}, "alice")
		issues[project] = apitest.AsOfIssue(t, handler, map[string]any{"project": project, "title": "Asks at a cut"}).Key
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time().Add(time.Millisecond))
	since := cut.Time().Add(-4 * time.Hour)
	ask := func(project string, count int, at time.Time, agent string, answered bool) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), askedQuestions, issues[project], count, at, agent, answered); err != nil {
			t.Fatalf("write %d asks in %s: %v", count, project, err)
		}
	}
	ask("BUSY", 40, since.Add(-time.Hour), "asks-here", false)
	ask("BUSY", 1, since.Add(time.Minute), "asks-here", true)
	ask("QUIET", 5, since.Add(-time.Hour), "asks-rarely", false)
	sinceThen := "&since=" + url.QueryEscape(since.Format(time.RFC3339))
	const project, agent = "/api/v1/asks/open?project=", "/api/v1/asks/open?author_session="
	want := map[string]askroutes.OpenAsksResponse{
		project + "BUSY" + sinceThen:      {Count: 40, OpenedSince: true},
		project + "QUIET":                 {Count: 5},
		project + "QUIET" + sinceThen:     {Count: 5},
		agent + "asks-here":               {Count: 40},
		agent + "asks-here" + sinceThen:   {Count: 40, OpenedSince: true},
		agent + "asks-rarely" + sinceThen: {Count: 5},
	}
	read := func(target string, tables ...string) apitest.RowsRead {
		t.Helper()
		took := recorder.ReadAtTheCut(t, handler, database, target, cut, tables...)
		var answer askroutes.OpenAsksResponse
		if err := json.Unmarshal([]byte(took.Answer), &answer); err != nil {
			t.Fatalf("decode GET %s: %v", target, err)
		}
		if answer.Count != want[target].Count || answer.OpenedSince != want[target].OpenedSince {
			t.Fatalf("GET %s as of the cut lists %d asks with opened_since %v, want %d and %v",
				target, answer.Count, answer.OpenedSince, want[target].Count, want[target].OpenedSince)
		}
		return took
	}
	const group = 1000
	analyze := func(written string) {
		t.Helper()
		if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `vacuum (analyze) `+written); err != nil {
			t.Fatal(err)
		}
	}
	targets := slices.Sorted(maps.Keys(want))
	apitest.RequireNoMoreWork(t, targets, group/2, func(target string) apitest.RowsRead { return read(target, "events") }, func() {
		t.Helper()
		ask("BUSY", group, since.Add(time.Hour), "another-agent", true)
		ask("OTHER", group, since.Add(time.Hour), "another-agent", true)
		ask("OTHER", group, since.Add(time.Hour), "another-agent", false)
		analyze("asks, events, issues, projects, people")
	})
	newest := 1
	owners := func() {
		t.Helper()
		first, last := newest+1, newest+2*group
		newest = last
		keys := fmt.Sprintf(`array(select 'OTHER-' || n from generate_series(%d, %d) n)`, first, last)
		apitest.RunCutBulk(t, database, fmt.Sprintf("write the issues OTHER-%d to OTHER-%d and a document for each", first, last), slices.Concat(
			[]apitest.CutBulkStatement{{Text: `alter table artifacts disable trigger artifacts_scope_marks`, Arguments: nil}},
			apitest.CutBulkInsert(apitest.CutBulkStatement{Text: unaskedOwners, Arguments: []any{"OTHER", first, last, since.Add(-time.Hour)}}, keys),
			[]apitest.CutBulkStatement{
				{Text: `alter table artifacts enable trigger artifacts_scope_marks`, Arguments: nil},
				{Text: `select issue_resolved_recompute(` + keys + `, false)`, Arguments: nil},
			}))
	}
	owners()
	if _, err := database.Pool.Exec(t.Context(), askedOnEachIssue, "OTHER", since.Add(-time.Hour)); err != nil {
		t.Fatalf("write an ask on each issue of OTHER: %v", err)
	}
	apitest.RequireNoMoreWork(t, targets, group/2, func(target string) apitest.RowsRead {
		t.Helper()
		took := read(target)
		if took.Temporary > 0 {
			t.Errorf("GET %s as of the cut wrote %.0f blocks to temporary files, want none", target, took.Temporary)
		}
		return took
	}, func() {
		t.Helper()
		owners()
		analyze("asks, events, issues, artifacts")
	})
}

const unaskedOwners = `
	with written as (
		insert into issues (key, project_key, number, title, created_by, rank, created_at, updated_at)
		select $1 || '-' || n, $1, n, 'No ask is on it', '{"kind":"user","id":"alice"}', 'U' || n, $4, $4
		from generate_series($2::int, $3::int) n
		returning number
	)
	insert into artifacts (project_key, slug, name, kind, created_by, created_at)
	select $1, 'unasked-' || number, 'No ask is on it', 'doc', '{"kind":"user","id":"alice"}', $4 from written`

const askedOnEachIssue = `
	with ask as (
		select gen_random_uuid() as id, i.key, $2::timestamptz + i.number * interval '1 microsecond' as at, '{"kind":"session","id":"another-agent"}'::jsonb as author
		from issues i where i.project_key = $1
	), opened as (
		insert into asks (id, issue_key, author, question, created_at) select id, key, author, 'A question?', at from ask
	)
	insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at)
	select key, (select coalesce(max(e.seq), 0) + 1 from events e where e.issue_key = key), 'ask.opened', author,
		jsonb_build_object('id', id, 'issue_key', key, 'author', author, 'question', 'A question?', 'options', '[]'::jsonb, 'created_at', at, 'state', 'open'),
		false, at, at
	from ask`

// TestAnAnswersPollWithASinceAfterTheCutAnswersNothing: an agent's answers poll whose since is
// later than the cut answers no items as of the cut (decision 12), since nothing after the cut
// exists at it: a since between the cut and now, where the present read lists the message sent
// after the cut, and a since later than now, which the present read refuses as a time in the
// future. Under a token that carries a cut, pi-envoy's own poll so gets an empty answer, not 400.
// If this test fails because it is brittle, delete it.
func TestAnAnswersPollWithASinceAfterTheCutAnswersNothing(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOP")
	send := func(body string) model.Message {
		t.Helper()
		return world.Message(t, map[string]any{"body": body, "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"}, "alice")
	}
	send("Sent before the cut.")
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time().Add(time.Millisecond))
	after := send("Sent after the cut.")
	world.Settle(t)

	answers := "/api/v1/agents/" + apitest.AsOfListenerSession + "/answers"
	afterTheCut := after.CreatedAt.Add(-time.Millisecond)
	if !afterTheCut.After(cut.Time()) {
		t.Fatalf("the message after the cut was made at %s, not after the cut %s", after.CreatedAt, cut)
	}
	apitest.AwaitGoClockPast(t, "the present poll", afterTheCut)
	listed := func(doc any) []any {
		items, _ := doc.(map[string]any)["items"].([]any)
		ids := []any{}
		for _, item := range items {
			ids = append(ids, item.(map[string]any)["id"])
		}
		return ids
	}
	t.Run("a since between the cut and now", func(t *testing.T) {
		target := answers + "?" + url.Values{"since": {afterTheCut.Format(time.RFC3339Nano)}}.Encode()
		if ids := listed(world.ReadNow(t, target)); !slices.Equal(ids, []any{after.ID}) {
			t.Fatalf("the present poll lists %v, want the message sent after the cut, %s", ids, after.ID)
		}
		doc, _ := world.ReadAt(t, target, cut)
		if ids := listed(doc); len(ids) != 0 || fmt.Sprint(doc.(map[string]any)["total"]) != "0" {
			t.Errorf("the poll as of the cut answers %s, want no items", apitest.AbbreviateValue(doc))
		}
	})
	t.Run("a since later than now", func(t *testing.T) {
		later := time.Now().UTC().Add(time.Hour)
		target := answers + "?" + url.Values{"since": {later.Format(time.RFC3339Nano)}}.Encode()
		if present := apitest.DispatchRequest(t, world.Handler, http.MethodGet, target, nil, "alice"); present.Code != http.StatusBadRequest {
			t.Fatalf("the present poll of a since in the future: status=%d body=%s, want 400", present.Code, present.Body.String())
		}
		doc, _ := world.ReadAt(t, target, cut)
		if ids := listed(doc); len(ids) != 0 {
			t.Errorf("the poll as of the cut answers %v, want no items", ids)
		}
		if since := fmt.Sprint(doc.(map[string]any)["since"]); !apitest.NamesInstant(since, later) {
			t.Errorf("the poll as of the cut names since %s, want the since it was sent, %s", since, later.Format(time.RFC3339Nano))
		}
	})
}

// TestAReplyBlockAtACutIsLeftOut: no record gives at a cut the block a reply names. The block
// index keeps no record of the blocks of a comment or a message at the cut, and no record gives a
// part of an ask either (reason P, asks.LeaveOutParts), whether or not the ask changed after the
// cut (one ask answered after it, one not). So every route that shows a reply to such a block
// leaves out the block's text and whether it is removed, and names both absent (reason E), for a
// comment or a message edited after the cut and for a comment that was not. A read with display
// trees leaves out the tree of that text too, and names it absent, so no word written after the
// cut reaches the answer through the tree; a read with none gives no tree and names none. The
// block's node and id are the reply's own, and are given.
func TestAReplyBlockAtACutIsLeftOut(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOB")
	handler := world.Handler
	edited := world.Comment(t, map[string]any{"body": "Alpha.\n\nBeta."})
	kept := world.Comment(t, map[string]any{"body": "Gamma.\n\nDelta."})
	onEdited := world.Comment(t, map[string]any{"body": "On beta.", "reply_to": edited, "reply_to_block": "b2"})
	onKept := world.Comment(t, map[string]any{"body": "On delta.", "reply_to": kept, "reply_to_block": "b2"})
	message := world.Message(t, map[string]any{"body": "One.\n\nTwo."}, "alice").ID
	onMessage := world.Message(t, map[string]any{"body": "On two.", "in_reply_to": message, "in_reply_to_block": "b2"}, "bob").ID
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks", map[string]any{
		"question": "Which day do we ship?", "options": []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}},
	})).ID
	onAsk := world.Comment(t, map[string]any{"body": "Monday works.", "ask_id": ask, "reply_to_block": "b2"})
	keptAsk := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks", map[string]any{
		"question": "Which day do we freeze?", "options": []map[string]string{{"label": "Thursday"}, {"label": "Friday"}},
	})).ID
	onKeptAsk := world.Comment(t, map[string]any{"body": "Thursday works.", "ask_id": keptAsk, "reply_to_block": "b2"})
	world.Settle(t)
	cut := takeCut()
	apitest.AwaitDatabasePast(t, api.ServerDepsForTest(world.Served).Store, cut.Time())
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/comments/"+edited, map[string]any{"body": "Alpha.\n\nBeta, rewritten after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "One.\n\nTwo, rewritten after the cut."}, "alice")
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{"selected": []string{"Monday"}}, "alice")
	world.Settle(t)

	issue := "/api/v1/issues/" + world.Issue
	for _, read := range []struct {
		name    string
		target  string
		leftOut []string
	}{
		{"the issue's comments", issue + "/comments", []string{onEdited, onKept, onAsk, onKeptAsk}},
		{"the reply to the comment edited after the cut", "/api/v1/comments/" + onEdited, []string{onEdited}},
		{"the comment edited after the cut", "/api/v1/comments/" + edited, []string{onEdited}},
		{"the comment not edited after the cut", "/api/v1/comments/" + kept, []string{onKept}},
		{"the reply to the ask answered after the cut", "/api/v1/comments/" + onAsk, []string{onAsk}},
		{"the reply to the ask not answered after the cut", "/api/v1/comments/" + onKeptAsk, []string{onKeptAsk}},
		{"the issue's messages", issue + "/messages", []string{onMessage}},
		{"the reply to the message under its issue", issue + "/messages/" + onMessage, []string{onMessage}},
		{"the message edited after the cut", "/api/v1/messages/" + message, []string{onMessage}},
		{"the ask answered after the cut", "/api/v1/asks/" + ask, []string{onAsk}},
		{"the ask not answered after the cut", "/api/v1/asks/" + keptAsk, []string{onKeptAsk}},
		{"the issue's asks with their threads", issue + "/asks?thread=1", []string{onAsk, onKeptAsk}},
		{"the inbox", "/api/v1/inbox", []string{onAsk, onKeptAsk}},
	} {
		t.Run(read.name, func(t *testing.T) {
			doc, absent := world.ReadAt(t, read.target, cut)
			treesDoc, treesAbsent := world.ReadTreesAt(t, read.target, cut)
			for _, id := range read.leftOut {
				place, block := replyBlockIn(t, doc, id, "b2")
				for _, member := range []string{"text", "removed"} {
					if value, given := block[member]; given {
						t.Errorf("%s/%s at the cut is %s, and no record gives the block at the cut: the answer leaves it out",
							place, member, apitest.AbbreviateValue(value))
					}
					if !apitest.NamedAbsent(absent, apitest.PointerJoin(place, member)) {
						t.Errorf("the answer at the cut names %v absent, want %s", absent, apitest.PointerJoin(place, member))
					}
				}
				if apitest.NamedAbsent(absent, apitest.PointerJoin(place, "text_tree")) {
					t.Errorf("the answer at the cut without display trees names %v absent, want no %s: it gives no tree",
						absent, apitest.PointerJoin(place, "text_tree"))
				}
				place, block = replyBlockIn(t, treesDoc, id, "b2")
				for _, member := range []string{"text", "removed", "text_tree"} {
					if value, given := block[member]; given {
						t.Errorf("%s/%s at the cut with display trees is %s, and no record gives the block at the cut: the answer leaves it out",
							place, member, apitest.AbbreviateValue(value))
					}
					if !apitest.NamedAbsent(treesAbsent, apitest.PointerJoin(place, member)) {
						t.Errorf("the answer at the cut with display trees names %v absent, want %s", treesAbsent, apitest.PointerJoin(place, member))
					}
				}
			}
			for _, held := range append(apitest.StringsHolding(doc, "rewritten after the cut"), apitest.StringsHolding(treesDoc, "rewritten after the cut")...) {
				t.Errorf("%s at the cut holds words written after the cut", held)
			}
		})
	}
}

// TestAPostsReplyBlockIsLeftOutAtACutThoughNoEventFollowsIt: the block index keeps no record of
// the blocks of a comment or a message at a cut, and the block-index reconciliation rewrites them
// with no event, dating what it writes from the post's own last edit, which is before the cut
// here (refs.IndexOwedItemBlocks). So a reply to a block of a comment or of a message reads at the
// cut with no text of the block, no word of whether it is removed and, with display trees, no
// tree of the text, and the answer names the three absent, though no event of the post follows
// the cut. Each post here is the post as an older build that cut its excerpts another way leaves
// it, which the reconciliation re-indexes after the cut: the read at the cut gave the older
// excerpt, and the present read gives the new one. The block's node, id and reference are the
// reply's own, and read at the cut as the read at the cut gave them. A reply to a post deleted
// after the cut reads its block removed with no text, as the post reads deleted at the cut
// (decision 14), and the answer names none of the three absent.
func TestAPostsReplyBlockIsLeftOutAtACutThoughNoEventFollowsIt(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOX")
	handler, database := world.Handler, api.ServerDepsForTest(world.Served).Store
	ctx := context.Background()
	target := world.Comment(t, map[string]any{"body": "Alpha.\n\nBeta."})
	onTarget := world.Comment(t, map[string]any{"body": "On beta.", "reply_to": target, "reply_to_block": "b2"})
	withdrawn := world.Comment(t, map[string]any{"body": "Gamma.\n\nDelta."})
	onWithdrawn := world.Comment(t, map[string]any{"body": "On delta.", "reply_to": withdrawn, "reply_to_block": "b2"})
	message := world.Message(t, map[string]any{"body": "One.\n\nTwo."}, "alice").ID
	onMessage := world.Message(t, map[string]any{"body": "On two.", "in_reply_to": message, "in_reply_to_block": "b2"}, "bob").ID
	world.Settle(t)
	posts := []struct {
		kind                          refs.ItemKind
		id, blocks, state, key, older string
	}{
		{refs.ItemComment, target, "comment_blocks", "comment_block_state", "comment_id", "Beta, as an older build cut it."},
		{refs.ItemMessage, message, "message_blocks", "message_block_state", "message_id", "Two, as an older build cut it."},
	}
	for _, post := range posts {
		if tag, err := database.Pool.Exec(ctx, `update `+post.blocks+` set excerpt = $2 where `+post.key+` = $1::uuid and block_id = 'b2'`,
			post.id, post.older); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write b2 of %s %s as an older build cut it: %s, %v", post.kind, post.id, tag, err)
		}
		if tag, err := database.Pool.Exec(ctx, `update `+post.state+` set body_sha256 = 'an older build''s sum' where `+post.key+` = $1::uuid`,
			post.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("write the sum of %s %s as an older build wrote it: %s, %v", post.kind, post.id, tag, err)
		}
	}
	issue := "/api/v1/issues/" + world.Issue
	reads := []struct {
		name    string
		target  string
		replies []string
	}{
		{"the issue's comments", issue + "/comments", []string{onTarget, onWithdrawn}},
		{"the comment re-indexed after the cut", "/api/v1/comments/" + target, []string{onTarget}},
		{"the reply to the re-indexed comment", "/api/v1/comments/" + onTarget, []string{onTarget}},
		{"the reply to the comment deleted after the cut", "/api/v1/comments/" + onWithdrawn, []string{onWithdrawn}},
		{"the issue's messages", issue + "/messages", []string{onMessage}},
		{"the message re-indexed after the cut", "/api/v1/messages/" + message, []string{onMessage}},
		{"the reply to the re-indexed message under its issue", issue + "/messages/" + onMessage, []string{onMessage}},
	}
	then := map[string]any{}
	for _, read := range reads {
		then[read.target] = world.ReadNow(t, read.target)
	}
	cut := takeCut()
	apitest.AwaitDatabasePast(t, database, cut.Time())
	for _, post := range posts {
		if tag, err := database.Pool.Exec(ctx, `update `+post.state+` set owed_at = now() where `+post.key+` = $1::uuid`, post.id); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("owe %s %s its block index: %s, %v", post.kind, post.id, tag, err)
		}
		if indexed, err := refs.IndexOwedItemBlocks(ctx, database.Pool.Begin, refs.OwedItemBlock{Kind: post.kind, ID: post.id}, apitest.TestOrigins); err != nil || !indexed {
			t.Fatalf("the reconciliation indexed %s %s = %v (%v), want it indexed", post.kind, post.id, indexed, err)
		}
		var excerpt string
		var changedAt time.Time
		if err := database.Pool.QueryRow(ctx, `select excerpt, changed_at from `+post.blocks+` where `+post.key+` = $1::uuid and block_id = 'b2'`,
			post.id).Scan(&excerpt, &changedAt); err != nil {
			t.Fatalf("read b2 of %s %s: %v", post.kind, post.id, err)
		}
		if excerpt == post.older || changedAt.After(cut.Time()) {
			t.Fatalf("the re-index left b2 of %s %s with the excerpt %q, changed at %s; want the excerpt rewritten, changed before the cut %s",
				post.kind, post.id, excerpt, changedAt, cut)
		}
	}
	apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v1/comments/"+withdrawn, nil, "alice")
	world.Settle(t)

	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			doc, absent := world.ReadAt(t, read.target, cut)
			treesDoc, treesAbsent := world.ReadTreesAt(t, read.target, cut)
			present := world.ReadNow(t, read.target)
			for _, id := range read.replies {
				place, block := replyBlockIn(t, doc, id, "b2")
				_, before := replyBlockIn(t, then[read.target], id, "b2")
				_, now := replyBlockIn(t, present, id, "b2")
				for _, member := range []string{"node", "block_id", "ref"} {
					if block[member] != before[member] {
						t.Errorf("%s/%s at the cut is %v, and the read at the cut gave %v: it is the reply's own", place, member, block[member], before[member])
					}
				}
				if id == onWithdrawn {
					if block["removed"] != true || block["text"] != "" {
						t.Errorf("%s at the cut is %s, want the block of a post deleted after the cut, removed with no text", place, apitest.AbbreviateValue(block))
					}
					for _, member := range []string{"text", "removed"} {
						if len(read.replies) == 1 && apitest.NamedAbsent(absent, place+"/"+member) {
							t.Errorf("the answer at the cut names %v absent, %s among them, which the block of a deleted post gives", absent, place+"/"+member)
						}
					}
					continue
				}
				if text, _ := now["text"].(string); text == "" || text == before["text"] || now["removed"] != false {
					t.Errorf("%s at the present is %s, and the read at the cut gave %s: want the text that the re-index wrote, not removed",
						place, apitest.AbbreviateValue(now), apitest.AbbreviateValue(before))
				}
				requireNamedAbsent(t, place, block, absent, "text", "removed")
				if apitest.NamedAbsent(absent, place+"/text_tree") {
					t.Errorf("the answer at the cut without display trees names %v absent, want no %s: it gives no tree", absent, place+"/text_tree")
				}
				treesPlace, treesBlock := replyBlockIn(t, treesDoc, id, "b2")
				requireNamedAbsent(t, treesPlace, treesBlock, treesAbsent, "text", "removed", "text_tree")
			}
		})
	}
}

// TestAnAsksPartsAreLeftOutAtEveryCut: an ask's revision and the part ids of its options and of
// its answer come from the block index now, and no record gives them at a cut. An answer at a cut
// leaves them out and names them absent (reason P, asks.LeaveOutParts) for every ask, also for one
// that did not change after the cut: an ask with options, one with no option, and one answered
// before the cut. Each route that gives the ask leaves them out (its own read, the issue's ask
// list, the issue read's open asks and the inbox), and so does each of its events in the issue's
// event log, whose payloads the read fills with the present parts. So is the text of the block of
// a reply to one of its parts, whether the block is removed and, with display trees, the text's
// tree. The present read gives each ask's parts. No write changed a wording
// with no event, so each ask's read gives its wording.
func TestAnAsksPartsAreLeftOutAtEveryCut(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOK")
	handler := world.Handler
	issue := "/api/v1/issues/" + world.Issue
	open := func(question string, options ...string) string {
		t.Helper()
		body := map[string]any{"question": question}
		if len(options) > 0 {
			labels := make([]map[string]string, len(options))
			for index, label := range options {
				labels[index] = map[string]string{"label": label}
			}
			body["options"] = labels
		}
		return apitest.DecodeBody[displaymodel.AskMentionResponse](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, issue+"/asks", body)).ID
	}
	withOptions := open("Which day do we ship?", "Monday", "Tuesday")
	questionOnly := open("Do we ship this week?")
	answered := open("Which day do we review?", "Monday", "Tuesday")
	all := []string{withOptions, questionOnly, answered}
	replies, parts := map[string]string{}, map[string]string{}
	for _, id := range all {
		parts[id] = "b2"
		if id == questionOnly {
			parts[id] = "b1"
		}
		replies[id] = world.Comment(t, map[string]any{"body": "On one of its parts.", "ask_id": id, "reply_to_block": parts[id]})
	}
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/asks/"+answered+"/answer", map[string]any{"selected": []string{"Monday"}}, "alice")
	world.Settle(t)
	partIDs := func(ask displaymodel.ShapedAsk) []string {
		var ids []string
		for _, option := range ask.Options {
			ids = append(ids, option.ID)
		}
		if ask.Answer != nil {
			ids = append(ids, ask.Answer.ID)
		}
		return ids
	}
	readAsk := func(t *testing.T, response *httptest.ResponseRecorder) askroutes.AskRead {
		t.Helper()
		return apitest.DecodeBody[askroutes.AskRead](t, response)
	}
	for _, id := range all {
		present := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+id, nil, "alice")
		apitest.RequireTaken(t, "GET the ask "+id+" at the present", present, http.StatusOK)
		if ask := readAsk(t, present).Ask; ask.ID != id || ask.Revision < 1 || slices.Contains(partIDs(ask), "") {
			t.Fatalf("the present read of ask %s does not show its revision and each part id: %+v", id, ask)
		}
	}
	cut := takeCut()

	requireParts := func(t *testing.T, place string, object map[string]any, absent []string) {
		t.Helper()
		members := []string{"revision"}
		options, _ := object["options"].([]any)
		for index := range options {
			members = append(members, "options/"+strconv.Itoa(index)+"/id")
		}
		if _, holdsAnswer := object["answer"].(map[string]any); holdsAnswer {
			members = append(members, "answer/id")
		}
		requireNamedAbsent(t, place, object, absent, members...)
	}
	oneAsk := func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ShapedAsk {
		return []displaymodel.ShapedAsk{readAsk(t, response).Ask}
	}
	for _, read := range []struct {
		name, target string
		asks         func(*testing.T, *httptest.ResponseRecorder) []displaymodel.ShapedAsk
	}{
		{"the issue's asks", issue + "/asks", func(t *testing.T, response *httptest.ResponseRecorder) (asks []displaymodel.ShapedAsk) {
			for _, row := range apitest.DecodeBody[[]displaymodel.IssueAskRow](t, response) {
				asks = append(asks, row.ShapedAsk)
			}
			return asks
		}},
		{"the issue's own read", issue, func(t *testing.T, response *httptest.ResponseRecorder) (asks []displaymodel.ShapedAsk) {
			for _, row := range apitest.DecodeBody[core.IssueDetailForTest](t, response).OpenAsks {
				asks = append(asks, row.ShapedAsk)
			}
			return asks
		}},
		{"the inbox", "/api/v1/inbox", func(t *testing.T, response *httptest.ResponseRecorder) (asks []displaymodel.ShapedAsk) {
			for _, row := range apitest.DecodeBody[[]core.InboxAskForTest](t, response) {
				asks = append(asks, row.ShapedAsk)
			}
			return asks
		}},
		{"the issue's events", issue + "/events", func(t *testing.T, response *httptest.ResponseRecorder) (asks []displaymodel.ShapedAsk) {
			for _, event := range apitest.DecodeBody[[]core.ScopedEvent](t, response) {
				if !strings.HasPrefix(event.Type, "ask.") {
					continue
				}
				payload, err := json.Marshal(event.Payload)
				if err != nil {
					t.Fatalf("encode the payload of event %d: %v", event.ID, err)
				}
				stored := apitest.DecodeAnswer[model.AskEventPayload](t, payload)
				ask := displaymodel.ShapedAsk{Ask: stored.Ask}
				for _, option := range stored.Options {
					ask.Options = append(ask.Options, displaymodel.AskOptionRead{AskOption: option})
				}
				if stored.Answer != nil {
					ask.Answer = &displaymodel.AskAnswerWithTree{AskAnswer: *stored.Answer}
				}
				asks = append(asks, ask)
			}
			return asks
		}},
		{"the ask with options", "/api/v1/asks/" + withOptions, oneAsk},
		{"the ask with no option", "/api/v1/asks/" + questionOnly, oneAsk},
		{"the ask answered before the cut", "/api/v1/asks/" + answered, oneAsk},
	} {
		t.Run(read.name, func(t *testing.T) {
			response, doc, absent := answerAtCut(t, handler, read.target, cut, false)
			objects := apitest.AskObjects(doc)
			typed := read.asks(t, response)
			for _, ask := range typed {
				if ask.Revision != 0 || slices.ContainsFunc(partIDs(ask), func(id string) bool { return id != "" }) {
					t.Errorf("ask %s at the cut reads revision %d and the part ids %q, want none of them", ask.ID, ask.Revision, partIDs(ask))
				}
			}
			for _, id := range all {
				if held := slices.ContainsFunc(typed, func(ask displaymodel.ShapedAsk) bool { return ask.ID == id }); held != (len(objects[id]) > 0) {
					t.Errorf("the answer at the cut holds ask %s: %t in its declared type, and %d times in its text", id, held, len(objects[id]))
				}
			}
			if id, alone := strings.CutPrefix(read.target, "/api/v1/asks/"); alone {
				if len(objects[id]) != 1 || objects[id][0].Object["question"] == "" {
					t.Fatalf("the read of ask %s at the cut holds it %d times: %s", id, len(objects[id]), apitest.AbbreviateValue(doc))
				}
				for _, member := range []string{"/ask/question", "/ask/options", "/ask/multiple", "/ask/urgency"} {
					if apitest.NamedAbsent(absent, member) {
						t.Errorf("the read of ask %s at the cut names %v absent, %s among them: no write changed its wording with no event", id, absent, member)
					}
				}
			} else if len(objects[withOptions]) == 0 || len(objects[questionOnly]) == 0 {
				t.Fatalf("the answer at the cut holds the asks %v, want both open asks %s and %s among them", slices.Sorted(maps.Keys(objects)), withOptions, questionOnly)
			}
			for _, id := range all {
				for _, ask := range objects[id] {
					requireParts(t, ask.Path, ask.Object, absent)
				}
			}
		})
	}

	typedAskEvents := func() []int64 {
		t.Helper()
		target := testserver.WithAsOf(t, issue+"/events", cut)
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		apitest.RequireTaken(t, "GET "+target, response, http.StatusOK)
		var ids []int64
		for _, event := range apitest.DecodeBody[[]core.ScopedEvent](t, response) {
			if strings.HasPrefix(event.Type, "ask.") && string(model.StoredPayloadMembers(event.Payload)["id"]) == strconv.Quote(answered) {
				ids = append(ids, event.ID)
			}
		}
		return ids
	}
	eventsAt, absentAt := world.ReadAt(t, issue+"/events", cut)
	typedAt := typedAskEvents()
	apitest.SeedExec(t, api.ServerDepsForTest(world.Served).Store, "the events of the answered ask do not decode",
		`update events set payload = jsonb_set(payload, '{urgency}', '7') where type like 'ask.%' and payload->>'id' = $1`, answered)
	undecoded, absent := world.ReadAt(t, issue+"/events", cut)
	if !slices.Equal(absent, absentAt) {
		t.Errorf("with events that do not decode the issue's events at the cut name %v absent, want %v as before", absent, absentAt)
	}
	if before, after := apitest.AskObjects(eventsAt)[answered], apitest.AskObjects(undecoded)[answered]; len(before) == 0 || len(after) != len(before) {
		t.Fatalf("the answered ask stands %d times in the events at the cut and %d times once they do not decode", len(before), len(after))
	}
	if typed := typedAskEvents(); len(typedAt) == 0 || !slices.Equal(typed, typedAt) {
		t.Fatalf("the answered ask's events at the cut are %v once they do not decode, want %v as before, and at least one", typed, typedAt)
	}
	for _, ask := range apitest.AskObjects(undecoded)[answered] {
		requireParts(t, ask.Path, ask.Object, absent)
		if count, given := ask.Object["referenced_by_count"]; given {
			t.Errorf("%s/referenced_by_count at the cut is %v, want it left out", ask.Path, count)
		}
	}

	askReplies := func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ShapedComment {
		return readAsk(t, response).Replies
	}
	for _, read := range []struct {
		name, target string
		comments     func(*testing.T, *httptest.ResponseRecorder) []displaymodel.ShapedComment
	}{
		{"reply blocks in the issue's comments", issue + "/comments", func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.ShapedComment {
			return apitest.DecodeBody[[]displaymodel.ShapedComment](t, response)
		}},
		{"reply blocks in the ask with options", "/api/v1/asks/" + withOptions, askReplies},
		{"reply blocks in the ask with no option", "/api/v1/asks/" + questionOnly, askReplies},
		{"reply blocks in the ask answered before the cut", "/api/v1/asks/" + answered, askReplies},
	} {
		t.Run(read.name, func(t *testing.T) {
			response, doc, absent := answerAtCut(t, handler, read.target, cut, false)
			treesResponse, treesDoc, treesAbsent := answerAtCut(t, handler, read.target, cut, true)
			alone := strings.HasPrefix(read.target, "/api/v1/asks/")
			for _, id := range all {
				reply := replies[id]
				if alone && len(apitest.PostsByID(doc)[reply]) == 0 {
					continue
				}
				place, block := replyBlockIn(t, doc, reply, parts[id])
				requireNamedAbsent(t, place, block, absent, "text", "removed")
				treesPlace, treesBlock := replyBlockIn(t, treesDoc, reply, parts[id])
				requireNamedAbsent(t, treesPlace, treesBlock, treesAbsent, "text", "removed", "text_tree")
				for _, comments := range [][]displaymodel.ShapedComment{read.comments(t, response), read.comments(t, treesResponse)} {
					index := slices.IndexFunc(comments, func(comment displaymodel.ShapedComment) bool { return comment.ID == reply })
					if index < 0 {
						t.Fatalf("the declared type of the answer at the cut holds no reply %s", reply)
					}
					if block := comments[index].ReplyBlock; block == nil || block.BlockID != parts[id] || block.Node == "" ||
						block.Text != "" || block.Removed || len(block.TextTree) != 0 {
						t.Errorf("the reply %s at the cut reads the block %+v, want %s with its node and no text", reply, block, parts[id])
					}
				}
			}
		})
	}
}

// TestAnAnchoredReadAtACutLeavesTheBlocksPlaceOut: the read of one comment and of one ask gives
// the place of its anchored block in the document (anchor_block), which it reads from the live
// document. At a cut the read reads no document: a stored version is markdown, which holds the id
// of a typed block only, so no record gives the place of this paragraph at the cut. The read
// leaves anchor_block out and names it absent (reason E).
func TestAnAnchoredReadAtACutLeavesTheBlocksPlaceOut(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOA")
	handler := world.Handler
	issue := apitest.AsOfIssue(t, handler, map[string]any{
		"project": "ASOA", "title": "An anchored spec", "spec": "Intro.\n\nThe second paragraph.\n",
	}).Key
	comment := apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"anchor": map[string]any{"artifact": "spec", "quote": "Intro."}, "body": "On the intro.",
	}, "alice")).ID
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"anchor": map[string]any{"artifact": "spec", "quote": "Intro."}, "question": "Is the intro right?",
	})).ID
	cut := takeCut()
	for _, read := range []struct{ name, target, object string }{
		{"the comment's own read", "/api/v1/comments/" + comment, "comment"},
		{"the ask's own read", "/api/v1/asks/" + ask, "ask"},
	} {
		t.Run(read.name, func(t *testing.T) {
			if present, _ := world.ReadNow(t, read.target).(map[string]any)[read.object].(map[string]any); present["anchor_block"] == nil {
				t.Fatalf("the present read gives no anchor_block: %s", apitest.AbbreviateValue(present))
			}
			doc, absent := world.ReadAt(t, read.target, cut)
			object, _ := doc.(map[string]any)[read.object].(map[string]any)
			if value, given := object["anchor_block"]; given {
				t.Errorf("/%s/anchor_block at the cut is %s, which no record at the cut gives: the read leaves it out", read.object, apitest.AbbreviateValue(value))
			}
			if !apitest.NamedAbsent(absent, "/"+read.object+"/anchor_block") {
				t.Errorf("the answer at the cut names %v absent, want /%s/anchor_block", absent, read.object)
			}
			if object["anchor"] == nil {
				t.Errorf("/%s/anchor at the cut is not given: the anchor is the row's", read.object)
			}
		})
	}
}

// TestAnAsksRouteReachAtACutIsLeftOutWhole: the reach of an ask's route is read from the route
// roster now, which keeps no past state. At a cut every read of the ask gives the route, which the
// issue held then, and leaves out the route's status, its holder and the reason for its status,
// and names the three absent (reason L): the ask's read, the issue's ask list with its threads and
// the inbox.
func TestAnAsksRouteReachAtACutIsLeftOutWhole(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOR")
	route := "session:" + apitest.AsOfListenerSession
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v1/issues/"+world.Issue, map[string]any{"route": route}, "alice")
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks",
		map[string]any{"question": "Who holds the route?"})).ID
	cut := takeCut()
	for _, read := range []struct{ name, target, thread string }{
		{"the ask's own read", "/api/v1/asks/" + ask, ""},
		{"the issue's asks with their threads", "/api/v1/issues/" + world.Issue + "/asks?thread=1", "/0/thread"},
		{"the inbox", "/api/v1/inbox", "/0/thread"},
	} {
		t.Run(read.name, func(t *testing.T) {
			reach := func(doc any) map[string]any {
				tokens := apitest.PointerTokens(read.thread)
				var found map[string]any
				apitest.EachParent(doc, tokens, "", func(_ string, object map[string]any) { found = object })
				if found == nil {
					t.Fatalf("the answer holds no %q: %s", apitest.OrRoot(read.thread), apitest.AbbreviateValue(doc))
				}
				return found
			}
			if present := reach(world.ReadNow(t, read.target)); present["route"] != route || present["route_status"] == nil {
				t.Fatalf("the present read gives the reach %s, want the route with its status", apitest.AbbreviateValue(present))
			}
			doc, absent := world.ReadAt(t, read.target, cut)
			object := reach(doc)
			if object["route"] != route {
				t.Errorf("%s/route at the cut is %v, want %s, the issue's route then", read.thread, object["route"], route)
			}
			for _, member := range []string{"route_status", "route_holder", "route_status_reason"} {
				if value, given := object[member]; given {
					t.Errorf("%s/%s at the cut is %s, which the roster gives now: the answer leaves it out", read.thread, member, apitest.AbbreviateValue(value))
				}
				if !apitest.NamedAbsent(absent, read.thread+"/"+member) {
					t.Errorf("the answer at the cut names %v absent, want %s/%s", absent, read.thread, member)
				}
			}
		})
	}
}

// TestAnInboxAtACutNamesAnOldApprovalsDocumentsAbsent: an approval request written before
// approval requests held their documents (its events carry an approval with no documents, which
// migration 20261102110100 filled in the row with no event) gives no documents at the cut. The
// inbox at the cut leaves approval.documents out and names it absent (reason B), as the ask's own
// read does, rather than give the empty list of documents.
func TestAnInboxAtACutNamesAnOldApprovalsDocumentsAbsent(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOV")
	database := api.ServerDepsForTest(world.Served).Store
	spec := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ASOV", "title": "An approval from before its documents", "spec": "# Spec\n\nApprove this.\n",
	}).PrimaryArtifactID
	requested := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/approval-requests",
		map[string]any{"summary": "Approve the spec."})).Ask.ID
	world.Settle(t)
	if _, err := database.Pool.Exec(context.Background(), `
		update events set payload = payload #- '{approval,documents}'
		where payload->>'id' = $1 and type like 'ask.%'`, requested); err != nil {
		t.Fatalf("write the request's events as an older build wrote them: %v", err)
	}
	cut := takeCut()
	for _, read := range []struct{ name, target string }{
		{"the inbox", "/api/v1/inbox"},
		{"the ask's own read", "/api/v1/asks/" + requested},
	} {
		t.Run(read.name, func(t *testing.T) {
			doc, absent := world.ReadAt(t, read.target, cut)
			var approval map[string]any
			switch root := doc.(type) {
			case []any:
				for _, element := range root {
					if row, _ := element.(map[string]any); row["id"] == requested {
						approval, _ = row["approval"].(map[string]any)
					}
				}
			case map[string]any:
				ask, _ := root["ask"].(map[string]any)
				approval, _ = ask["approval"].(map[string]any)
			}
			if approval == nil {
				t.Fatalf("the answer at the cut holds no approval of the request %s: %s", requested, apitest.AbbreviateValue(doc))
			}
			if value, given := approval["documents"]; given {
				t.Errorf("approval/documents at the cut is %s, which no event at the cut gives: the answer leaves it out", apitest.AbbreviateValue(value))
			}
			want := "/ask/approval/documents"
			if read.target == "/api/v1/inbox" {
				want = "/*/approval/documents"
			}
			if !slices.Contains(absent, want) {
				t.Errorf("the answer at the cut names %v absent, want %s", absent, want)
			}
		})
	}
}

// TestAnOldApprovalRequestMovedBeforeTheCutWaitsOnItsAgentThen: an approval request written before
// approval requests held their documents gives its version pair at the top level of its approval
// alone (approval.version and approval.requested_version, which migration 20261102110100 copied
// into its first document with no event). A version moved it past the version its agent handed
// over before the cut, and its agent handed it back after the cut. At the cut it waited on its
// agent, as the turn rule reads that pair, so each route that gives the request's turn gives agent
// as of the cut, where it gives human now: the issue read, for its open ask and for its spec's
// approval, the issue's asks, the ask's own read, open asks and the inbox.
func TestAnOldApprovalRequestMovedBeforeTheCutWaitsOnItsAgentThen(t *testing.T) {
	t.Parallel()
	world, takeCut := testserver.NewAsOfThreadWorld(t, "ASOM")
	database := api.ServerDepsForTest(world.Served).Store
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ASOM", "title": "An old approval moved before the cut", "spec": "# Spec\n\nApprove this.\n",
	})
	summary := map[string]any{"summary": "Approve the spec."}
	request := "/api/v1/artifacts/" + issue.PrimaryArtifactID + "/approval-requests"
	requested := apitest.DecodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, request, maps.Clone(summary))).Ask.ID
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":     []map[string]string{{"op": "insert", "after": "end", "markdown": "A paragraph that moves the request.\n"}},
		"summary": "The spec's second version",
	}, "alice")
	world.Settle(t)
	if _, err := database.Pool.Exec(context.Background(), `
		update events set payload = payload #- '{approval,documents}'
		where payload->>'id' = $1 and type like 'ask.%'`, requested); err != nil {
		t.Fatalf("write the request's events as an older build wrote them: %v", err)
	}
	var version, requestedVersion int
	if err := database.Pool.QueryRow(context.Background(), `
		select (payload->'approval'->>'version')::int, (payload->'approval'->>'requested_version')::int
		from events where payload->>'id' = $1 and type like 'ask.%' order by id desc limit 1`, requested).Scan(&version, &requestedVersion); err != nil ||
		version != 2 || requestedVersion != 1 {
		t.Fatalf("the request's newest event names version %d, requested at %d (%v); want version 2 requested at 1, which the edit moved it to",
			version, requestedVersion, err)
	}
	cut := takeCut()
	apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost, request, maps.Clone(summary))
	world.Settle(t)

	for _, read := range []struct{ name, target string }{
		{"the issue's own read", "/api/v1/issues/" + issue.Key},
		{"the issue's asks", "/api/v1/issues/" + issue.Key + "/asks"},
		{"the ask's own read", "/api/v1/asks/" + requested},
		{"open asks", "/api/v1/asks/open?project=ASOM"},
		{"the inbox", "/api/v1/inbox"},
	} {
		t.Run(read.name, func(t *testing.T) {
			if turns := requestTurns(world.ReadNow(t, read.target), requested); !turnsAre(turns, "human") {
				t.Fatalf("now the request's turns are %v, want human at each place: its agent handed it back", turns)
			}
			doc, _ := world.ReadAt(t, read.target, cut)
			if turns := requestTurns(doc, requested); !turnsAre(turns, "agent") {
				t.Errorf("at the cut the request's turns are %v, want agent at each place: a version had moved it past the version its agent handed over", turns)
			}
		})
	}
}

func requestTurns(doc any, id string) map[string]string {
	turns := map[string]string{}
	var walk func(value any, path string)
	walk = func(value any, path string) {
		switch node := value.(type) {
		case map[string]any:
			if turn, ok := node["waiting_on"].(string); ok && (node["id"] == id || node["ask_id"] == id) {
				turns[apitest.OrRoot(path)] = turn
			}
			for key, member := range node {
				walk(member, apitest.PointerJoin(path, key))
			}
		case []any:
			for index, element := range node {
				walk(element, apitest.PointerJoin(path, fmt.Sprint(index)))
			}
		}
	}
	walk(doc, "")
	return turns
}

func turnsAre(turns map[string]string, want string) bool {
	for _, turn := range turns {
		if turn != want {
			return false
		}
	}
	return len(turns) > 0
}

// TestADirectThreadAtACutIsReadByTheSessionRuleThen: a direct (issue-less) conversation is read by
// a credential without the person scope as a session that names itself in ?session=, and only
// where that session is in it: the root targets it, or it wrote a reply (readableMessageThread).
// At a cut the rule reads the conversation as it stood then. A session whose reply came after
// the cut is refused 403 THREAD_FORBIDDEN at the cut and reads the thread now; a conversation
// written after the cut is not found at the cut; the root's own session reads the thread then
// and now; and a read that names no session is refused 400 SESSION_REQUIRED at the cut too. No
// session ever leaves a conversation it is in: a root's target does not change, and no route
// deletes a direct message, so nothing a session could read at the cut is refused it now. No
// route of this build lets a session other than the root's target reply in a direct
// conversation, so that reply is stored as the rule reads it, a message of that session in the
// thread.
func TestADirectThreadAtACutIsReadByTheSessionRuleThen(t *testing.T) {
	t.Parallel()
	handler, database, root, reply, _ := testserver.DirectConversationFrom(t, "alice")
	if first := reply("On it."); first.Code != http.StatusCreated {
		t.Fatalf("s1's reply: status=%d body=%s", first.Code, first.Body.String())
	}
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	later := apitest.PostAgentMessage(t, handler, "s1", map[string]any{"body": "Written after the cut.", "delivery": "aside"}, "alice")
	if later.Code != http.StatusCreated {
		t.Fatalf("a direct message after the cut: status=%d body=%s", later.Code, later.Body.String())
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into messages (author, body, in_reply_to, target)
		values ('{"kind":"session","id":"s2"}', 'S2 joins after the cut.', $1, 'session:s1')
	`, root.ID); err != nil {
		t.Fatalf("store s2's reply in the conversation: %v", err)
	}
	laterID := apitest.DecodeBody[model.Message](t, later).ID

	read := func(t *testing.T, target string, atCut bool) *httptest.ResponseRecorder {
		t.Helper()
		if atCut {
			target = testserver.WithAsOf(t, target, cut)
		}
		return apitest.BearerRequest(t, handler, http.MethodGet, target, nil)
	}
	for _, row := range []struct {
		what, target string
		thenStatus   int
		thenCode     string
		nowStatus    int
	}{
		{"the root's session", "/api/v1/messages/" + root.ID + "?session=s1", http.StatusOK, "", http.StatusOK},
		{"a session whose reply came after the cut", "/api/v1/messages/" + root.ID + "?session=s2", http.StatusForbidden, "THREAD_FORBIDDEN", http.StatusOK},
		{"a conversation written after the cut", "/api/v1/messages/" + laterID + "?session=s1", http.StatusNotFound, "", http.StatusOK},
		{"a read that names no session", "/api/v1/messages/" + root.ID, http.StatusBadRequest, "SESSION_REQUIRED", http.StatusBadRequest},
	} {
		t.Run(row.what, func(t *testing.T) {
			if now := read(t, row.target, false); now.Code != row.nowStatus {
				t.Fatalf("the present read: status=%d body=%s, want %d", now.Code, now.Body.String(), row.nowStatus)
			}
			then := read(t, row.target, true)
			if then.Code != row.thenStatus || (row.thenCode != "" && apitest.DecodeBody[apitest.RefusalAnswer](t, then).Code != row.thenCode) {
				t.Fatalf("the read at the cut: status=%d body=%s, want %d %s", then.Code, then.Body.String(), row.thenStatus, row.thenCode)
			}
			if then.Code == http.StatusForbidden && strings.Contains(then.Body.String(), "On it.") {
				t.Errorf("the refusal at the cut gives the conversation's text: %s", then.Body.String())
			}
			if then.Code == http.StatusOK {
				if named := then.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
					t.Errorf("the read at the cut names %s %q, want the cut %s", contracts.DispatchAsOfHeader, named, cut)
				}
				thread := apitest.DecodeBody[conversations.MessageReadForTest](t, then)
				if thread.Message.ID != root.ID || len(thread.Replies) != 1 {
					t.Errorf("the thread at the cut is %s with %d replies, want %s with s1's one reply", thread.Message.ID, len(thread.Replies), root.ID)
				}
			}
		})
	}
}
