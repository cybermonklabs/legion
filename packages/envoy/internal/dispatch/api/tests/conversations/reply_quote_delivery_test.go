//go:build testhooks

package conversations_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

// If this test fails because it is brittle, delete it.
func TestADeliveryReplysQuoteRefusalComesWhereItsBlockRefusalComes(t *testing.T) {
	t.Parallel()
	handler, _, _ := newQuoteHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Quote refusals in their place", "before").Key
	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
		"body": quotedTwice, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	targeted := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": quotedTwice, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID

	for _, route := range []struct {
		name, path, field, code string
		refused                 map[string]map[string]any
	}{
		{"POST /api/v2/comments/{id}/replies", "/api/v2/comments/" + comment + "/replies", "reply_to_block", "INVALID_COMMENT", map[string]map[string]any{
			"an attempt no delivery has":            {"attempt": 7},
			"an attempt sent to another session":    {"actor": map[string]any{"kind": "session", "id": "s2"}},
			"a target the comment does not mention": {"target": "session:s9"},
		}},
		{"POST /api/v2/messages/{id}/replies", "/api/v2/messages/" + targeted + "/replies", "in_reply_to_block", "INVALID_MESSAGE", map[string]map[string]any{
			"an attempt no delivery has":         {"attempt": 7},
			"an attempt sent to another session": {"actor": map[string]any{"kind": "session", "id": "s2"}},
		}},
	} {
		t.Run(route.name, func(t *testing.T) {
			send := func(attempt, named map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				input := apitest.CallbackAs(quoteSession, map[string]any{"body": "On the second alpha."})
				maps.Copy(input, attempt)
				maps.Copy(input, named)
				return apitest.BearerRequest(t, handler, http.MethodPost, route.path, input)
			}
			badBlock := map[string]any{route.field: "b9"}
			badQuotes := map[string]struct {
				fields map[string]any
				status int
				code   string
			}{
				"a quote the block does not hold": {apitest.WithQuote(map[string]any{}, route.field, "b1", "zarquonabsent", -1),
					http.StatusNotFound, "TARGET_NOT_FOUND"},
				"an occurrence past the last match": {apitest.WithQuote(map[string]any{}, route.field, "b1", quotedWord, 2),
					http.StatusNotFound, "TARGET_NOT_FOUND"},
				"a word held twice, with no occurrence": {apitest.WithQuote(map[string]any{}, route.field, "b1", quotedWord, -1),
					http.StatusConflict, "TARGET_AMBIGUOUS"},
			}
			requireSameAnswer := func(step string, attempt map[string]any) {
				t.Helper()
				block := send(attempt, badBlock)
				for name, quote := range badQuotes {
					quoted := send(attempt, quote.fields)
					if quoted.Code != block.Code || quoted.Body.String() != block.Body.String() {
						t.Fatalf("%s, %s: status=%d body=%s, want what a bad block answers: status=%d body=%s",
							step, name, quoted.Code, quoted.Body.String(), block.Code, block.Body.String())
					}
				}
			}
			for name, attempt := range route.refused {
				requireSameAnswer(name, attempt)
			}

			apitest.RequireRefusal(t, "the control, a bad block on an attempt the route takes", send(nil, badBlock), route.code, route.field+" b9")
			for name, quote := range badQuotes {
				refused := send(nil, quote.fields)
				if refused.Code != quote.status || !strings.Contains(refused.Body.String(), `"code":"`+quote.code+`"`) {
					t.Fatalf("the control, %s on an attempt the route takes: status=%d body=%s, want the quote's own refusal, %d %s",
						name, refused.Code, refused.Body.String(), quote.status, quote.code)
				}
			}

			testserver.CreatedID(t, send(nil, nil))
			requireSameAnswer("an attempt already answered", nil)
		})
	}
}

func TestAReplyQuoteOnAnItemThatOwesItsIndexIsCheckedOnItsWholeText(t *testing.T) {
	t.Parallel()
	handler, database, _ := newQuoteHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Quotes of owed posts", "before").Key
	older := func(table string) string {
		t.Helper()
		var id string
		if err := database.Pool.QueryRow(context.Background(), `
			insert into `+table+` (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', $2) returning id::text
		`, issue, farParagraph).Scan(&id); err != nil {
			t.Fatalf("insert into %s as an older build: %v", table, err)
		}
		return id
	}
	olderComment, olderMessage := older("comments"), older("messages")
	mentioned := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue, map[string]any{
		"body": farParagraph, "mentions": []map[string]any{{"target": "session:" + quoteSession}},
	})).ID
	oweCommentIndex(t, database, mentioned)
	targeted := apitest.CreateIssueMessage(t, handler, issue, map[string]any{
		"body": farParagraph, "target": "session:" + quoteSession, "delivery": "btw",
	}, "alice").ID
	oweMessageIndex(t, database, targeted)

	const (
		commentState = `select body_sha256, owed_at is null from comment_block_state where comment_id = $1`
		messageState = `select body_sha256, owed_at is null from message_block_state where message_id = $1`
	)
	for _, row := range []struct {
		name, path, state, item string
		input                   map[string]any
		bearer                  bool
	}{
		{"a comment an older build wrote, on POST /api/v2/issues/{key}/comments", "/api/v2/issues/" + issue + "/comments",
			commentState, olderComment, map[string]any{"reply_to": olderComment, "reply_to_block": "b1"}, false},
		{"a message an older build wrote, on POST /api/v2/issues/{key}/messages", "/api/v2/issues/" + issue + "/messages",
			messageState, olderMessage, map[string]any{"in_reply_to": olderMessage, "in_reply_to_block": "b1"}, false},
		{"a comment owed its index, on POST /api/v2/comments/{id}/replies", "/api/v2/comments/" + mentioned + "/replies",
			commentState, mentioned, map[string]any{"reply_to_block": "b1"}, true},
		{"a message owed its index, on POST /api/v2/messages/{id}/replies", "/api/v2/messages/" + targeted + "/replies",
			messageState, targeted, map[string]any{"in_reply_to_block": "b1"}, true},
	} {
		input := row.input
		input["body"], input["quote"] = "On the far word.", "zarquonfar"
		var written *httptest.ResponseRecorder
		if row.bearer {
			written = apitest.BearerRequest(t, handler, http.MethodPost, row.path, apitest.CallbackAs(quoteSession, input))
		} else {
			written = apitest.DispatchRequest(t, handler, http.MethodPost, row.path, input, "alice")
		}
		apitest.RequireQuoted(t, row.name, written.Body.Bytes(), testserver.CreatedID(t, written), apitest.Quoting("zarquonfar", 0))
		requireItemIndexed(t, database, row.name, row.state, row.item, farParagraph)
	}
}
