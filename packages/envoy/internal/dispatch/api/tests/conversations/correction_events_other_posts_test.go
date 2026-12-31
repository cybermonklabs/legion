//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

func deletesAPost(route core.ApiRouteForTest) bool {
	if route.Version != core.ApiV1ForTest || route.Method != http.MethodDelete || route.IDs == nil || !strings.HasSuffix(route.Pattern, "/{id}") {
		return false
	}
	_, _, err := conversations.PostHistoryOwnerForTest(refs.ItemKind(route.IDs.Kind))
	return err == nil
}

func correctionDeleteRoutes(t *testing.T) map[refs.ItemKind]string {
	t.Helper()
	routes := map[refs.ItemKind]string{}
	for _, route := range apptest.Table(false) {
		if !deletesAPost(route) {
			continue
		}
		path := route.Pattern
		kind := refs.ItemKind(route.IDs.Kind)
		if held, twice := routes[kind]; twice {
			t.Fatalf("two routes delete a %s, %s and %s: give the second posts of its own", kind, held, path)
		}
		routes[kind] = path
	}
	return routes
}

func TestNoCorrectionEventCarriesTextOfAnotherPost(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Settle: time.Hour, Register: apptest.RegisterModules})
	documentService := testserver.RoutedDocuments(t, served)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Every correction event", "The zarquoninsertedwords quick brown fox")
	routes := correctionDeleteRoutes(t)
	visits := apptest.VisitsOf(t, false, deletesAPost)

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "zarquonmessageroot opens the thread\n\nIts second paragraph.",
	}, "alice")
	messageReply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "zarquonmessagereply answers it", "in_reply_to": message.ID,
	}, "bob")
	messageBlockReply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "zarquonmessageblockreply answers its first block", "in_reply_to": message.ID, "in_reply_to_block": "b1",
	}, "bob")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquoncommentroot opens the thread\n\nIts second paragraph.",
	}, "alice")
	commentReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquoncommentreply answers it", "reply_to": comment.ID,
	}, "bob")
	commentBlockReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquoncommentblockreply answers its first block", "reply_to": comment.ID, "reply_to_block": "b1",
	}, "bob")
	ask := apitest.CreatePartAsk(t, handler, issue.Key, "zarquonaskquestion which day ships?",
		map[string]string{"label": "zarquonaskoption"}, map[string]string{"label": "Tuesday"})
	askReply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquonaskreply takes the first option", "ask_id": ask.ID, "reply_to_block": "b2",
	}, "alice")
	anchored := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquonanchored is about the fox", "anchor": map[string]any{"artifact": "spec", "quote": "quick"},
	}, "alice")
	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "zarquonsuggestion says it better",
		"anchor":     map[string]any{"artifact": "spec", "quote": "brown"},
		"suggestion": map[string]string{"replace_with": "zarquonsuggestedwords"},
	}, "alice")
	accepted := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "zarquonacceptedbody says it better",
		"anchor":     map[string]any{"artifact": "spec", "quote": "fox"},
		"suggestion": map[string]string{"replace_with": "dog"},
	}, "alice")
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+accepted.ID+"/accept", map[string]any{}, "alice"); response.Code != http.StatusOK {
		t.Fatalf("accept the suggestion: status=%d body=%s", response.Code, response.Body.String())
	}
	apitest.WriteBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: apitest.BrowserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, "zarquoninsertedwords ")
	insert := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "zarquoninsertbody adds a word",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": "zarquoninsertedwords "},
	}, "alice")
	onInsert := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "zarquonquoter asks about it", "anchor": map[string]any{"artifact": "spec", "quote": "zarquoninsertedwords"},
	}, "bob")
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Correction notes", "# Correction notes\n\nalpha bravo charlie\n")
	documentComment := func(input map[string]any, login string) model.Comment {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments", input, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("comment on the project document: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Comment](t, response)
	}
	documentRoot := documentComment(map[string]any{"body": "zarquondocumentroot opens the thread\n\nIts second paragraph."}, "alice")
	documentReply := documentComment(map[string]any{
		"body": "zarquondocumentreply answers its first block", "reply_to": documentRoot.ID, "reply_to_block": "b1",
	}, "bob")

	type madePost struct {
		name, id, author string
		kind             refs.ItemKind
		words            []string
		froze            string
		standing         bool
	}
	posts := []madePost{
		{name: "the message's plain reply", id: messageReply.ID, author: "bob", kind: refs.ItemMessage,
			words: []string{"zarquonmessagereply"}, froze: "zarquonmessageroot"},
		{name: "the message's block reply", id: messageBlockReply.ID, author: "bob", kind: refs.ItemMessage,
			words: []string{"zarquonmessageblockreply"}, froze: "zarquonmessageroot"},
		{name: "the comment's plain reply", id: commentReply.ID, author: "bob", kind: refs.ItemComment,
			words: []string{"zarquoncommentreply"}},
		{name: "the comment's block reply", id: commentBlockReply.ID, author: "bob", kind: refs.ItemComment,
			words: []string{"zarquoncommentblockreply"}, froze: "zarquoncommentroot"},
		{name: "the ask's reply", id: askReply.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquonaskreply"}, froze: "zarquonaskoption"},
		{name: "the message", id: message.ID, author: "alice", kind: refs.ItemMessage,
			words: []string{"zarquonmessageroot"}},
		{name: "the comment", id: comment.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquoncommentroot"}},
		{name: "the anchored comment", id: anchored.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquonanchored"}},
		{name: "the suggestion", id: suggestion.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquonsuggestion", "zarquonsuggestedwords"}},
		{name: "the accepted suggestion", id: accepted.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquonacceptedbody"}},
		{name: "the pending insert", id: insert.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquoninsertbody"}},
		{name: "the comment on the inserted words", id: onInsert.ID, author: "bob", kind: refs.ItemComment,
			words: []string{"zarquonquoter"}},
		{name: "the document comment's block reply", id: documentReply.ID, author: "bob", kind: refs.ItemComment,
			words: []string{"zarquondocumentreply"}, froze: "zarquondocumentroot"},
		{name: "the document comment", id: documentRoot.ID, author: "alice", kind: refs.ItemComment,
			words: []string{"zarquondocumentroot"}},
		{name: "the ask", id: ask.ID, kind: refs.ItemAsk,
			words: []string{"zarquonaskquestion", "zarquonaskoption"}, standing: true},
	}
	names := map[string]string{}
	deletedHere := map[string]bool{}
	for _, post := range posts {
		names[post.id] = post.name
		deletedHere[post.id] = !post.standing
	}
	for _, post := range posts {
		if post.froze == "" {
			continue
		}
		froze := false
		for _, event := range apitest.StoredCommentEvents(t, database, post.id, 0) {
			froze = froze || strings.Contains(event.Raw, post.froze)
		}
		if !froze {
			t.Fatalf("no stored event of %s carries %q before the delete, so no check below could see a copy of it", post.name, post.froze)
		}
	}

	kinds := map[string]bool{}
	refreshedByInsert := false
	for _, post := range posts {
		if post.standing {
			continue
		}
		before := apitest.LastEventID(t, database)
		path := strings.Replace(routes[post.kind], "{id}", post.id, 1)
		if response := apitest.DispatchRequest(t, handler, http.MethodDelete, path, nil, post.author); response.Code != http.StatusOK {
			t.Fatalf("delete %s through DELETE %s: status=%d body=%s", post.name, routes[post.kind], response.Code, response.Body.String())
		}
		visits.AddNamed(http.MethodDelete + " " + routes[post.kind])
		appended, err := database.Pool.Query(context.Background(), `
			select type, coalesce(payload->>'id', '') from events where id > $1 order by id
		`, before)
		if err != nil {
			t.Fatalf("read the events the delete of %s appended: %v", post.name, err)
		}
		own := 0
		for appended.Next() {
			var eventType, about string
			if err := appended.Scan(&eventType, &about); err != nil {
				appended.Close()
				t.Fatalf("scan an event the delete of %s appended: %v", post.name, err)
			}
			if !deletedHere[about] {
				continue
			}
			kinds[eventType] = true
			if about == post.id {
				own++
			}
			refreshedByInsert = refreshedByInsert ||
				(post.id == insert.ID && about == onInsert.ID && eventType == "comment.anchor_refreshed")
		}
		appended.Close()
		if err := appended.Err(); err != nil {
			t.Fatalf("read the events the delete of %s appended: %v", post.name, err)
		}
		if own == 0 {
			t.Fatalf("the delete of %s appended no event about it, so no event of it is read below", post.name)
		}
	}
	if !refreshedByInsert {
		t.Fatalf("the delete of the pending insert appended no comment.anchor_refreshed of the comment on its words, so no check below reads that correction event")
	}

	carriesAnother := func(where, eventType, about, encoded string) {
		t.Helper()
		for _, other := range posts {
			if other.id == about {
				continue
			}
			for _, phrase := range other.words {
				if strings.Contains(encoded, phrase) {
					t.Errorf("%s %s of %s carries %q, words of %s: %s", where, eventType, names[about], phrase, other.name, encoded)
				}
			}
		}
	}
	rows, err := database.Pool.Query(context.Background(), `
		select type, coalesce(payload->>'id', ''), payload::text, artifact_id is not null from events
		where (issue_key = $1 or artifact_id = $2::uuid) and type = any($3::text[]) order by id
	`, issue.Key, document.ID, slices.Sorted(maps.Keys(kinds)))
	if err != nil {
		t.Fatalf("read the stored correction events: %v", err)
	}
	stored, storedOnDocument := 0, 0
	for rows.Next() {
		var eventType, about, raw string
		var onDocument bool
		if err := rows.Scan(&eventType, &about, &raw, &onDocument); err != nil {
			rows.Close()
			t.Fatalf("scan a stored correction event: %v", err)
		}
		stored++
		if onDocument {
			storedOnDocument++
		}
		carriesAnother("the stored", eventType, about, raw)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		t.Fatalf("read the stored correction events: %v", err)
	}
	if storedOnDocument == 0 {
		t.Errorf("the events table stores no correction event of the project document, so its comments' corrections go unread")
	}

	events := decodedIssueEvents(t, handler, issue.Key)
	if len(events) >= core.MaxEventPageForTest {
		t.Fatalf("the issue's events fill a whole page (%d), so the read may leave correction events out", len(events))
	}
	documentLog := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+document.ID+"/events", nil, "alice")
	if documentLog.Code != http.StatusOK {
		t.Fatalf("read the project document's events: status=%d body=%s", documentLog.Code, documentLog.Body.String())
	}
	documentEvents := apitest.DecodeBody[[]struct {
		Type    string
		Payload map[string]any
	}](t, documentLog)
	if len(documentEvents) >= core.MaxEventPageForTest {
		t.Fatalf("the project document's events fill a whole page (%d), so the read may leave correction events out", len(documentEvents))
	}
	read := 0
	for _, event := range append(events, documentEvents...) {
		if !kinds[event.Type] {
			continue
		}
		read++
		encoded, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode the event log's %s: %v", event.Type, err)
		}
		about, _ := event.Payload["id"].(string)
		carriesAnother("the event log's", event.Type, about, string(encoded))
	}
	if read != stored || stored == 0 {
		t.Errorf("the event logs read %d events of the correction kinds %v, and the events table stores %d: want the same events, at least one", read, slices.Sorted(maps.Keys(kinds)), stored)
	}
}
