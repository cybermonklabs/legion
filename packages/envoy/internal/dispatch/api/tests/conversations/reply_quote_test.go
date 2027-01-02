//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const quoteSession = "s1"

const (
	quotedWord  = "alpha"
	quotedTwice = "Ship alpha now, alpha later."
)

var farParagraph = strings.Repeat("lorem ipsum ", refs.BlockExcerptRunes/len("lorem ipsum ")+1) + "zarquonfar stands past the excerpt."

type quoteListener struct {
	mu    sync.Mutex
	sends []map[string]any
}

func newQuoteHandler(t *testing.T) (http.Handler, *store.Store, *quoteListener) {
	t.Helper()
	listener := &quoteListener{}
	record := `{"session_id":"` + quoteSession + `","title":"planner","dir":"/w/legion","machine_id":"m1","roles":[],"capabilities":["aside","btw","steer"],"last_seen":42}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+quoteSession:
			_, _ = w.Write([]byte(record))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte("[" + record + "]"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			var request map[string]any
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Errorf("decode listener send: %v", err)
			}
			listener.mu.Lock()
			listener.sends = append(listener.sends, request)
			listener.mu.Unlock()
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"` + quoteSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not found"}`))
		}
	}))
	testcleanup.Add(t, server.Close)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, server.URL, clocktest.Held())
	return handler, database, listener
}

func (l *quoteListener) Frames(t *testing.T) []apitest.ReviewEvent {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	frames := make([]apitest.ReviewEvent, 0, len(l.sends))
	for _, send := range l.sends {
		payload, _ := send["payload"].(string)
		if payload == "" {
			continue
		}
		var frame struct {
			Event apitest.ReviewEvent `json:"event"`
		}
		if err := json.Unmarshal([]byte(payload), &frame); err != nil {
			t.Fatalf("decode delivery frame %q: %v", payload, err)
		}
		frames = append(frames, frame.Event)
	}
	return frames
}

func requireBlockMark(t *testing.T, step string, body []byte, id, mark string) {
	t.Helper()
	for _, block := range apitest.ReplyBlocksIn(t, step, body, id) {
		if block == nil || block[mark] == nil {
			t.Fatalf("%s: reply %s's reply_block = %v, want the %s of the post it answers", step, id, block, mark)
		}
	}
}

type quoteRead struct {
	name string
	read func(t *testing.T, id string) []byte
}

func getRead(handler http.Handler, name, path string) quoteRead {
	return quoteRead{name, func(t *testing.T, id string) []byte {
		t.Helper()
		return apitest.GetRaw(t, handler, strings.ReplaceAll(path, "{id}", id))
	}}
}

func readThreadPageAnswer(t *testing.T, handler http.Handler, path string) []byte {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	apitest.DecodeThreadPage(t, response.Body.Bytes(), response.Code, path)
	return response.Body.Bytes()
}

func getThreadPageRead(handler http.Handler, path string) quoteRead {
	return quoteRead{"GET " + path, func(t *testing.T, _ string) []byte {
		t.Helper()
		return readThreadPageAnswer(t, handler, path)
	}}
}

func feedPayloads(t *testing.T, handler http.Handler, path, eventType, id string) []json.RawMessage {
	t.Helper()
	var events []apitest.ReviewEvent
	if err := json.Unmarshal(apitest.GetRaw(t, handler, path), &events); err != nil {
		t.Fatalf("decode the events at %s: %v", path, err)
	}
	return eventsAbout(events, eventType, id)
}

func eventsAbout(events []apitest.ReviewEvent, eventType, id string) []json.RawMessage {
	var payloads []json.RawMessage
	for _, event := range events {
		var about struct {
			ID string `json:"id"`
		}
		if event.Type == eventType && json.Unmarshal(event.Payload, &about) == nil && about.ID == id {
			payloads = append(payloads, event.Payload)
		}
	}
	return payloads
}

func eventRead(handler http.Handler, path, eventType string) quoteRead {
	return quoteRead{"its " + eventType + " in " + path, func(t *testing.T, id string) []byte {
		t.Helper()
		payloads := feedPayloads(t, handler, path, eventType, id)
		if len(payloads) == 0 {
			t.Fatalf("no %s event about %s in %s", eventType, id, path)
		}
		return payloads[0]
	}}
}

func frameRead(listener *quoteListener) quoteRead {
	return quoteRead{"its delivery frame's comment.created", func(t *testing.T, id string) []byte {
		t.Helper()
		return testwait.Until(t, "the relay's delivery frame of "+id, func() ([]byte, bool) {
			payloads := eventsAbout(listener.Frames(t), "comment.created", id)
			if len(payloads) == 0 {
				return nil, false
			}
			return payloads[0], true
		})
	}}
}

// TestADeliveryListsNoReferences: the message that brings a comment to an agent holds no list of the references that the comment
// changed, whether it names an issue that exists or one that doesn't. The comment's event in the issue's list still holds it.
func TestADeliveryListsNoReferences(t *testing.T) {
	t.Parallel()
	handler, database, listener := newQuoteHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Named by a comment", "before").Key
	for name, row := range map[string]struct {
		cited  string
		listed bool
	}{"an issue that exists": {issue, true}, "one that doesn't": {"TEST-999999", false}} {
		comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
			"body": "See " + row.cited + ".", "mentions": []map[string]any{{"target": "session:" + quoteSession}},
		})).ID
		testserver.AwaitIntentsSettled(t, database, comment)
		for place, read := range map[string]struct {
			by     quoteRead
			listed bool
		}{
			"the delivery":     {frameRead(listener), false},
			"the issue's list": {eventRead(handler, "/api/v1/issues/"+issue+"/events", "comment.created"), row.listed},
		} {
			if payload := read.by.read(t, comment); strings.Contains(string(payload), `"references_changed`) != read.listed {
				t.Errorf("a comment that names %s: %s lists its references: %t, want %t: %s", name, place, !read.listed, read.listed, payload)
			}
		}
	}
}

// R8 through each of its six routes: a reply to a block of a comment on an issue, of a comment on
// a project document, of an ask's part and of a message, each holding the word twice, quotes its
// second match, and every answer that carries the reply's block - the write's 201, the read of the
// reply, its owner's list and the reply's own event or delivery frame - carries the quote and the
// occurrence. The quote is matched against the block's plain text with its overlapping matches
// counted: `aa` at occurrence 1 in `aaa`, the bold words of a heading quoted with no `#` and no
// `**`, and a word past the 480th character of a message block, which the block's excerpt does not
// hold. A quote with one match and no occurrence stores 0, and a reply that quotes nothing carries
// neither member. An edit of the answered post that drops the word changes neither value, and the
// block's edited_at says the text changed.
func TestAReplyToABlockStoresTheWordsItQuotes(t *testing.T) {
	t.Parallel()
	handler, database, listener := newQuoteHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Replies that quote", "before").Key
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Quoted notes", "# Quoted notes\n\nalpha bravo\n").ID
	headed := "\n\n## Ship the **bold words**\n\naaa"
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
		"body": quotedTwice + headed, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	documentComment := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": quotedTwice}, "alice"))
	ask := apitest.CreatePartAsk(t, handler, issue, "Ship alpha now, or alpha later?").ID
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": quotedTwice + "\n\n" + farParagraph}, "alice").ID
	targeted := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": quotedTwice, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID
	direct := testserver.CreatedID(t, apitest.PostAgentMessage(t, handler, quoteSession, map[string]any{"body": quotedTwice, "delivery": "btw"}, "alice"))
	testserver.AwaitIntentsSettled(t, database, comment, targeted, direct)

	issueFeed := "/api/v1/issues/" + issue + "/events"
	commentReads := []quoteRead{
		getRead(handler, "GET /api/v2/comments/{id}", "/api/v2/comments/{id}"),
		getRead(handler, "GET /api/v2/issues/{key}/comments", "/api/v2/issues/"+issue+"/comments"),
		eventRead(handler, issueFeed, "comment.created"),
	}
	commentPage := getThreadPageRead(handler, "/api/v1/issues/"+issue+"/comments?order=activity")
	commentPostReads := append([]quoteRead{commentPage}, commentReads...)
	messageReads := func(list, event string) []quoteRead {
		return []quoteRead{
			getRead(handler, "GET /api/v2/messages/{id}", "/api/v2/messages/{id}"),
			getRead(handler, "GET /api/v2/issues/{key}/"+list, "/api/v2/issues/"+issue+"/"+list),
			getThreadPageRead(handler, "/api/v1/issues/"+issue+"/"+list+"?order=activity"),
			eventRead(handler, issueFeed, event),
		}
	}
	post := func(path string, input map[string]any) func(*testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPost, path, input, "alice")
		}
	}
	bearer := func(path string, input map[string]any) func(*testing.T) *httptest.ResponseRecorder {
		return func(t *testing.T) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.BearerRequest(t, handler, http.MethodPost, path, apitest.CallbackAs(quoteSession, input))
		}
	}
	issueComments, issueMessages := "/api/v2/issues/"+issue+"/comments", "/api/v2/issues/"+issue+"/messages"
	rows := []struct {
		name   string
		send   func(*testing.T) *httptest.ResponseRecorder
		want   apitest.QuotedWords
		reads  []quoteRead
		edited bool
	}{
		{
			name: "POST /api/v2/issues/{key}/comments, a reply to a comment's block",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On the second alpha.", "reply_to": comment}, "reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), reads: commentPostReads, edited: true,
		},
		{
			name: "POST /api/v2/issues/{key}/comments, a reply to an ask's part",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On the ask's second alpha.", "ask_id": ask}, "reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), reads: append([]quoteRead{
				getRead(handler, "GET /api/v1/asks/{id}", "/api/v1/asks/"+ask),
				getThreadPageRead(handler, "/api/v1/issues/"+issue+"/asks?order=activity&thread=1"),
			}, commentReads...),
		},
		{
			name: "POST /api/v1/artifacts/{id}/comments",
			send: post("/api/v1/artifacts/"+document+"/comments", apitest.WithQuote(map[string]any{"body": "On the document's second alpha.", "reply_to": documentComment}, "reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), edited: true,
			reads: []quoteRead{
				getRead(handler, "GET /api/v2/comments/{id}", "/api/v2/comments/{id}"),
				getRead(handler, "GET /api/v1/artifacts/{id}/comments", "/api/v1/artifacts/"+document+"/comments"),
				eventRead(handler, "/api/v1/artifacts/"+document+"/events", "comment.created"),
			},
		},
		{
			name: "POST /api/v2/comments/{id}/replies",
			send: bearer("/api/v2/comments/"+comment+"/replies", apitest.WithQuote(map[string]any{"body": "The session on the second alpha."}, "reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), edited: true,
			reads: []quoteRead{commentReads[0], commentReads[1], eventRead(handler, issueFeed, "comment.answered"), commentPage},
		},
		{
			name: "POST /api/v2/issues/{key}/messages",
			send: post(issueMessages, apitest.WithQuote(map[string]any{"body": "On the message's second alpha.", "in_reply_to": message}, "in_reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), reads: messageReads("comments", "comment.created"), edited: true,
		},
		{
			name: "POST /api/v2/messages/{id}/replies",
			send: bearer("/api/v2/messages/"+targeted+"/replies", apitest.WithQuote(map[string]any{"body": "The session on the second alpha."}, "in_reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1), reads: messageReads("messages", "comment.answered"), edited: true,
		},
		{
			name: "POST /api/v2/agents/{session_id}/messages",
			send: post("/api/v2/agents/"+quoteSession+"/messages", apitest.WithQuote(map[string]any{"body": "On the direct second alpha.", "delivery": "btw", "in_reply_to": direct}, "in_reply_to_block", "b1", quotedWord, 1)),
			want: apitest.Quoting(quotedWord, 1),
			reads: []quoteRead{
				getRead(handler, "GET /api/v2/messages/{id}", "/api/v2/messages/{id}"),
				getRead(handler, "GET /api/v2/agents/{session_id}/messages", "/api/v2/agents/"+quoteSession+"/messages"),
				frameRead(listener),
			},
		},
		{
			name: "the first of two matches, occurrence 0",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On the first alpha.", "reply_to": comment}, "reply_to_block", "b1", quotedWord, 0)),
			want: apitest.Quoting(quotedWord, 0), reads: commentReads, edited: true,
		},
		{
			name: "a quote the block holds once, with no occurrence",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On now.", "reply_to": comment}, "reply_to_block", "b1", "now", -1)),
			want: apitest.Quoting("now", 0), reads: commentReads, edited: true,
		},
		{
			name: "aa at occurrence 1 of aaa, the overlapping match",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On the second aa.", "reply_to": comment}, "reply_to_block", "b3", "aa", 1)),
			want: apitest.Quoting("aa", 1), reads: commentReads, edited: true,
		},
		{
			name: "a heading's bold words quoted as plain text",
			send: post(issueComments, apitest.WithQuote(map[string]any{"body": "On the bold words.", "reply_to": comment}, "reply_to_block", "b2", "Ship the bold words", -1)),
			want: apitest.Quoting("Ship the bold words", 0), reads: commentReads, edited: true,
		},
		{
			name: "a quote past the 480th character of a message block",
			send: post(issueMessages, apitest.WithQuote(map[string]any{"body": "On the far word.", "in_reply_to": message}, "in_reply_to_block", "b2", "zarquonfar", -1)),
			want: apitest.Quoting("zarquonfar", 0), reads: messageReads("comments", "comment.created"), edited: true,
		},
		{
			name: "a reply naming a block and quoting none of it",
			send: post(issueComments, map[string]any{"body": "On the block.", "reply_to": comment, "reply_to_block": "b1"}),
			want: apitest.Unquoted, reads: commentReads, edited: true,
		},
	}
	ids := make([]string, len(rows))
	for index, row := range rows {
		written := row.send(t)
		ids[index] = testserver.CreatedID(t, written)
		apitest.RequireQuoted(t, row.name+": the write's 201", written.Body.Bytes(), ids[index], row.want)
		for _, read := range row.reads {
			apitest.RequireQuoted(t, row.name+": "+read.name, read.read(t, ids[index]), ids[index], row.want)
		}
	}

	apitest.EditThreadComment(t, handler, comment, "Ship it now, later."+headed, "alice")
	apitest.EditThreadComment(t, handler, documentComment, "Ship it now, later.", "alice")
	apitest.EditIssueMessage(t, handler, message, "Ship it now, later.\n\n"+farParagraph, "alice")
	apitest.EditIssueMessage(t, handler, targeted, "Ship it now, later.", "alice")
	for index, row := range rows {
		for _, read := range row.reads {
			step := row.name + ": " + read.name + " after the edit of the post it answers"
			body := read.read(t, ids[index])
			apitest.RequireQuoted(t, step, body, ids[index], row.want)
			if row.edited && !strings.HasPrefix(read.name, "its ") {
				requireBlockMark(t, step, body, ids[index], "edited_at")
			}
		}
	}
}

// R8's refusals, through each of its six routes: occurrence without quote, quote without the
// block field, an empty quote and an occurrence below 0 are each refused 400 with the code the
// route gives a bad block field, its message naming the field; a quote the block does not hold and
// an occurrence past its last match are 404 TARGET_NOT_FOUND; a word the block holds twice, with
// no occurrence, is 409 TARGET_AMBIGUOUS, which names the count and asks for an occurrence. No
// refused write stores a reply. The control: each route then takes the quote it was refused once
// it names the occurrence. Each route's /api/v2 successor answers the same.
func TestAReplyQuoteIsRefusedWhereTheBlockDoesNotHoldIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newQuoteHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Quotes refused", "before").Key
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Refused notes", "# Refused notes\n\nalpha bravo\n").ID
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
		"body": quotedTwice, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	documentComment := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments",
		map[string]any{"body": quotedTwice}, "alice"))
	message := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": quotedTwice}, "alice").ID
	targeted := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": quotedTwice, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID
	direct := testserver.CreatedID(t, apitest.PostAgentMessage(t, handler, quoteSession, map[string]any{"body": quotedTwice, "delivery": "btw"}, "alice"))
	commentV2 := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
		"body": quotedTwice, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	targetedV2 := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": quotedTwice, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID

	routes := []struct {
		route, code, field string
		send               func(t *testing.T, input map[string]any) *httptest.ResponseRecorder
	}{
		{"POST /api/v1/issues/{key}/comments", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["reply_to"] = comment
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", input, "alice")
		}},
		{"POST /api/v1/artifacts/{id}/comments", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["reply_to"] = documentComment
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", input, "alice")
		}},
		{"POST /api/v1/comments/{id}/reply", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment+"/reply", apitest.CallbackAs(quoteSession, input))
		}},
		{"POST /api/v1/issues/{key}/messages", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["in_reply_to"] = message
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", input, "alice")
		}},
		{"POST /api/v1/messages/{id}/reply", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+targeted+"/reply", apitest.CallbackAs(quoteSession, input))
		}},
		{"POST /api/v1/agents/{session_id}/messages", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["in_reply_to"], input["delivery"] = direct, "btw"
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/"+quoteSession+"/messages", input, "alice")
		}},
		{"POST /api/v2/issues/{key}/comments", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["reply_to"] = comment
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/comments", input, "alice")
		}},
		{"POST /api/v2/artifacts/{id}/comments", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["reply_to"] = documentComment
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+document+"/comments", input, "alice")
		}},
		{"POST /api/v2/comments/{id}/replies", "INVALID_COMMENT", "reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/comments/"+commentV2+"/replies", apitest.CallbackAs(quoteSession, input))
		}},
		{"POST /api/v2/issues/{key}/messages", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["in_reply_to"] = message
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+issue+"/messages", input, "alice")
		}},
		{"POST /api/v2/messages/{id}/replies", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			return apitest.BearerRequest(t, handler, http.MethodPost, "/api/v2/messages/"+targetedV2+"/replies", apitest.CallbackAs(quoteSession, input))
		}},
		{"POST /api/v2/agents/{session_id}/messages", "INVALID_MESSAGE", "in_reply_to_block", func(t *testing.T, input map[string]any) *httptest.ResponseRecorder {
			input["in_reply_to"], input["delivery"] = direct, "btw"
			return apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/agents/"+quoteSession+"/messages", input, "alice")
		}},
	}
	refusals := []struct {
		name        string
		fields      func(field string) map[string]any
		status      int
		code, opens string
	}{
		{"occurrence without quote", func(field string) map[string]any { return map[string]any{field: "b1", "occurrence": 1} },
			http.StatusBadRequest, "", "occurrence"},
		{"quote without the block field", func(string) map[string]any { return map[string]any{"quote": quotedWord} },
			http.StatusBadRequest, "", "quote requires {field},"},
		{"an empty quote", func(field string) map[string]any { return map[string]any{field: "b1", "quote": ""} },
			http.StatusBadRequest, "", "quote"},
		{"occurrence -1", func(field string) map[string]any {
			return map[string]any{field: "b1", "quote": quotedWord, "occurrence": -1}
		},
			http.StatusBadRequest, "", "occurrence"},
		{"a quote the block does not hold", func(field string) map[string]any {
			return apitest.WithQuote(map[string]any{}, field, "b1", "zarquonabsent", -1)
		},
			http.StatusNotFound, "TARGET_NOT_FOUND", ""},
		{"occurrence 2 of a word the block holds twice", func(field string) map[string]any {
			return apitest.WithQuote(map[string]any{}, field, "b1", quotedWord, 2)
		},
			http.StatusNotFound, "TARGET_NOT_FOUND", ""},
		{"a word the block holds twice, with no occurrence", func(field string) map[string]any {
			return apitest.WithQuote(map[string]any{}, field, "b1", quotedWord, -1)
		},
			http.StatusConflict, "TARGET_AMBIGUOUS", ""},
	}
	for routeIndex, route := range routes {
		t.Run(route.route, func(t *testing.T) {
			for refusalIndex, refusal := range refusals {
				body := fmt.Sprintf("zarquonrefused%d%d answers it.", routeIndex, refusalIndex)
				input := refusal.fields(route.field)
				input["body"] = body
				response := route.send(t, input)
				code := refusal.code
				if code == "" {
					code = route.code
				}
				var answer struct {
					Code       string          `json:"code"`
					Error      string          `json:"error"`
					Candidates json.RawMessage `json:"candidates"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != refusal.status || answer.Code != code {
					t.Fatalf("%s: status=%d body=%s, want %d %s", refusal.name, response.Code, response.Body.String(), refusal.status, code)
				}
				if opens := strings.ReplaceAll(refusal.opens, "{field}", route.field); opens != "" && !strings.HasPrefix(answer.Error, opens+" ") {
					t.Fatalf("%s: the refusal says %q, want it to open with %q", refusal.name, answer.Error, opens)
				}
				if code == "TARGET_AMBIGUOUS" && (!strings.Contains(answer.Error, "matches 2 places") || !strings.Contains(answer.Error, "occurrence") || answer.Candidates != nil) {
					t.Fatalf("%s: the refusal is %s, want it to name the 2 matches and ask for an occurrence, with no candidates",
						refusal.name, response.Body.String())
				}
				var stored int
				if err := database.Pool.QueryRow(context.Background(), `
					select (select count(*) from comments where body = $1) + (select count(*) from messages where body = $1)
				`, body).Scan(&stored); err != nil || stored != 0 {
					t.Fatalf("%s: %d replies stored (%v), want none", refusal.name, stored, err)
				}
			}
			taken := route.send(t, apitest.WithQuote(map[string]any{"body": "The control takes it."}, route.field, "b1", quotedWord, 1))
			apitest.RequireQuoted(t, "the control", taken.Body.Bytes(), testserver.CreatedID(t, taken), apitest.Quoting(quotedWord, 1))
		})
	}
}

type quotedPosts struct {
	handler   http.Handler
	database  *store.Store
	listener  *quoteListener
	issue     string
	document  string
	broadcast string
	posts     map[string]string
	replies   map[string]quotedReply
}

type quotedReply struct {
	id      string
	answers string
	repeat  func(t *testing.T) *httptest.ResponseRecorder
}

func newQuotedPosts(t *testing.T) *quotedPosts {
	t.Helper()
	handler, database, listener := newQuoteHandler(t)
	f := &quotedPosts{handler: handler, database: database, listener: listener, posts: map[string]string{}, replies: map[string]quotedReply{}}
	f.issue = apitest.CreateInteractionIssue(t, handler, "TEST", "Replies that quote", "before").Key
	f.document = testserver.CreateProjectDocument(t, handler, "TEST", "Quoted notes", "# Quoted notes\n\nalpha bravo\n").ID
	f.posts["comment"] = apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, f.issue, map[string]any{
		"body": quotedTwice, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	f.posts["document comment"] = testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.document+"/comments",
		map[string]any{"body": quotedTwice}, "alice"))
	f.posts["ask"] = apitest.CreatePartAsk(t, handler, f.issue, "Ship alpha now, or alpha later?").ID
	f.posts["message"] = apitest.CreateIssueMessage(t, handler, f.issue, map[string]any{
		"body": quotedTwice, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID
	f.posts["direct"] = testserver.CreatedID(t, apitest.PostAgentMessage(t, handler, quoteSession, map[string]any{"body": quotedTwice, "delivery": "btw"}, "alice"))
	sent := apitest.PostBroadcast(t, handler, map[string]any{"body": quotedTwice, "delivery": "btw", "session_ids": []string{quoteSession}}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("the broadcast: status=%d body=%s", sent.Code, sent.Body.String())
	}
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, sent)
	if len(broadcast.Recipients) != 1 {
		t.Fatalf("the broadcast's recipients = %#v, want %s's copy", broadcast.Recipients, quoteSession)
	}
	f.broadcast, f.posts["copy"] = broadcast.ID, broadcast.Recipients[0].Message.ID
	testserver.AwaitIntentsSettled(t, database, f.posts["comment"], f.posts["message"], f.posts["direct"], f.posts["copy"])

	person := func(path string, input map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.KeyedRequest(t, handler, http.MethodPost, path, input, "alice", key)
		}
	}
	session := func(path string, input map[string]any) func(*testing.T, string) *httptest.ResponseRecorder {
		return func(t *testing.T, key string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.KeyedSessionRequest(t, handler, http.MethodPost, path, apitest.CallbackAs(quoteSession, input), key)
		}
	}
	issueComments, issueMessages := "/api/v2/issues/"+f.issue+"/comments", "/api/v2/issues/"+f.issue+"/messages"
	agentMessages := "/api/v2/agents/" + quoteSession + "/messages"
	onComment := func(body string) map[string]any {
		return apitest.WithQuote(map[string]any{"body": body, "reply_to": f.posts["comment"]}, "reply_to_block", "b1", quotedWord, 1)
	}
	onMessage := func(body string) map[string]any {
		return apitest.WithQuote(map[string]any{"body": body, "in_reply_to": f.posts["message"]}, "in_reply_to_block", "b1", quotedWord, 1)
	}
	callback := apitest.WithQuote(map[string]any{"body": "The session on the second alpha."}, "reply_to_block", "b1", quotedWord, 1)
	answer := apitest.WithQuote(map[string]any{"body": "The session on the message's second alpha."}, "in_reply_to_block", "b1", quotedWord, 1)
	for _, reply := range []struct {
		name, answers string
		status        int
		send          func(*testing.T, string) *httptest.ResponseRecorder
	}{
		{"comment", "comment", http.StatusCreated, person(issueComments, onComment("On the second alpha."))},
		{"comment spare 0", "comment", http.StatusCreated, person(issueComments, onComment("A spare on the second alpha."))},
		{"comment spare 1", "comment", http.StatusCreated, person(issueComments, onComment("Another spare on the second alpha."))},
		{"ask", "ask", http.StatusCreated, person(issueComments, apitest.WithQuote(map[string]any{
			"body": "On the ask's second alpha.", "ask_id": f.posts["ask"],
		}, "reply_to_block", "b1", quotedWord, 1))},
		{"document", "document comment", http.StatusCreated, person("/api/v1/artifacts/"+f.document+"/comments", apitest.WithQuote(map[string]any{
			"body": "On the document's second alpha.", "reply_to": f.posts["document comment"],
		}, "reply_to_block", "b1", quotedWord, 1))},
		{"callback", "comment", http.StatusCreated, session("/api/v2/comments/"+f.posts["comment"]+"/replies", callback)},
		{"callback again", "comment", http.StatusOK, session("/api/v2/comments/"+f.posts["comment"]+"/replies", callback)},
		{"message", "message", http.StatusCreated, person(issueMessages, onMessage("On the message's second alpha."))},
		{"message spare 0", "message", http.StatusCreated, person(issueMessages, onMessage("A spare on the message's second alpha."))},
		{"message spare 1", "message", http.StatusCreated, person(issueMessages, onMessage("Another spare on the message's second alpha."))},
		{"session", "message", http.StatusCreated, session("/api/v2/messages/"+f.posts["message"]+"/replies", answer)},
		{"session again", "message", http.StatusOK, session("/api/v2/messages/"+f.posts["message"]+"/replies", answer)},
		{"direct", "direct", http.StatusCreated, person(agentMessages, apitest.WithQuote(map[string]any{
			"body": "On the direct second alpha.", "delivery": "btw", "in_reply_to": f.posts["direct"],
		}, "in_reply_to_block", "b1", quotedWord, 1))},
		{"copy", "copy", http.StatusCreated, person(agentMessages, apitest.WithQuote(map[string]any{
			"body": "On the broadcast's second alpha.", "delivery": "btw", "in_reply_to": f.posts["copy"],
		}, "in_reply_to_block", "b1", quotedWord, 1))},
	} {
		key := "quoted-" + strings.ReplaceAll(reply.name, " ", "-")
		first := reply.send(t, key)
		if first.Code != reply.status {
			t.Fatalf("the %s reply: status=%d body=%s, want %d", reply.name, first.Code, first.Body.String(), reply.status)
		}
		send := reply.send
		f.replies[reply.name] = quotedReply{
			id: apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, first).ID,
			answers: reply.answers,
			repeat: func(t *testing.T) *httptest.ResponseRecorder {
				t.Helper()
				again := send(t, key)
				if again.Code != reply.status || !apitest.Replayed(again) {
					t.Fatalf("the repeat of the %s reply: status=%d body=%s, want its %d, replayed", reply.name, again.Code, again.Body.String(), reply.status)
				}
				return again
			},
		}
	}
	return f
}

func deleteAsAnOlderBuild(t *testing.T, database *store.Store, id string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(),
		`update comments set body = '', suggestion = null, deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}'::jsonb where id = $1`, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("mark comment %s deleted: %d rows (%v), want 1", id, tag.RowsAffected(), err)
	}
}

// R8 once the answered post is deleted: every answer that carries a reply's reply_block leaves
// out quote and occurrence, and its deleted_at is set. It says so with quote_withheld, but where the
// route declares the plain stored post, as the comment reply for an attempt already answered does.
// The comment and the issue message are deleted through their routes; a direct message and a
// broadcast's copy belong to no issue, which no route deletes (NOT_AN_ISSUE_MESSAGE), so each is
// marked deleted with the store's statement, as the project document's comment is, as an older
// build deletes it. The reads are the reply's own, its owner's lists, the broadcast, the agent's
// conversations, and the answer of each write, delivery and reply route, read by a repeat of the
// write's key. The store still holds both values. The events written before the delete keep them, as they keep the block's text; an edit
// of a reply written after the delete writes an event with neither; and the delete event of a
// reply to a post that stands carries neither either, as it carries no text. No event carries
// quote_withheld, which contracts' strict WrittenReplyBlockSchema does not hold.
func TestADeletedPostLeavesNoQuoteOfItsWords(t *testing.T) {
	t.Parallel()
	f := newQuotedPosts(t)
	handler := f.handler
	reply := func(name string) string { return f.replies[name].id }
	standing := apitest.CreateThreadComment(t, handler, f.issue, map[string]any{"body": quotedTwice}, "alice").ID
	standingReply := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/comments",
		apitest.WithQuote(map[string]any{"body": "On the standing alpha.", "reply_to": standing}, "reply_to_block", "b1", quotedWord, 1), "alice"))
	standingMessage := apitest.CreateIssueMessage(t, handler, f.issue, map[string]any{"body": quotedTwice}, "alice").ID
	standingMessageReply := testserver.CreatedID(t, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/issues/"+f.issue+"/messages",
		apitest.WithQuote(map[string]any{"body": "On the standing message's alpha.", "in_reply_to": standingMessage}, "in_reply_to_block", "b1", quotedWord, 1), "alice"))
	apitest.EditThreadComment(t, handler, reply("comment"), "On the second alpha, first edited.", "alice")
	apitest.EditIssueMessage(t, handler, reply("message"), "On the message's second alpha, first edited.", "alice")
	apitest.RequireQuoted(t, "GET the comment's reply before the delete", apitest.GetRaw(t, handler, "/api/v2/comments/"+reply("comment")),
		reply("comment"), apitest.Quoting(quotedWord, 1))

	apitest.DeleteThreadComment(t, handler, f.posts["comment"], "alice")
	apitest.DeleteIssueMessage(t, handler, f.posts["message"], "alice")
	for _, issueless := range []string{"direct", "copy"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+f.posts[issueless], nil, "alice")
		if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"NOT_AN_ISSUE_MESSAGE"`) {
			t.Fatalf("delete the %s message: status=%d body=%s, want 409 NOT_AN_ISSUE_MESSAGE", issueless, refused.Code, refused.Body.String())
		}
		deleteAsAnOlderBuild(t, f.database, f.posts[issueless])
	}
	deleteAsAnOlderBuild(t, f.database, f.posts["document comment"])

	get := func(path string) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			t.Helper()
			return apitest.GetRaw(t, handler, path)
		}
	}
	repeat := func(name string) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			t.Helper()
			return f.replies[name].repeat(t).Body.Bytes()
		}
	}
	issueComments, issueMessages := "/api/v2/issues/"+f.issue+"/comments", "/api/v2/issues/"+f.issue+"/messages"
	agentMessages, broadcast := "/api/v2/agents/"+quoteSession+"/messages", "/api/v2/broadcasts/"+f.broadcast
	getPage := func(collection string) func(*testing.T) []byte {
		return func(t *testing.T) []byte {
			t.Helper()
			return readThreadPageAnswer(t, handler, "/api/v1/issues/"+f.issue+"/"+collection+"?order=activity")
		}
	}
	reads := []struct {
		name, reply string
		read        func(*testing.T) []byte
	}{
		{"GET /api/v2/comments/{id}", "comment", get("/api/v2/comments/" + reply("comment"))},
		{"GET /api/v2/issues/{key}/comments", "comment", get(issueComments)},
		{"the repeat of POST /api/v2/issues/{key}/comments", "comment", repeat("comment")},
		{"GET /api/v2/comments/{id}", "callback", get("/api/v2/comments/" + reply("callback"))},
		{"GET /api/v2/issues/{key}/comments", "callback", get(issueComments)},
		{"the repeat of POST /api/v2/comments/{id}/replies", "callback", repeat("callback")},
		{"GET /api/v2/comments/{id}", "document", get("/api/v2/comments/" + reply("document"))},
		{"GET /api/v1/artifacts/{id}/comments", "document", get("/api/v1/artifacts/" + f.document + "/comments")},
		{"the repeat of POST /api/v1/artifacts/{id}/comments", "document", repeat("document")},
		{"GET /api/v1/issues/{key}/messages/{id}", "message", get("/api/v1/issues/" + f.issue + "/messages/" + reply("message"))},
		{"GET /api/v2/issues/{key}/messages", "message", get(issueMessages)},
		{"GET /api/v2/messages/{id}", "message", get("/api/v2/messages/" + reply("message"))},
		{"the repeat of POST /api/v2/issues/{key}/messages", "message", repeat("message")},
		{"GET /api/v1/issues/{key}/messages/{id}", "session", get("/api/v1/issues/" + f.issue + "/messages/" + reply("session"))},
		{"GET /api/v2/issues/{key}/messages", "session", get(issueMessages)},
		{"the repeat of POST /api/v2/messages/{id}/replies", "session", repeat("session")},
		{"the repeat of POST /api/v2/messages/{id}/replies for an attempt already answered", "session", repeat("session again")},
		{"GET /api/v2/messages/{id}", "direct", get("/api/v2/messages/" + reply("direct"))},
		{"GET /api/v2/agents/{session_id}/messages", "direct", get(agentMessages)},
		{"the repeat of POST /api/v2/agents/{session_id}/messages", "direct", repeat("direct")},
		{"GET /api/v2/broadcasts/{id}", "copy", get(broadcast)},
		{"GET /api/v2/agents/{session_id}/messages", "copy", get(agentMessages)},
		{"GET /api/v2/messages/{id}", "copy", get("/api/v2/messages/" + reply("copy"))},
		{"the comment thread page", "comment", getPage("comments")},
		{"the comment thread page", "callback", getPage("comments")},
		{"the message thread page", "message", getPage("messages")},
		{"the message thread page", "session", getPage("messages")},
	}
	for _, row := range reads {
		step := row.name + ", the " + row.reply + " reply"
		body := row.read(t)
		apitest.RequireQuoted(t, step, body, reply(row.reply), apitest.Withheld)
		requireBlockMark(t, step, body, reply(row.reply), "deleted_at")
	}
	answered := repeat("callback again")(t)
	apitest.RequireQuoted(t, "the repeat of POST /api/v1/comments/{id}/reply for an attempt already answered", answered, reply("callback"), apitest.Unquoted)
	requireBlockMark(t, "the repeat of POST /api/v1/comments/{id}/reply for an attempt already answered", answered, reply("callback"), "deleted_at")
	apitest.RequireQuoted(t, "GET /api/v1/asks/{id}, the ask's reply", apitest.GetRaw(t, handler, "/api/v1/asks/"+f.posts["ask"]),
		reply("ask"), apitest.Quoting(quotedWord, 1))
	askPage := "/api/v1/issues/" + f.issue + "/asks?order=activity&thread=1"
	apitest.RequireQuoted(t, "the ask thread page", readThreadPageAnswer(t, handler, askPage), reply("ask"), apitest.Quoting(quotedWord, 1))

	for name, stored := range f.replies {
		var quote *string
		var occurrence *int
		if err := f.database.Pool.QueryRow(context.Background(),
			`select replies_to_quote, replies_to_occurrence from comments where id = $1`, stored.id,
		).Scan(&quote, &occurrence); err != nil || quote == nil || *quote != quotedWord || occurrence == nil || *occurrence != 1 {
			t.Fatalf("the %s reply's stored quote = %v at %v (%v), want %q at 1", name, quote, occurrence, err, quotedWord)
		}
	}

	apitest.EditThreadComment(t, handler, reply("comment"), "On the second alpha, edited after the delete.", "alice")
	apitest.EditIssueMessage(t, handler, reply("message"), "On the message's second alpha, edited after the delete.", "alice")
	apitest.EditThreadComment(t, handler, reply("document"), "On the document's second alpha, edited after the delete.", "alice")
	issueFeed, documentFeed := "/api/v1/issues/"+f.issue+"/events", "/api/v1/artifacts/"+f.document+"/events"
	kept := apitest.Quoting(quotedWord, 1)
	for _, row := range []struct {
		name, feed, eventType, reply string
		want                         []apitest.QuotedWords
	}{
		{"the creation, written before the delete", issueFeed, "comment.created", "comment", []apitest.QuotedWords{kept}},
		{"an edit before the delete and one after it", issueFeed, "comment.edited", "comment", []apitest.QuotedWords{kept, apitest.Unquoted}},
		{"the callback's creation", issueFeed, "comment.answered", "callback", []apitest.QuotedWords{kept}},
		{"the creation, written before the delete", issueFeed, "comment.created", "message", []apitest.QuotedWords{kept}},
		{"an edit before the delete and one after it", issueFeed, "comment.edited", "message", []apitest.QuotedWords{kept, apitest.Unquoted}},
		{"the session's reply, written before the delete", issueFeed, "comment.answered", "session", []apitest.QuotedWords{kept}},
		{"the creation, written before an older build's delete", documentFeed, "comment.created", "document", []apitest.QuotedWords{kept}},
		{"an edit after an older build's delete", documentFeed, "comment.edited", "document", []apitest.QuotedWords{apitest.Unquoted}},
	} {
		payloads := feedPayloads(t, handler, row.feed, row.eventType, reply(row.reply))
		if len(payloads) != len(row.want) {
			t.Fatalf("the %s reply's %s events: %d, want %d", row.reply, row.eventType, len(payloads), len(row.want))
		}
		for index, payload := range payloads {
			apitest.RequireQuoted(t, fmt.Sprintf("the %s reply's %s %d, %s", row.reply, row.eventType, index, row.name), payload, reply(row.reply), row.want[index])
		}
	}

	apitest.DeleteThreadComment(t, handler, standingReply, "alice")
	apitest.DeleteIssueMessage(t, handler, standingMessageReply, "alice")
	for _, own := range []struct{ created, deleted, id string }{
		{"comment.created", "comment.deleted", standingReply},
		{"comment.created", "comment.deleted", standingMessageReply},
	} {
		created := feedPayloads(t, handler, issueFeed, own.created, own.id)
		if len(created) != 1 {
			t.Fatalf("the %s events of the standing post's reply: %d, want 1", own.created, len(created))
		}
		apitest.RequireQuoted(t, "the control: the reply's "+own.created, created[0], own.id, kept)
		deleted := feedPayloads(t, handler, issueFeed, own.deleted, own.id)
		if len(deleted) != 1 {
			t.Fatalf("the %s events of the standing post's reply: %d, want 1", own.deleted, len(deleted))
		}
		apitest.RequireQuoted(t, "the reply's own "+own.deleted, deleted[0], own.id, apitest.Unquoted)
	}
}

func TestABlockThatNamesAHiddenIssueTakesNoQuote(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of the change", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible issue of the change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Other issue of the change", nil)
	const owner, colleague = apitest.BrokerTestPerson, "bob"
	body := "Dispatch reopened " + visible + ", because " + hidden + " is still open after a re-read.\n\n- " +
		visible + " moved from `todo` to `done` (`include_children`)"
	generated := testserver.StoreLegacyStatusComment(t, rig, parent, body)
	listed := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch reopened "+visible+", because its child is still open after a re-read.\n\n- "+
		hidden+" moved from `todo` to `done` (`include_children`)")
	as := func(login, method, path string, input any) *httptest.ResponseRecorder {
		return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, method, path, input, "", ""), login))
	}
	comments := "/api/v2/issues/" + parent + "/comments"
	copied := testserver.CreatedID(t, as(colleague, http.MethodPost, comments, map[string]any{"body": body}))
	blocks := map[string][]string{}
	for _, id := range []string{generated, listed, copied} {
		read := as(owner, http.MethodGet, "/api/v2/comments/"+id+"/body", nil)
		apitest.RequireTaken(t, "read the comment's blocks", read, http.StatusOK)
		for _, block := range apitest.DecodeBody[conversations.CommentBodyV2ForTest](t, read).Blocks {
			blocks[id] = append(blocks[id], block.ID)
		}
		if len(blocks[id]) != 2 {
			t.Fatalf("the comment has the blocks %v, want its summary and its list", blocks[id])
		}
	}
	rig.MakePrivate(t)
	const summary, list = 0, 1
	reply := func(login, comment string, block int, quote string) *httptest.ResponseRecorder {
		return as(login, http.MethodPost, comments,
			apitest.WithQuote(map[string]any{"body": "On these words.", "reply_to": comment}, "reply_to_block", blocks[comment][block], quote, -1))
	}

	for _, naming := range []struct {
		comment string
		block   int
		words   string
	}{
		{generated, summary, "Dispatch reopened " + visible},
		{listed, list, "done"},
	} {
		var refused string
		for _, quote := range []string{hidden, apitest.PrivateTestProject + "-77", "an issue", naming.words} {
			response := reply(colleague, naming.comment, naming.block, quote)
			refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_COMMENT" || !strings.Contains(refusal.Error, "names an issue you may not see") {
				t.Errorf("a quote of %q in block %d: %d %s, want the refusal of a block that names a hidden issue", quote, naming.block, response.Code, response.Body)
			}
			if refused == "" {
				refused = response.Body.String()
			}
			if got := response.Body.String(); got != refused {
				t.Errorf("a quote of %q in block %d answers %s, want the answer to the hidden key: %s", quote, naming.block, got, refused)
			}
		}
	}

	for _, taken := range []struct {
		login, comment string
		block          int
		quote          string
	}{
		{colleague, generated, list, "done"},
		{colleague, copied, summary, hidden},
		{owner, generated, summary, hidden},
		{colleague, listed, summary, visible},
		{owner, listed, list, hidden},
	} {
		response := reply(taken.login, taken.comment, taken.block, taken.quote)
		step := fmt.Sprintf("%s's quote of %q", taken.login, taken.quote)
		apitest.RequireTaken(t, step, response, http.StatusCreated)
		id := testserver.CreatedID(t, response)
		read := as(owner, http.MethodGet, "/api/v2/comments/"+id, nil)
		apitest.RequireTaken(t, step+" read by a reader of both projects", read, http.StatusOK)
		apitest.RequireQuoted(t, step, read.Body.Bytes(), id, apitest.Quoting(taken.quote, 0))
	}
}
