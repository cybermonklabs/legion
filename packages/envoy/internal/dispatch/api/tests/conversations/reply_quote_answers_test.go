//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

const deliveryFrameKind = "comment.created, the delivery frame"

func TestEveryAnswerThatCanHoldAReplyBlockCarriesItsQuote(t *testing.T) {
	t.Parallel()
	f := newQuotedPosts(t)
	handler := f.handler
	reply := func(name string) string { return f.replies[name].id }
	get := func(path string) func(*testing.T, int) *httptest.ResponseRecorder {
		return func(t *testing.T, _ int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		}
	}
	repeat := func(name string) func(*testing.T, int) *httptest.ResponseRecorder {
		return func(t *testing.T, _ int) *httptest.ResponseRecorder {
			t.Helper()
			return f.replies[name].repeat(t)
		}
	}
	spare := func(post string) func(int) string {
		return func(pass int) string { return post + " spare " + strconv.Itoa(pass) }
	}
	always := func(names ...string) func(int) []string { return func(int) []string { return names } }
	issueComments, issueMessages := "/api/v2/issues/"+f.issue+"/comments", "/api/v2/issues/"+f.issue+"/messages"
	getPage := func(path string) func(*testing.T, int) *httptest.ResponseRecorder {
		return func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			response := get(path)(t, pass)
			apitest.DecodeThreadPage(t, response.Body.Bytes(), response.Code, path)
			return response
		}
	}
	answers := map[string]struct {
		read    func(t *testing.T, pass int) *httptest.ResponseRecorder
		carries func(pass int) []string
	}{
		"POST /api/v2/issues/{key}/comments 201":        {repeat("comment"), always("comment")},
		"POST /api/v1/artifacts/{id}/comments 201":      {repeat("document"), always("document")},
		"POST /api/v2/comments/{id}/replies 201":        {repeat("callback"), always("callback")},
		"POST /api/v2/comments/{id}/replies 200":        {repeat("callback again"), always("callback")},
		"POST /api/v2/issues/{key}/messages 201":        {repeat("message"), always("message")},
		"POST /api/v2/messages/{id}/replies 201":        {repeat("session"), always("session")},
		"POST /api/v2/messages/{id}/replies 200":        {repeat("session again"), always("session")},
		"POST /api/v2/agents/{session_id}/messages 201": {repeat("direct"), always("direct")},
		"GET /api/v2/comments/{id} 200":                 {get("/api/v2/comments/" + reply("comment")), always("comment")},
		"GET /api/v2/issues/{key}/comments 200":         {get(issueComments), always("comment", "callback")},
		"GET /api/v1/artifacts/{id}/comments 200":       {get("/api/v1/artifacts/" + f.document + "/comments"), always("document")},
		"GET /api/v2/issues/{key}/messages 200":         {get(issueMessages), always("message", "session")},
		"GET /api/v1/issues/{key}/messages/{id} 200":    {get("/api/v1/issues/" + f.issue + "/messages/" + reply("message")), always("message")},
		"GET /api/v2/messages/{id} 200":                 {get("/api/v2/messages/" + reply("direct")), always("direct")},
		"GET /api/v2/agents/{session_id}/messages 200":  {get("/api/v2/agents/" + quoteSession + "/messages"), always("direct", "copy")},
		"GET /api/v2/broadcasts/{id} 200":               {get("/api/v2/broadcasts/" + f.broadcast), always("copy")},
		"GET /api/v1/asks/{id} 200":                     {get("/api/v1/asks/" + f.posts["ask"]), always("ask")},
		"GET /api/v1/issues/{key}/asks 200":             {get("/api/v1/issues/" + f.issue + "/asks?thread=1"), always("ask")},
		"GET /api/v1/inbox 200":                         {get("/api/v1/inbox?project=TEST"), always("ask")},
		"PATCH /api/v2/comments/{id} 200": {func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/comments/"+reply("comment"),
				map[string]any{"body": fmt.Sprintf("On the second alpha, edit %d.", pass), "words_revision": nil}, "alice")
		}, always("comment")},
		"PATCH /api/v2/messages/{id} 200": {func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/messages/"+reply("message"),
				map[string]any{"body": fmt.Sprintf("On the message's second alpha, edit %d.", pass)}, "alice")
		}, always("message")},
		"PUT /api/v2/comments/{id}/state 200": {func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.PutCommentState(t, handler, reply("comment"), "resolved", []string{"alice", "bob"}[pass])
		}, always("comment")},
		"DELETE /api/v2/comments/{id} 200": {func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/comments/"+reply(spare("comment")(pass)), nil, "alice")
		}, func(pass int) []string { return []string{spare("comment")(pass)} }},
		"DELETE /api/v2/messages/{id} 200": {func(t *testing.T, pass int) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/messages/"+reply(spare("message")(pass)), nil, "alice")
		}, func(pass int) []string { return []string{spare("message")(pass)} }},

		"GET /api/v1/issues/{key}/comments commentThreadPage 200": {getPage("/api/v1/issues/" + f.issue + "/comments?order=activity"), always("comment", "callback")},
		"GET /api/v1/issues/{key}/messages messageThreadPage 200": {getPage("/api/v1/issues/" + f.issue + "/messages?order=activity"), always("message", "session")},
		"GET /api/v1/issues/{key}/asks askThreadPage 200":         {getPage("/api/v1/issues/" + f.issue + "/asks?order=activity&thread=1"), always("ask")},
	}

	plain := []string{
		"POST /api/v2/comments/{id}/replies 200", "DELETE /api/v2/comments/{id} 200",
		"PATCH /api/v2/messages/{id} 200", "DELETE /api/v2/messages/{id} 200",
	}

	issueFeed := "/api/v1/issues/" + f.issue + "/events"
	inFeed := func(kind string) func(*testing.T, string) []json.RawMessage {
		return func(t *testing.T, id string) []json.RawMessage {
			t.Helper()
			return feedPayloads(t, handler, issueFeed, kind, id)
		}
	}
	events := map[string]struct {
		payloads func(t *testing.T, id string) []json.RawMessage
		replies  []string
		again    []string
	}{
		"comment.created":  {inFeed("comment.created"), []string{"comment", "message"}, nil},
		"comment.answered": {inFeed("comment.answered"), []string{"callback", "session"}, nil},
		"comment.edited":   {inFeed("comment.edited"), []string{"comment", "message"}, []string{"comment", "message"}},
		"comment.resolved": {inFeed("comment.resolved"), []string{"comment"}, []string{"comment"}},
		deliveryFrameKind: {func(t *testing.T, id string) []json.RawMessage {
			t.Helper()
			return eventsAbout(f.listener.Frames(t), "comment.created", id)
		}, []string{"message", "direct", "copy"}, []string{"message"}},
	}
	deleted := map[string]bool{"comment": true, "document comment": true, "message": true}
	kept := apitest.Quoting(quotedWord, 1)
	before := map[string]int{}
	for pass := range 2 {
		if pass == 1 {
			apitest.DeleteThreadComment(t, handler, f.posts["comment"], "alice")
			apitest.DeleteThreadComment(t, handler, f.posts["document comment"], "alice")
			apitest.DeleteIssueMessage(t, handler, f.posts["message"], "alice")
		}
		for _, answer := range slices.Sorted(maps.Keys(answers)) {
			row := answers[answer]
			status, _ := strconv.Atoi(answer[strings.LastIndex(answer, " ")+1:])
			response := row.read(t, pass)
			if response.Code != status {
				t.Fatalf("pass %d, %s: status=%d body=%s", pass, answer, response.Code, response.Body.String())
			}
			for _, name := range row.carries(pass) {
				step := fmt.Sprintf("pass %d, %s, the %s reply", pass, answer, name)
				if pass == 1 && deleted[f.replies[name].answers] {
					want := apitest.Withheld
					if slices.Contains(plain, answer) {
						want = apitest.Unquoted
					}
					apitest.RequireQuoted(t, step, response.Body.Bytes(), reply(name), want)
					requireBlockMark(t, step, response.Body.Bytes(), reply(name), "deleted_at")
					continue
				}
				apitest.RequireQuoted(t, step, response.Body.Bytes(), reply(name), kept)
			}
		}
		if pass == 1 {
			if retried := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/messages/"+reply("message")+"/deliveries",
				map[string]any{"delivery": "steer"}, "alice"); retried.Code != http.StatusCreated {
				t.Fatalf("retry the message reply's delivery: status=%d body=%s", retried.Code, retried.Body.String())
			}
		}
		for _, kind := range slices.Sorted(maps.Keys(events)) {
			row := events[kind]
			for _, name := range row.replies {
				payloads := row.payloads(t, reply(name))
				key := kind + " " + name
				if pass == 0 {
					before[key] = len(payloads)
				}
				if len(payloads) == 0 || pass == 1 && slices.Contains(row.again, name) && len(payloads) <= before[key] {
					t.Fatalf("pass %d: the %s reply's %s: %d, want one written in this pass", pass, name, kind, len(payloads))
				}
				for index, payload := range payloads {
					step := fmt.Sprintf("pass %d: the %s reply's %s %d", pass, name, kind, index)
					if index >= before[key] && deleted[f.replies[name].answers] {
						apitest.RequireQuoted(t, step+", written after the delete", payload, reply(name), apitest.Unquoted)
						continue
					}
					apitest.RequireQuoted(t, step, payload, reply(name), kept)
				}
			}
		}
		for _, own := range []struct{ kind, name string }{
			{"comment.deleted", spare("comment")(pass)}, {"comment.deleted", spare("message")(pass)},
		} {
			payloads := feedPayloads(t, handler, issueFeed, own.kind, reply(own.name))
			if len(payloads) != 1 {
				t.Fatalf("pass %d: the %s reply's %s: %d, want its one", pass, own.name, own.kind, len(payloads))
			}
			apitest.RequireQuoted(t, fmt.Sprintf("pass %d: the %s reply's own %s", pass, own.name, own.kind), payloads[0], reply(own.name), apitest.Unquoted)
		}
	}
}

func TestARetriedDirectPostFrameCarriesNoWordOfAPostDeletedBeforeIt(t *testing.T) {
	t.Parallel()
	f := newQuotedPosts(t)
	reply := f.replies["direct"].id
	retry := func(step string) []byte {
		t.Helper()
		before := len(eventsAbout(f.listener.Frames(t), "comment.created", reply))
		if retried := apitest.DispatchRequest(t, f.handler, http.MethodPost, "/api/v1/messages/"+reply+"/deliveries",
			map[string]any{"delivery": "steer"}, "alice"); retried.Code != http.StatusCreated {
			t.Fatalf("%s: retry the direct reply's delivery: status=%d body=%s", step, retried.Code, retried.Body.String())
		}
		testserver.AwaitIntentsSettled(t, f.database, reply)
		frames := eventsAbout(f.listener.Frames(t), "comment.created", reply)
		if len(frames) <= before {
			t.Fatalf("%s: the retry sent no frame of reply %s", step, reply)
		}
		return frames[len(frames)-1]
	}
	blockText := func(step string, frame []byte) any {
		t.Helper()
		blocks := apitest.ReplyBlocksIn(t, step, frame, reply)
		if len(blocks) != 1 || blocks[0] == nil {
			t.Fatalf("%s: the frame carries the reply_blocks %v, want the one block the reply answers", step, blocks)
		}
		return blocks[0]["text"]
	}

	standing := retry("a retry while the answered post stands")
	apitest.RequireQuoted(t, "a retry while the answered post stands", standing, reply, apitest.Quoting(quotedWord, 1))
	if text := blockText("a retry while the answered post stands", standing); text != quotedTwice {
		t.Fatalf("a retry while the answered post stands: the block's text is %v, want %q", text, quotedTwice)
	}

	deleteAsAnOlderBuild(t, f.database, f.posts["direct"])
	if _, err := f.database.Pool.Exec(t.Context(), `update comment_blocks set excerpt = '' where comment_id = $1`, f.posts["direct"]); err != nil {
		t.Fatalf("clear the answered post's excerpts: %v", err)
	}
	deleted := retry("a retry after the answered post was deleted")
	apitest.RequireQuoted(t, "a retry after the answered post was deleted", deleted, reply, apitest.Unquoted)
	requireBlockMark(t, "a retry after the answered post was deleted", deleted, reply, "deleted_at")
	if text := blockText("a retry after the answered post was deleted", deleted); text != nil && text != "" {
		t.Fatalf("a retry after the answered post was deleted: the block's text is %v, want none", text)
	}
}
