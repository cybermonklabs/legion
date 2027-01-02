//go:build testhooks

package documents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// An edit with no carried ids keeps each block's id by its text: a reworded block between two
// unchanged ones keeps its id at a new revision, a deleted one is removed, and the same text
// written back takes the id back.
func TestACommentsEditKeepsItsBlockIDs(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Comment blocks", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "First.\n\nSecond.\n\nThird."}, "alice")
	apitest.RequireCommentBlocks(t, database, comment.ID, "create", "b1@1 b2@1 b3@1", 1)
	var madeAtCreate int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_blocks b join comments c on c.id = b.comment_id
		where b.comment_id = $1 and b.made_at = c.created_at and b.changed_at = c.created_at
		  and b.node_id = 'comment/' || c.id::text || '#' || b.block_id and b.type = 'paragraph'
	`, comment.ID).Scan(&madeAtCreate); err != nil || madeAtCreate != 3 {
		t.Fatalf("blocks made and changed at the comment's created_at = %d (%v), want 3", madeAtCreate, err)
	}
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 1, new("Second."))

	apitest.RequireEdit(t, "reword", apitest.EditCommentAs(t, handler, comment.ID, "First.\n\nSecond, reworded.\n\nThird.", nil, nil))
	apitest.RequireCommentBlocks(t, database, comment.ID, "reword", "b1@1 b2@2 b3@1", 2)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 2, new("Second, reworded."))
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 1, new("Second."))
	var changedAtEdit bool
	if err := database.Pool.QueryRow(context.Background(), `
		select b.changed_at = c.edited_at and b.made_at = c.created_at
		from comment_blocks b join comments c on c.id = b.comment_id
		where b.comment_id = $1 and b.block_id = 'b2'
	`, comment.ID).Scan(&changedAtEdit); err != nil || !changedAtEdit {
		t.Fatalf("b2 changed at the edit's edited_at and still made at created_at = %v (%v)", changedAtEdit, err)
	}

	apitest.RequireEdit(t, "delete", apitest.EditCommentAs(t, handler, comment.ID, "First.\n\nThird.", nil, nil))
	apitest.RequireCommentBlocks(t, database, comment.ID, "delete", "b1@1 b3@1 -b2@2", 3)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 3, nil)

	apitest.RequireEdit(t, "restore", apitest.EditCommentAs(t, handler, comment.ID, "First.\n\nSecond, reworded.\n\nThird.", nil, nil))
	apitest.RequireCommentBlocks(t, database, comment.ID, "restore", "b1@1 b2@4 b3@1", 4)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 4, new("Second, reworded."))

	apitest.RequireEdit(t, "same body", apitest.EditCommentAs(t, handler, comment.ID, "First.\n\nSecond, reworded.\n\nThird.", nil, nil))
	apitest.RequireCommentBlocks(t, database, comment.ID, "same body", "b1@1 b2@4 b3@1", 4)
}

// A comment edited before blocks existed has its blocks indexed for the first time by the
// reconciliation (refs.ReindexOwed): nothing recorded when those blocks were made, so each
// has no making time, while a block a later edit adds is made at that edit.
func TestAnOlderEditedCommentsFirstItemBlockIndexHasNoMakingTime(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Older comment", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Old one.\n\nOld two."}, "alice")
	for _, statement := range []string{
		`delete from comment_blocks where comment_id = $1`,
		`delete from comment_block_texts where comment_id = $1`,
		`update comment_block_state set revision = 0, next_block = 1, body_sha256 = null, owed_at = now() where comment_id = $1`,
		`update comments set edited_at = now() where id = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, comment.ID); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	owed := apitest.OweBlockGrammar(t, database, "comment", comment.ID)
	if indexed, err := refs.ReindexOwed(context.Background(), database.Pool.Begin, owed, apitest.TestOrigins); err != nil || !indexed {
		t.Fatalf("reindex the comment = %v (%v), want it indexed", indexed, err)
	}
	apitest.RequireCommentBlocks(t, database, comment.ID, "first indexing", "b1@1 b2@1", 1)
	var unmade int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_blocks where comment_id = $1 and made_at is null
	`, comment.ID).Scan(&unmade); err != nil || unmade != 2 {
		t.Fatalf("blocks with no making time = %d (%v), want 2", unmade, err)
	}

	apitest.RequireEdit(t, "add a block", apitest.EditCommentAs(t, handler, comment.ID, "Old one.\n\nOld two.\n\nNew three.", nil, nil))
	apitest.RequireCommentBlocks(t, database, comment.ID, "add a block", "b1@1 b2@1 b3@2", 2)
	var madeAtEdit bool
	if err := database.Pool.QueryRow(context.Background(), `
		select b.made_at = c.edited_at from comment_blocks b join comments c on c.id = b.comment_id
		where b.comment_id = $1 and b.block_id = 'b3'
	`, comment.ID).Scan(&madeAtEdit); err != nil || !madeAtEdit {
		t.Fatalf("b3 made at the edit = %v (%v)", madeAtEdit, err)
	}
}

// A re-index of an edited message leaves its blocks stamped at the edit and not at the moment the
// message was sent: refs.ReindexOwed reads a message's text at coalesce(edited_at, created_at),
// as it reads a comment's and an ask's (refs/rebuild.go, sourceText). What the queue holds a row
// for is a build whose grammar reads the stored body otherwise, so the message is left as such a
// build left it: one block's stored sum is not the sum this build reads, and one block this build
// reads is stored by nothing.
func TestReindexingAnEditedMessageStampsItsBlocksAtTheEdit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	ctx := context.Background()
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Re-index an edited message", "before")
	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "First.\n\nSecond."}, "alice")
	edited := apitest.EditIssueMessage(t, handler, message.ID, "First.\n\nSecond, reworded.\n\nAnd a third.", "alice")
	if edited.EditedAt == nil || !edited.EditedAt.After(message.CreatedAt) {
		t.Fatalf("the message's edit at %v is not after it was sent at %s", edited.EditedAt, message.CreatedAt)
	}
	for _, statement := range []string{
		`update message_blocks set text_sha256 = 'the older grammar''s sum' where message_id = $1 and block_id = 'b2'`,
		`delete from message_blocks where message_id = $1 and block_id = 'b3'`,
	} {
		if _, err := database.Pool.Exec(ctx, statement, message.ID); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}

	owed := apitest.OweBlockGrammar(t, database, "message", message.ID)
	if indexed, err := refs.ReindexOwed(ctx, database.Pool.Begin, owed, apitest.TestOrigins); err != nil || !indexed {
		t.Fatalf("reindex the message = %v (%v), want it indexed", indexed, err)
	}

	rows, err := database.Pool.Query(ctx, `
		select b.block_id, b.made_at = m.created_at, b.made_at = m.edited_at,
		       b.changed_at = m.created_at, b.changed_at = m.edited_at
		from message_blocks b join messages m on m.id = b.message_id
		where b.message_id = $1 and b.position is not null order by b.position
	`, message.ID)
	if err != nil {
		t.Fatalf("read the blocks of the re-indexed message: %v", err)
	}
	defer rows.Close()
	when := func(sent, edit bool) string {
		switch {
		case sent:
			return "sent"
		case edit:
			return "edited"
		}
		return "neither"
	}
	stamps := []string{}
	for rows.Next() {
		var id string
		var madeWhenSent, madeAtEdit, changedWhenSent, changedAtEdit bool
		if err := rows.Scan(&id, &madeWhenSent, &madeAtEdit, &changedWhenSent, &changedAtEdit); err != nil {
			t.Fatalf("scan a block of the re-indexed message: %v", err)
		}
		stamps = append(stamps, fmt.Sprintf("%s:%s/%s", id,
			when(madeWhenSent, madeAtEdit), when(changedWhenSent, changedAtEdit)))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the blocks of the re-indexed message: %v", err)
	}
	const want = "b1:sent/sent b2:sent/edited b3:edited/edited"
	if got := strings.Join(stamps, " "); got != want {
		t.Fatalf("the re-indexed message's blocks stand at %q, want %q (<id>:<made_at>/<changed_at>)", got, want)
	}
}

// A13 over the API: the editor carries each block's id through a move, a reword, a split, a
// deletion and a restore, and the cited block b2 keeps its id through each, where matching by text
// alone would lose it. A carried list made against a revision that is no longer the comment's is
// ignored, and the ids follow the text.
func TestTheEditorsCarriedIDsSurviveMoveRewordAndSplit(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Carried ids", "before")
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta.\n\nGamma."}, "alice")
	apitest.RequireCommentBlocks(t, database, comment.ID, "create", "b1@1 b2@1 b3@1", 1)

	apitest.RequireEdit(t, "move", apitest.EditCommentAs(t, handler, comment.ID, "Beta.\n\nAlpha.\n\nGamma.", new(1), apitest.CarriedBlocks("b2", 0, "b1", 7, "b3", 15)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "move", "b2@1 b1@1 b3@1", 2)

	apitest.RequireEdit(t, "reword", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nGamma.\n\nBeta, said otherwise.", new(2), apitest.CarriedBlocks("b1", 0, "b3", 8, "b2", 16)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "reword", "b1@1 b3@1 b2@3", 3)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 3, new("Beta, said otherwise."))

	apitest.RequireEdit(t, "split", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nGamma.\n\nBeta,\n\nsaid otherwise.", new(3), apitest.CarriedBlocks("b1", 0, "b3", 8, "b2", 16)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "split", "b1@1 b3@1 b2@4 b4@4", 4)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 4, new("Beta,"))

	apitest.RequireEdit(t, "delete", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nGamma.\n\nsaid otherwise.", new(4), apitest.CarriedBlocks("b1", 0, "b3", 8, "b4", 16)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "delete", "b1@1 b3@1 b4@4 -b2@4", 5)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 5, nil)

	apitest.RequireEdit(t, "restore", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nGamma.\n\nBeta,\n\nsaid otherwise.", new(5), apitest.CarriedBlocks("b1", 0, "b3", 8, "b4", 23)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "restore", "b1@1 b3@1 b2@6 b4@4", 6)
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 6, new("Beta,"))

	apitest.RequireEdit(t, "stale", apitest.EditCommentAs(t, handler, comment.ID, "Alpha.\n\nGamma.\n\nBeta,\n\nsaid otherwise, again.", new(1), apitest.CarriedBlocks("b4", 0, "b9", 8)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "stale", "b1@1 b3@1 b2@6 b4@7", 7)
}

// A body the document parser refuses, one holding block HTML, is stored as sent apart from its
// line endings, which a write stores as line feeds
// (TestAMessageAndACommentBodyAreStoredWithLineFeeds), and splits at blank lines into blocks of
// type text; adding block HTML elsewhere in a comment keeps an unchanged paragraph's id and
// changed revision.
func TestABodyWithBlockHTMLReadsBackAsItIsStored(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Block HTML", "before")
	sent := "Intro paragraph.\r\n\r\n<div align=\"center\">\n  raw <b>html</b>\n</div>\n\n\tClosing."
	body := "Intro paragraph.\n\n<div align=\"center\">\n  raw <b>html</b>\n</div>\n\n\tClosing."
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": sent}, "alice")
	if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Body != body {
		t.Fatalf("read body = %q, want %q: the body as sent, with its line endings made line feeds", read.Body, body)
	}
	apitest.RequireCommentBlocks(t, database, comment.ID, "create", "b1@1 b2@1 b3@1", 1)
	var types string
	if err := database.Pool.QueryRow(context.Background(), `
		select string_agg(type, ',' order by position) from comment_blocks where comment_id = $1
	`, comment.ID).Scan(&types); err != nil || types != "text,text,text" {
		t.Fatalf("block types = %q (%v), want text,text,text", types, err)
	}
	testserver.RequireCommentBlockText(t, database, comment.ID, "b2", 1, new("<div align=\"center\">\n  raw <b>html</b>\n</div>"))

	cited := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "First.\n\nCited paragraph.\n\nLast."}, "alice")
	apitest.RequireCommentBlocks(t, database, cited.ID, "create cited", "b1@1 b2@1 b3@1", 1)
	edited := "First.\n\nCited paragraph.\n\n<details>\n<summary>More</summary>\n</details>\n\nLast."
	apitest.RequireEdit(t, "add block HTML", apitest.EditCommentAs(t, handler, cited.ID, edited, nil, nil))
	if read := testserver.ReadThreadComment(t, handler, cited.ID); read.Body != edited {
		t.Fatalf("edited body = %q, want %q byte for byte", read.Body, edited)
	}
	apitest.RequireCommentBlocks(t, database, cited.ID, "add block HTML", "b1@1 b2@1 b4@2 b3@1", 2)
}

// Each wrong field of a carried list is refused with 400 INVALID_COMMENT naming it, and the
// comment is left as it was.
func TestBadCarriedIDsAreRefused(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Bad carried ids", "before")
	body := "Alpha.\n\nBeta."
	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
	emoji := "\U0001F600 Alpha.\n\nBeta."
	for _, testCase := range []struct {
		name     string
		body     string
		base     *int
		blocks   []map[string]any
		contains []string
	}{
		{"unknown id", body, new(1), apitest.CarriedBlocks("b9", 0), []string{"blocks[0].id", "b9", "not a block"}},
		{"id twice", body, new(1), apitest.CarriedBlocks("b1", 0, "b1", 8), []string{"blocks[1].id", "twice"}},
		{"from outside the body", body, new(1), apitest.CarriedBlocks("b1", 0, "b2", 99), []string{"blocks[1].from", "outside"}},
		{"from before the one ahead", body, new(1), apitest.CarriedBlocks("b1", 8, "b2", 0), []string{"blocks[1].from"}},
		{"negative from", body, new(1), apitest.CarriedBlocks("b1", -1), []string{"blocks[0].from"}},
		{"from inside a character", emoji, new(1), apitest.CarriedBlocks("b1", 1), []string{"blocks[0].from", "inside a character"}},
		{"blocks without base_revision", body, nil, apitest.CarriedBlocks("b1", 0), []string{"blocks", "base_revision"}},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			response := apitest.EditCommentAs(t, handler, comment.ID, testCase.body, testCase.base, testCase.blocks)
			if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), `"code":"INVALID_COMMENT"`) {
				t.Fatalf("status=%d body=%s, want 400 INVALID_COMMENT", response.Code, response.Body.String())
			}
			for _, part := range testCase.contains {
				if !strings.Contains(response.Body.String(), part) {
					t.Fatalf("body=%s, want it to name %s", response.Body.String(), part)
				}
			}
			if read := testserver.ReadThreadComment(t, handler, comment.ID); read.Body != body || read.EditedAt != nil {
				t.Fatalf("comment after a refused edit = %q (edited_at %v), want it unchanged", read.Body, read.EditedAt)
			}
			apitest.RequireCommentBlocks(t, database, comment.ID, testCase.name, "b1@1 b2@1", 1)
		})
	}
	apitest.RequireEdit(t, "valid", apitest.EditCommentAs(t, handler, comment.ID, "Beta.\n\nAlpha.", new(1), apitest.CarriedBlocks("b2", 0, "b1", 7)))
	apitest.RequireCommentBlocks(t, database, comment.ID, "valid", "b2@1 b1@1", 2)
}

// Every write of a message indexes its blocks in its own transaction: an issue message, a
// session's reply to a targeted one, a direct message (blocks, but no mention), the session's
// reply to it, and a session's delivery callback reply to a comment. (Each copy of a broadcast is
// covered in TestBroadcastSendsOneMessagePerRecipientAndExcludesTheRest.)
// If this test fails because it is brittle, delete it.
func TestEveryMessageWriteIndexesItsBlocks(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, _ := apitest.NewBroadcastListenerOn(t, apitest.BroadcastSessions, clock.Now)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Message blocks", "before")
	cited := "dispatch://" + issue.Key

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "One.\n\nTwo cites " + cited + "."}, "alice")
	if got := apitest.MessageBlockLayout(t, database, message.ID); got != "b1:paragraph:One. | b2:paragraph:Two cites "+cited+"." {
		t.Fatalf("issue message blocks = %q", got)
	}
	if got := apitest.ItemBlockRefs(t, database, "message", message.ID); strings.Join(got, ",") != "b2->issue:"+issue.Key {
		t.Fatalf("issue message block mentions = %v, want b2 -> the issue", got)
	}

	targeted := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "target": "session:planner", "delivery": "btw",
	}, "alice")
	reply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+targeted.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "planner"}, "attempt": 1, "body": "Yes.\n\n- tests pass\n- docs done",
	})
	if reply.Code != http.StatusCreated {
		t.Fatalf("targeted reply: status=%d body=%s", reply.Code, reply.Body.String())
	}
	replyID := apitest.DecodeBody[model.Message](t, reply).ID
	if got := apitest.MessageBlockLayout(t, database, replyID); got != "b1:paragraph:Yes. | b2:bullet_list:- tests pass\n- docs done" {
		t.Fatalf("targeted reply blocks = %q", got)
	}

	direct := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/agents/planner/messages", map[string]any{
		"body": "Direct one.\n\nDirect two cites " + cited + ".", "delivery": "btw",
	}, "alice")
	if direct.Code != http.StatusCreated {
		t.Fatalf("direct message: status=%d body=%s", direct.Code, direct.Body.String())
	}
	directID := apitest.DecodeBody[model.Message](t, direct).ID
	if got := apitest.MessageBlockLayout(t, database, directID); got != "b1:paragraph:Direct one. | b2:paragraph:Direct two cites "+cited+"." {
		t.Fatalf("direct message blocks = %q", got)
	}
	if got := apitest.ItemBlockRefs(t, database, "message", directID); len(got) != 0 {
		t.Fatalf("direct message block mentions = %v, want none", got)
	}
	directReply := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+directID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "planner"}, "attempt": 1, "body": "Direct answer cites " + cited + ".",
	})
	if directReply.Code != http.StatusCreated {
		t.Fatalf("direct reply: status=%d body=%s", directReply.Code, directReply.Body.String())
	}
	directReplyID := apitest.DecodeBody[model.Message](t, directReply).ID
	if got := apitest.MessageBlockLayout(t, database, directReplyID); got != "b1:paragraph:Direct answer cites "+cited+"." {
		t.Fatalf("direct reply blocks = %q", got)
	}
	if got := apitest.ItemBlockRefs(t, database, "message", directReplyID); len(got) != 0 {
		t.Fatalf("direct reply block mentions = %v, want none", got)
	}

	comment := apitest.DecodeMentionedComment(t, apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Can this ship?", "mentions": []map[string]any{{"target": "session:planner"}},
	}))
	testserver.AwaitIntentsSettled(t, database, comment.ID)
	callback := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "planner"}, "attempt": 1, "body": "Callback one.\n\nCallback two cites " + cited + ".",
	})
	if callback.Code != http.StatusCreated {
		t.Fatalf("callback reply: status=%d body=%s", callback.Code, callback.Body.String())
	}
	callbackID := apitest.DecodeBody[apitest.MentionedCommentRead](t, callback).ID
	apitest.RequireCommentBlocks(t, database, callbackID, "callback reply", "b1@1 b2@1", 1)
	if got := apitest.ItemBlockRefs(t, database, "comment", callbackID); strings.Join(got, ",") != "b2->issue:"+issue.Key {
		t.Fatalf("callback reply block mentions = %v, want b2 -> the issue", got)
	}
}

// The reads of an item's links do not ask whether the block that held a link is still there. So
// each write that takes a block out of a comment, a message or an ask must take its links too.
func TestALinkGoesWithTheBlockThatHeldIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	source := apitest.CreateInteractionIssue(t, handler, "TEST", "Where the links stand", "before")
	target := apitest.CreateInteractionIssue(t, handler, "CITED", "What they name", "before")
	uncited := apitest.DecodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key, nil, "alice")).ReferencedByCount
	cites := "cites dispatch://" + target.Key + "."
	body := map[string]any{"body": "One.\n\nTwo " + cites}

	comment := apitest.CreateThreadComment(t, handler, source.Key, body, "alice").ID
	gone := apitest.CreateThreadComment(t, handler, source.Key, body, "alice").ID
	message := apitest.CreateIssueMessage(t, handler, source.Key, body, "alice").ID
	unsent := apitest.CreateIssueMessage(t, handler, source.Key, body, "alice").ID
	options := []map[string]string{{"label": "REST", "description": "It " + cites}, {"label": "gRPC"}}
	open := apitest.CreatePartAsk(t, handler, source.Key, "Which transport?", options...)
	ask := apitest.CreatePartAsk(t, handler, source.Key, "Which day?", map[string]string{"label": "Monday"})
	answered := apitest.AnswerPartAsk(t, handler, ask, "alice", []string{"Monday"}, "Monday "+cites)
	older := apitest.CreateIssueMessage(t, handler, source.Key, map[string]any{"body": "One."}, "alice").ID
	for _, statement := range []string{
		`insert into message_blocks (message_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at)
			values ($1::uuid, 'b2', 'message/' || $1 || '#b2', 1, 'paragraph', 'sum', 'Two', now(), now())`,
		`insert into message_block_refs (message_id, block_id, from_node, to_kind, to_id, kind)
			values ($1::uuid, 'b2', 'message/' || $1 || '#b2', 'issue', '` + target.Key + `', 'mentions')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement, older); err != nil {
			t.Fatalf("leave a block that only an older grammar reads: %v", err)
		}
	}
	send := func(method, path string, body any) func() {
		return func() {
			t.Helper()
			if response := apitest.DispatchRequest(t, handler, method, path, body, "alice"); response.Code != http.StatusOK {
				t.Fatalf("%s %s: status=%d body=%s", method, path, response.Code, response.Body.String())
			}
		}
	}
	writes := []struct {
		what string
		run  func()
	}{
		{"a comment's edit", send(http.MethodPatch, "/api/v1/comments/"+comment, map[string]any{"body": "One."})},
		{"a comment's deletion", send(http.MethodDelete, "/api/v1/comments/"+gone, nil)},
		{"a message's edit", send(http.MethodPatch, "/api/v1/messages/"+message, map[string]any{"body": "One."})},
		{"a message's deletion", send(http.MethodDelete, "/api/v1/messages/"+unsent, nil)},
		{"an ask's edit", func() { apitest.EditPartAskOptions(t, handler, open.ID, "drop an option", options[1]) }},
		{"a changed answer", send(http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
			"selected": []string{"Monday"}, "expected_edited_at": answered.EditedAt, "expected_answer_at": answered.Answer.At,
		})},
		{"an index that was owed", func() {
			if indexed, err := refs.ReindexOwed(t.Context(), database.Pool.Begin, apitest.OweBlockGrammar(t, database, "message", older), apitest.TestOrigins); err != nil || !indexed {
				t.Fatalf("reindex the message = %v (%v), want it indexed", indexed, err)
			}
		}},
	}
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, uncited+len(writes))
	for index, write := range writes {
		write.run()
		t.Logf("%s takes its link, so %d are left", write.what, len(writes)-index-1)
		apitest.RequireIssueBacklinkCount(t, handler, target.Key, uncited+len(writes)-index-1)
	}
}

// R7: a mention in a comment starts at the block holding it, one row per (block, target), so a
// comment citing one target from two paragraphs holds two; the comment's own refs row stays. The
// graph reads the block's edge in place of the comment's: ?from= the comment lists the mention
// with the block holding it, ?to= the target lists the block node, whose parent is the comment,
// and referenced_by_count counts each citing paragraph. A link that moves between two blocks of a
// comment is a change the edit's event names, though the comment still cites the target.
func TestAMentionStartsAtItsBlock(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Mentions in blocks", "before")
	target := apitest.CreateInteractionIssue(t, handler, "ACME", "Cited issue", "before")
	cited := "dispatch://" + target.Key
	uncited := apitest.DecodeBody[struct {
		ReferencedByCount int `json:"referenced_by_count"`
	}](t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+target.Key, nil, "alice")).ReferencedByCount

	once := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Intro.\n\nSee " + cited + " for context."}, "alice")
	if got := apitest.ItemBlockRefs(t, database, "comment", once.ID); strings.Join(got, ",") != "b2->issue:"+target.Key {
		t.Fatalf("block mentions = %v, want b2 -> %s", got, target.Key)
	}
	var stamped int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from comment_block_refs r
		join events e on e.id = r.source_seq
		where r.comment_id = $1 and e.type = 'comment.created'
	`, once.ID).Scan(&stamped); err != nil || stamped != 1 {
		t.Fatalf("block mentions stamped with the comment.created event = %d (%v), want 1", stamped, err)
	}

	outgoing := apitest.ReadGraph(t, handler, url.Values{"from": {"dispatch://" + issue.Key + "/comment/" + once.ID}})
	if len(outgoing.Edges) != 1 || outgoing.Edges[0].Kind != "mentions" || outgoing.Edges[0].Node.ID != target.Key ||
		outgoing.Edges[0].Block == nil || outgoing.Edges[0].Block.BlockID != "b2" || outgoing.Edges[0].Block.ID != "comment/"+once.ID+"#b2" {
		t.Fatalf("?from= the comment = %#v, want the mention of %s held by block b2", outgoing.Edges, target.Key)
	}
	incoming := apitest.ReadGraph(t, handler, url.Values{"to": {cited}, "kind": {"mentions"}})
	if len(incoming.Edges) != 1 {
		t.Fatalf("?to= the issue lists %d edges, want the block's alone: %#v", len(incoming.Edges), incoming.Edges)
	}
	if source := incoming.Edges[0].Node; source.Kind != "block" || source.ID != "comment/"+once.ID+"#b2" || source.BlockID != "b2" ||
		source.Parent == nil || source.Parent.Kind != "comment" || source.Parent.ID != once.ID ||
		source.Ref != "dispatch://"+issue.Key+"/comment/"+once.ID+"#b-b2" || source.Text != "" {
		t.Fatalf("?to= the issue lists the source %#v, want block b2 of comment %s", source, once.ID)
	}
	if excerpt := incoming.Edges[0].Excerpt; excerpt == nil || excerpt.BlockID != "b2" || excerpt.Text != "See "+cited+" for context." {
		t.Fatalf("?to= the issue lists the excerpt %#v, want block b2's text", excerpt)
	}
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, uncited+1)

	twice := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "First cites " + cited + ".\n\nSecond cites " + cited + " again."}, "alice")
	if got := apitest.ItemBlockRefs(t, database, "comment", twice.ID); strings.Join(got, ",") != "b1->issue:"+target.Key+",b2->issue:"+target.Key {
		t.Fatalf("block mentions = %v, want b1 and b2 -> %s", got, target.Key)
	}
	var own int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from refs where from_kind = 'comment' and from_id = $1 and to_kind = 'issue' and to_id = $2
	`, twice.ID, target.Key).Scan(&own); err != nil || own != 1 {
		t.Fatalf("the comment's own refs rows to the issue = %d (%v), want 1", own, err)
	}
	var fromTwice []string
	for _, edge := range apitest.ReadGraph(t, handler, url.Values{"to": {cited}, "kind": {"mentions"}}).Edges {
		if edge.Node.Parent != nil && edge.Node.Parent.ID == twice.ID {
			fromTwice = append(fromTwice, edge.Node.Kind+":"+edge.Node.BlockID)
		}
	}
	slices.Sort(fromTwice)
	if strings.Join(fromTwice, ",") != "block:b1,block:b2" {
		t.Fatalf("?to= the issue lists %v from the comment citing it twice, want blocks b1 and b2", fromTwice)
	}
	apitest.RequireIssueBacklinkCount(t, handler, target.Key, uncited+3)

	apitest.RequireEdit(t, "move the link", apitest.EditCommentAs(t, handler, once.ID, "Intro cites "+cited+".\n\nSee it for context.", nil, nil))
	if got := apitest.ItemBlockRefs(t, database, "comment", once.ID); strings.Join(got, ",") != "b1->issue:"+target.Key {
		t.Fatalf("block mentions after the edit = %v, want b1 -> %s", got, target.Key)
	}
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", once.ID, []model.ChangedReference{{Kind: "issue", ID: target.Key}})
}

// A comment's edit names, in one event, both kinds of target it moves: every target the comment
// still cites when the edit moves the head of its text (each edge's excerpt), and a target whose
// link moved from one block to another. An edit that moves a link past the head names that target
// alone, and one that moves only the head names every cited target though no block row moved.
func TestACommentEditNamesItsMovedHeadAndItsMovedLinks(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Edits that move links", "before")
	headTarget := apitest.CreateInteractionIssue(t, handler, "ACME", "Cited in the head", "before")
	movedTarget := apitest.CreateInteractionIssue(t, handler, "OPS", "Cited further down", "before")
	inHead, moving := "dispatch://"+headTarget.Key, "dispatch://"+movedTarget.Key
	tail := " " + strings.Repeat("x", 260)
	headNamed := model.ChangedReference{Kind: "issue", ID: headTarget.Key}
	movedNamed := model.ChangedReference{Kind: "issue", ID: movedTarget.Key}

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "Waiting on " + inHead + "." + tail + "\n\nSecond cites " + moving + ".\n\nThird is plain.",
	}, "alice")
	links := func(step, want string) {
		t.Helper()
		if got := strings.Join(apitest.ItemBlockRefs(t, database, "comment", comment.ID), ","); got != want {
			t.Fatalf("%s: block mentions = %s, want %s", step, got, want)
		}
	}
	links("created", "b1->issue:"+headTarget.Key+",b2->issue:"+movedTarget.Key)

	apitest.RequireEdit(t, "reword the head and move the link", apitest.EditCommentAs(t, handler, comment.ID,
		"Still waiting on "+inHead+"."+tail+"\n\nSecond is plain.\n\nThird cites "+moving+".", nil, nil))
	links("head and link moved", "b1->issue:"+headTarget.Key+",b3->issue:"+movedTarget.Key)
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, []model.ChangedReference{movedNamed, headNamed})

	apitest.RequireEdit(t, "move the link alone", apitest.EditCommentAs(t, handler, comment.ID,
		"Still waiting on "+inHead+"."+tail+"\n\nSecond cites "+moving+" again.\n\nThird is plain again.", nil, nil))
	links("link moved", "b1->issue:"+headTarget.Key+",b2->issue:"+movedTarget.Key)
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, []model.ChangedReference{movedNamed})

	apitest.RequireEdit(t, "reword the head alone", apitest.EditCommentAs(t, handler, comment.ID,
		"Now waiting on "+inHead+"."+tail+"\n\nSecond cites "+moving+" again.\n\nThird is plain again.", nil, nil))
	links("head moved", "b1->issue:"+headTarget.Key+",b2->issue:"+movedTarget.Key)
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, []model.ChangedReference{headNamed, movedNamed})

	apitest.RequireEdit(t, "reword a block past the head", apitest.EditCommentAs(t, handler, comment.ID,
		"Now waiting on "+inHead+"."+tail+"\n\nSecond still cites "+moving+".\n\nThird is plain again.", nil, nil))
	links("block reworded", "b1->issue:"+headTarget.Key+",b2->issue:"+movedTarget.Key)
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, []model.ChangedReference{movedNamed})

	long := "Second still cites " + moving + ". " + strings.Repeat("y", 500)
	apitest.RequireEdit(t, "lengthen a block", apitest.EditCommentAs(t, handler, comment.ID,
		"Now waiting on "+inHead+"."+tail+"\n\n"+long+" One.\n\nThird is plain again.", nil, nil))
	apitest.RequireEdit(t, "edit past the block's excerpt", apitest.EditCommentAs(t, handler, comment.ID,
		"Now waiting on "+inHead+"."+tail+"\n\n"+long+" Two.\n\nThird is plain again.", nil, nil))
	apitest.RequireReferencesChanged(t, handler, issue.Key, "comment.edited", comment.ID, nil)
}

// A block of a comment or an issue message is a node a reference names: ?to= the block lists the
// mention of it, from the block of the comment that holds the link, and reads the block with its
// whole text and R12's facts; ?to= its item lists the same edge at the block. A block the item
// does not hold answers 404, and a message block pinned to a revision is no reference. A reply
// that names a block of the item read is listed once, under that block, and belongs to it.
func TestABlockOfACommentIsAddressable(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Comment block references", "before")
	x := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	xRef := "dispatch://" + issue.Key + "/comment/" + x.ID
	y := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "See " + xRef + "#b-b2."}, "alice")

	if got := apitest.ItemBlockRefs(t, database, "comment", y.ID); strings.Join(got, ",") != "b1->comment_block:comment/"+x.ID+"#b2" {
		t.Fatalf("Y's block mentions = %v, want b1 -> comment_block comment/%s#b2", got, x.ID)
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(), `
		select string_agg(to_kind || ' ' || to_id, ',') from refs where from_kind = 'comment' and from_id = $1
	`, y.ID).Scan(&stored); err != nil || stored != "comment_block comment/"+x.ID+"#b2" {
		t.Fatalf("Y's own refs = %q (%v), want the comment_block target alone", stored, err)
	}

	block := apitest.ReadGraph(t, handler, url.Values{"to": {xRef + "#b-b2"}})
	node := block.Node
	if node.Kind != "block" || node.ID != "comment/"+x.ID+"#b2" || node.BlockID != "b2" || node.Ref != xRef+"#b-b2" ||
		node.Text != "Beta." || node.Document != "" || node.ChangedVersion != 1 {
		t.Fatalf("?to= block b2 reads the node %#v", node)
	}
	if node.Parent == nil || *node.Parent != (model.NodeParent{Kind: "comment", ID: x.ID, Ref: xRef,
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}) ||
		node.ParentVersion == nil || *node.ParentVersion != 1 {
		t.Fatalf("block b2's parent = %#v at version %v, want comment %s at revision 1", node.Parent, node.ParentVersion, x.ID)
	}
	if len(node.MadeBy) != 1 || node.MadeBy[0].ID != "alice" || node.MadeAt == nil || !node.MadeAt.Equal(x.CreatedAt) ||
		len(node.ChangedBy) != 1 || node.ChangedBy[0].ID != "alice" || node.ChangedAt == nil || !node.ChangedAt.Equal(x.CreatedAt) {
		t.Fatalf("block b2's facts = made %v at %v, changed %v at %v; want alice at the comment's created_at", node.MadeBy, node.MadeAt, node.ChangedBy, node.ChangedAt)
	}
	if len(block.Edges) != 1 || block.Edges[0].Kind != "mentions" || block.Edges[0].Node.Kind != "block" ||
		block.Edges[0].Node.ID != "comment/"+y.ID+"#b1" || block.Edges[0].Node.Parent == nil || block.Edges[0].Node.Parent.ID != y.ID {
		t.Fatalf("?to= block b2 lists %#v, want the mention from block b1 of comment %s", block.Edges, y.ID)
	}

	whole := apitest.ReadGraph(t, handler, url.Values{"to": {xRef}})
	if len(whole.Edges) != 1 || whole.Edges[0].Kind != "mentions" || whole.Edges[0].Block == nil || whole.Edges[0].Block.BlockID != "b2" ||
		whole.Edges[0].Node.ID != "comment/"+y.ID+"#b1" {
		t.Fatalf("?to= comment X lists %#v, want the mention at its block b2", whole.Edges)
	}
	if parts := apitest.ReadGraph(t, handler, url.Values{"to": {xRef}, "kind": {"part_of"}}).Edges; len(parts) != 2 {
		t.Fatalf("?to= comment X with kind=part_of lists %d edges, want its two blocks", len(parts))
	}

	missing := apitest.GraphRequest(t, handler, url.Values{"to": {xRef + "#b-b9"}})
	if missing.Code != http.StatusNotFound || !strings.Contains(missing.Body.String(), `"code":"NOT_FOUND"`) ||
		!strings.Contains(missing.Body.String(), `no block \"b9\" in comment `+x.ID) {
		t.Fatalf("?to= block b9: status=%d body=%s", missing.Code, missing.Body.String())
	}

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "One.\n\nTwo."}, "alice")
	mRef := "dispatch://" + issue.Key + "/message/" + message.ID
	z := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Re " + mRef + "#b-b2."}, "alice")
	messageBlock := apitest.ReadGraph(t, handler, url.Values{"to": {mRef + "#b-b2"}})
	if node := messageBlock.Node; node.Kind != "block" || node.ID != "message/"+message.ID+"#b2" || node.Text != "Two." ||
		node.Parent == nil || node.Parent.Kind != "message" || node.Parent.ID != message.ID || node.ParentVersion != nil ||
		node.MadeAt == nil || !node.MadeAt.Equal(message.CreatedAt) {
		t.Fatalf("?to= message block b2 reads the node %#v", node)
	}
	if len(messageBlock.Edges) != 1 || messageBlock.Edges[0].Node.ID != "comment/"+z.ID+"#b1" {
		t.Fatalf("?to= message block b2 lists %#v, want the mention from comment %s", messageBlock.Edges, z.ID)
	}
	pinned := apitest.GraphRequest(t, handler, url.Values{"to": {mRef + "#b-b2@v1"}})
	if pinned.Code != http.StatusBadRequest || !strings.Contains(pinned.Body.String(), `"code":"INVALID_REFERENCE"`) {
		t.Fatalf("?to= a pinned message block: status=%d body=%s", pinned.Code, pinned.Body.String())
	}

	reply := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{
		"body": "On beta.", "reply_to": x.ID, "reply_to_block": "b2",
	}, "alice").ID
	replies := apitest.ReadGraph(t, handler, url.Values{"to": {xRef}, "kind": {"replies_to"}}).Edges
	if len(replies) != 1 || replies[0].Node.ID != reply || replies[0].Block == nil || replies[0].Block.BlockID != "b2" {
		t.Fatalf("?to= comment X lists the replies %#v, want the reply once, under block b2", replies)
	}
	if parent := replies[0].Node.Parent; parent == nil || *parent != (model.NodeParent{Kind: "block", ID: "comment/" + x.ID + "#b2", Ref: xRef + "#b-b2",
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}) {
		t.Fatalf("the reply's parent = %#v, want block b2 of comment %s", parent, x.ID)
	}
	if replies := apitest.ReadGraph(t, handler, url.Values{"to": {xRef + "#b-b2"}, "kind": {"replies_to"}}).Edges; len(replies) != 1 || replies[0].Node.ID != reply {
		t.Fatalf("?to= block b2 lists the replies %#v, want the reply", replies)
	}
	if all := apitest.ReadGraph(t, handler, url.Values{"to": {xRef}}).Edges; len(all) != 2 {
		t.Fatalf("?to= comment X lists %d edges, want the mention and the reply once: %#v", len(all), all)
	}
	if answers := apitest.ReadGraph(t, handler, url.Values{"to": {xRef}, "kind": {"answers"}}).Edges; len(answers) != 1 || answers[0].Node.ID != reply {
		t.Fatalf("?to= comment X lists the answers %#v, want the reply once", answers)
	}

	messageReply := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{
		"body": "On two.", "in_reply_to": message.ID, "in_reply_to_block": "b2",
	}, "alice").ID
	messageReplies := apitest.ReadGraph(t, handler, url.Values{"to": {mRef}, "kind": {"replies_to"}}).Edges
	if len(messageReplies) != 1 || messageReplies[0].Node.ID != messageReply || messageReplies[0].Block == nil || messageReplies[0].Block.BlockID != "b2" {
		t.Fatalf("?to= the message lists the replies %#v, want the reply once, under block b2", messageReplies)
	}
	if parent := messageReplies[0].Node.Parent; parent == nil || *parent != (model.NodeParent{Kind: "block", ID: "message/" + message.ID + "#b2", Ref: mRef + "#b-b2",
		NamedDocument: model.NamedDocumentOf(model.TextScope{Named: true, Document: issue.PrimaryArtifactID})}) {
		t.Fatalf("the message reply's parent = %#v, want block b2 of message %s", parent, message.ID)
	}
}

// A15's comment half: a link pinned to revision N of a comment's block reads the block as N
// recorded it, and says how it stands now: unchanged, changed (after an edit rewords it) or
// removed (after an edit deletes it, with the revision that removed it). The unpinned link reads
// the current text, or 404 once the block is gone; a pin past the comment's revision answers 404.
func TestAPinnedCommentBlockReadsItsRevision(t *testing.T) {
	t.Parallel()
	handler, _ := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Pinned comment blocks", "before")
	x := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha.\n\nBeta."}, "alice")
	blockRef := "dispatch://" + issue.Key + "/comment/" + x.ID + "#b-b2"
	apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Now " + blockRef + ", then " + blockRef + "@v1."}, "alice")

	requirePin := func(step, ref, text, state string, removedVersion int, current string) model.GraphReferences {
		t.Helper()
		read := apitest.ReadGraph(t, handler, url.Values{"to": {ref}})
		want := model.BlockPin{Version: 1, Ref: blockRef + "@v1", Text: text, State: state, RemovedVersion: removedVersion}
		if read.Node.Pin == nil || !reflect.DeepEqual(*read.Node.Pin, want) {
			t.Fatalf("%s: the pin reads %#v, want %#v", step, read.Node.Pin, want)
		}
		if read.Node.Text != current {
			t.Fatalf("%s: the pinned node's text = %q, want %q", step, read.Node.Text, current)
		}
		return read
	}
	requireUnpinned := func(step, text string) {
		t.Helper()
		if read := apitest.ReadGraph(t, handler, url.Values{"to": {blockRef}}); read.Node.Pin != nil || read.Node.Text != text {
			t.Fatalf("%s: the unpinned read = %#v, want the text %q and no pin", step, read.Node, text)
		}
	}

	if read := requirePin("before an edit", blockRef+"@v1", "Beta.", "unchanged", 0, "Beta."); len(read.Edges) != 1 {
		t.Fatalf("before an edit: the pinned read lists %d edges, want the one mention (pinned and unpinned are one target)", len(read.Edges))
	}
	requireUnpinned("before an edit", "Beta.")
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef + "@v2"}}, "no revision 2 of comment "+x.ID+"; its current revision is 1")

	apitest.RequireEdit(t, "reword", apitest.EditCommentAs(t, handler, x.ID, "Alpha.\n\nBeta, reworded.", nil, nil))
	requirePin("after the reword", blockRef+"@v1", "Beta.", "changed", 0, "Beta, reworded.")
	requireUnpinned("after the reword", "Beta, reworded.")

	apitest.RequireEdit(t, "delete", apitest.EditCommentAs(t, handler, x.ID, "Alpha.", nil, nil))
	removed := requirePin("after the deletion", blockRef+"@v1", "Beta.", "removed", 3, "")
	if len(removed.Edges) != 0 || removed.Node.ChangedVersion != 0 || removed.Node.ParentVersion == nil || *removed.Node.ParentVersion != 2 ||
		removed.Node.Parent == nil || removed.Node.Parent.ID != x.ID {
		t.Fatalf("after the deletion: the removed block reads %#v with %d edges, want no edge, part of comment %s at revision 2", removed.Node, len(removed.Edges), x.ID)
	}
	if read := apitest.ReadGraph(t, handler, url.Values{"to": {blockRef + "@v2"}}); read.Node.Pin == nil || read.Node.Pin.Text != "Beta, reworded." || read.Node.Pin.State != "removed" {
		t.Fatalf("after the deletion: the pin at revision 2 reads %#v, want its reworded text, removed", read.Node.Pin)
	}
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef}}, `no block "b2" in comment `+x.ID)
	requireReferenceNotFound(t, handler, url.Values{"to": {blockRef + "@v3"}}, `no block "b2" in comment `+x.ID+" at revision 3")
}

func describeRevision(revision *int) string {
	if revision == nil {
		return "absent"
	}
	return fmt.Sprint(*revision)
}

// A comment or a message that nobody edits keeps its blocks and their ids, also where this build
// divides its text otherwise: the routes list the stored blocks, and the writer of its windows
// does not owe it a new index.
func TestAnItemKeepsTheBlocksItWasStoredWith(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Stored blocks", "before")
	const table = "| a |\n|---|\n| 1 |"
	body := map[string]any{"body": "Results 😀:\n" + table + "\n\nDone."}
	for _, item := range []struct {
		kind             refs.ItemKind
		id               string
		column, revision string
		changed          int
	}{
		{refs.ItemComment, apitest.CreateThreadComment(t, handler, issue.Key, body, "alice").ID, ", changed_revision", ", 1", 1},
		{refs.ItemMessage, apitest.CreateIssueMessage(t, handler, issue.Key, body, "alice").ID, "", "", 0},
	} {
		kind := string(item.kind)
		tx, err := database.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		for _, write := range []struct {
			statement string
			args      []any
		}{
			{`update ` + kind + `_blocks set type = 'paragraph', position = 2 where ` + kind + `_id = $1 and block_id = 'b2'`, []any{item.id}},
			{`update ` + kind + `_blocks set type = 'paragraph', text_sha256 = $2 where ` + kind + `_id = $1 and block_id = 'b1'`, []any{item.id, itemblocks.Hash("Results 😀:")}},
			{`insert into ` + kind + `_blocks (` + kind + `_id, block_id, node_id, position, type, text_sha256, excerpt, made_at, changed_at` + item.column + `)
				values ($1::uuid, 'b3', '` + kind + `/' || $1::text || '#b3', 1, 'table', $2, '| a |', now(), now()` + item.revision + `)`, []any{item.id, itemblocks.Hash(table)}},
		} {
			if tag, err := tx.Exec(t.Context(), write.statement, write.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the %s's blocks as another reader divides its text: %s: %v (%v)", kind, write.statement, tag, err)
			}
		}
		if written, err := refs.WriteItemWindows(t.Context(), tx, item.kind, item.id); err != nil || !written {
			t.Errorf("write the %s's windows = %v (%v), want them written for the stored blocks", kind, written, err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}

		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/"+kind+"s/"+item.id+"/blocks", nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the %s's blocks: status=%d body=%s", kind, response.Code, response.Body.String())
		}
		ref := "dispatch://" + issue.Key + "/" + kind + "/" + item.id + "#b-"
		want := fmt.Sprintf("b1:paragraph:0-11:%[1]d:Results 😀::%[2]sb1 | b3:table:12-29:%[1]d:%[3]s:%[2]sb3 | b2:paragraph:31-36:%[1]d:Done.:%[2]sb2", item.changed, ref, table)
		if got := apitest.DescribeItemBlocks(apitest.DecodeBody[displaymodel.ItemBlocks](t, response).Blocks); got != want {
			t.Errorf("the %s's blocks = %q, want those it was stored with, %q", kind, got, want)
		}

		requireItemBlockList(t, database, item.kind, refs.ItemBlockList{ItemID: item.id, Indexed: true, Blocks: []refs.ListedBlock{
			{ID: "b1", Type: "paragraph", Hash: itemblocks.Hash("Results 😀:"), From: 0, To: 13},
			{ID: "b3", Type: "table", Hash: itemblocks.Hash(table), From: 14, To: 31},
			{ID: "b2", Type: "paragraph", Hash: itemblocks.Hash("Done."), From: 33, To: 38},
		}})
		if _, err := database.Pool.Exec(t.Context(), `update `+kind+`_block_state set owed_at = now() where `+kind+`_id = $1`, item.id); err != nil {
			t.Fatal(err)
		}
		requireItemBlockList(t, database, item.kind, refs.ItemBlockList{ItemID: item.id})
	}
}

func requireItemBlockList(t *testing.T, database *store.Store, kind refs.ItemKind, want refs.ItemBlockList) {
	t.Helper()
	gone := refs.ItemBlockList{ItemID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7"}
	lists, err := refs.ListItemBlocks(t.Context(), database.Pool, kind, []string{gone.ItemID, want.ItemID})
	if err != nil || !reflect.DeepEqual(lists, []refs.ItemBlockList{gone, want}) {
		t.Errorf("the blocks listed for a %s that is gone and one that stands = %+v (%v), want %+v and %+v", kind, lists, err, gone, want)
	}
}

func TestTheListOfAnAsksBlocksIsItsParts(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Listed parts", "before")
	ask := apitest.CreateIssueAsk(t, handler, issue.Key, "Which table?\n| a |\n|---|")
	requireItemBlockList(t, database, refs.ItemAsk, refs.ItemBlockList{ItemID: ask, Indexed: true, Blocks: []refs.ListedBlock{
		{ID: "b1", Type: refs.AskQuestionPart, Hash: itemblocks.Hash("question\nWhich table?\n| a |\n|---|")},
		{ID: "b2", Type: refs.AskOptionPart, Hash: itemblocks.Hash("option\nYes")},
		{ID: "b3", Type: refs.AskOptionPart, Hash: itemblocks.Hash("option\nNo")},
	}})
	if _, err := database.Pool.Exec(t.Context(), `update ask_block_state set body_sha256 = 'of other parts' where ask_id = $1`, ask); err != nil {
		t.Fatal(err)
	}
	requireItemBlockList(t, database, refs.ItemAsk, refs.ItemBlockList{ItemID: ask})
}

// The blocks routes list a comment's or message's current blocks in body order: each block's id,
// type, whole text, reference, and where it stands in the stored body in UTF-16 code units (an
// emoji counts two, as a JavaScript string index does); a comment's revision and each block's
// changed revision and time, which a message has none of. An item owed an index, or indexed from
// another body than it stores, reads indexed false with no blocks, and the read leaves it owed. A
// message is read under GET /api/v1/messages/{id}'s rule: a session reads a direct message's
// blocks only in a conversation it is in, and they have no reference.
func TestTheBlocksRoutesListAnItemsBlocks(t *testing.T) {
	t.Parallel()
	handler, database, direct, reply, _ := testserver.DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Blocks routes", "before")
	read := func(step, path string, human bool) (displaymodel.ItemBlocks, string) {
		t.Helper()
		var response *httptest.ResponseRecorder
		if human {
			response = apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		} else {
			response = apitest.BearerRequest(t, handler, http.MethodGet, path, nil)
		}
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s: status=%d body=%s", step, path, response.Code, response.Body.String())
		}
		return apitest.DecodeBody[displaymodel.ItemBlocks](t, response), response.Body.String()
	}
	requireRead := func(step string, got displaymodel.ItemBlocks, kind, id string, revision *int, indexed bool, blocks string) {
		t.Helper()
		if got.Item.Kind != kind || got.Item.ID != id {
			t.Fatalf("%s: item = %s %s, want %s %s", step, got.Item.Kind, got.Item.ID, kind, id)
		}
		if (got.Revision == nil) != (revision == nil) || (revision != nil && *got.Revision != *revision) {
			t.Fatalf("%s: revision = %s, want %s", step, describeRevision(got.Revision), describeRevision(revision))
		}
		if got.Indexed != indexed || got.Blocks == nil {
			t.Fatalf("%s: indexed = %v with blocks %v, want indexed %v and a list", step, got.Indexed, got.Blocks, indexed)
		}
		if described := apitest.DescribeItemBlocks(got.Blocks); described != blocks {
			t.Fatalf("%s: blocks = %q, want %q", step, described, blocks)
		}
	}

	comment := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "Alpha 😀.\n\nBeta.\n\n- one\n- two"}, "alice")
	commentRef := "dispatch://" + issue.Key + "/comment/" + comment.ID
	created, _ := read("a new comment", "/api/v1/comments/"+comment.ID+"/blocks", true)
	requireRead("a new comment", created, "comment", comment.ID, new(1), true,
		"b1:paragraph:0-9:1:Alpha 😀.:"+commentRef+"#b-b1 | b2:paragraph:11-16:1:Beta.:"+commentRef+"#b-b2 | "+
			"b3:bullet_list:18-29:1:- one\n- two:"+commentRef+"#b-b3")
	if created.Item.Ref != commentRef || created.Item.Parent == nil || created.Item.Parent.ID != issue.Key {
		t.Fatalf("a new comment: item = %#v, want the comment's node under its issue", created.Item)
	}
	for _, block := range created.Blocks {
		if block.ChangedAt == nil || !block.ChangedAt.Equal(comment.CreatedAt) {
			t.Fatalf("a new comment: %s changed at %v, want the comment's created_at %v", block.ID, block.ChangedAt, comment.CreatedAt)
		}
	}
	bearer, _ := read("a bearer", "/api/v1/comments/"+comment.ID+"/blocks", false)
	requireRead("a bearer", bearer, "comment", comment.ID, new(1), true, apitest.DescribeItemBlocks(created.Blocks))

	apitest.RequireEdit(t, "reword", apitest.EditCommentAs(t, handler, comment.ID, "Alpha 😀.\n\nBeta, reworded.\n\n- one\n- two", nil, nil))
	edited, _ := read("after an edit", "/api/v1/comments/"+comment.ID+"/blocks", true)
	requireRead("after an edit", edited, "comment", comment.ID, new(2), true,
		"b1:paragraph:0-9:1:Alpha 😀.:"+commentRef+"#b-b1 | b2:paragraph:11-26:2:Beta, reworded.:"+commentRef+"#b-b2 | "+
			"b3:bullet_list:28-39:1:- one\n- two:"+commentRef+"#b-b3")
	var editedAt time.Time
	if err := database.Pool.QueryRow(context.Background(), `select edited_at from comments where id = $1`, comment.ID).Scan(&editedAt); err != nil {
		t.Fatalf("read the comment's edited_at: %v", err)
	}
	if at := edited.Blocks[1].ChangedAt; at == nil || !at.Equal(editedAt) || !edited.Blocks[0].ChangedAt.Equal(comment.CreatedAt) {
		t.Fatalf("after an edit: b2 changed at %v and b1 at %v, want the edit's %v and the comment's %v", at, edited.Blocks[0].ChangedAt, editedAt, comment.CreatedAt)
	}

	suggestion := apitest.CreateThreadComment(t, handler, issue.Key, map[string]any{"body": "", "suggestion": map[string]string{"replace_with": "after"}}, "alice")
	empty, _ := read("an empty suggestion", "/api/v1/comments/"+suggestion.ID+"/blocks", true)
	requireRead("an empty suggestion", empty, "comment", suggestion.ID, new(1), true, "")

	if malformed := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/7430fab/blocks", nil, "alice"); malformed.Code != http.StatusBadRequest ||
		!strings.Contains(malformed.Body.String(), `"code":"COMMENT_ID_INPUT"`) {
		t.Fatalf("a non-uuid comment id: status=%d body=%s, want 400 COMMENT_ID_INPUT", malformed.Code, malformed.Body.String())
	}
	if missing := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/5a660655-04ad-4ce0-8a9b-93dd03c412b7/blocks", nil, "alice"); missing.Code != http.StatusNotFound {
		t.Fatalf("a missing comment: status=%d body=%s, want 404", missing.Code, missing.Body.String())
	}

	stillOwed := func(step, table, column, id string) {
		t.Helper()
		var owed bool
		if err := database.Pool.QueryRow(context.Background(),
			`select owed_at is not null from `+table+` where `+column+` = $1`, id).Scan(&owed); err != nil || !owed {
			t.Fatalf("%s: owed after the read = %v (%v), want still owed", step, owed, err)
		}
	}
	if _, err := database.Pool.Exec(context.Background(), `update comment_block_state set owed_at = now() where comment_id = $1`, comment.ID); err != nil {
		t.Fatalf("owe the comment an index: %v", err)
	}
	owed, _ := read("an owed comment", "/api/v1/comments/"+comment.ID+"/blocks", true)
	requireRead("an owed comment", owed, "comment", comment.ID, new(2), false, "")
	stillOwed("an owed comment", "comment_block_state", "comment_id", comment.ID)
	if _, err := database.Pool.Exec(context.Background(),
		`update comment_block_state set owed_at = null, body_sha256 = $2 where comment_id = $1`, comment.ID, itemblocks.BodySHA256("another body")); err != nil {
		t.Fatalf("index the comment from another body: %v", err)
	}
	stale, _ := read("a comment indexed from another body", "/api/v1/comments/"+comment.ID+"/blocks", true)
	requireRead("a comment indexed from another body", stale, "comment", comment.ID, new(2), false, "")

	message := apitest.CreateIssueMessage(t, handler, issue.Key, map[string]any{"body": "One 😀.\n\nTwo."}, "alice")
	messageRef := "dispatch://" + issue.Key + "/message/" + message.ID
	onIssue, raw := read("an issue message", "/api/v1/messages/"+message.ID+"/blocks", false)
	requireRead("an issue message", onIssue, "message", message.ID, nil, true,
		"b1:paragraph:0-7:0:One 😀.:"+messageRef+"#b-b1 | b2:paragraph:9-13:0:Two.:"+messageRef+"#b-b2")
	var fields struct {
		Revision json.RawMessage              `json:"revision"`
		Blocks   []map[string]json.RawMessage `json:"blocks"`
	}
	if err := json.Unmarshal([]byte(raw), &fields); err != nil {
		t.Fatalf("an issue message: decode %s: %v", raw, err)
	}
	if fields.Revision != nil || len(fields.Blocks) != 2 {
		t.Fatalf("an issue message: %s, want two blocks and no revision", raw)
	}
	for _, block := range fields.Blocks {
		if _, changed := block["changed_revision"]; changed || block["changed_at"] != nil {
			t.Fatalf("an issue message: %s, want no block's changed revision or time", raw)
		}
	}

	directBlocks := "/api/v1/messages/" + direct.ID + "/blocks"
	const directLayout = "b1:paragraph:0-23:0:Where is the dashboard?:"
	human, raw := read("a human reading a direct message", directBlocks, true)
	requireRead("a human reading a direct message", human, "message", direct.ID, nil, true, directLayout)
	if strings.Contains(raw, `"ref"`) {
		t.Fatalf("a direct message: %s, want no reference anywhere", raw)
	}
	inIt, _ := read("its session", directBlocks+"?session=s1", false)
	requireRead("its session", inIt, "message", direct.ID, nil, true, directLayout)
	if response := reply("On it."); response.Code != http.StatusCreated {
		t.Fatalf("s1's reply: status=%d body=%s", response.Code, response.Body.String())
	}
	if other := apitest.BearerRequest(t, handler, http.MethodGet, directBlocks+"?session=s2", nil); other.Code != http.StatusForbidden ||
		!strings.Contains(other.Body.String(), `"code":"THREAD_FORBIDDEN"`) || strings.Contains(other.Body.String(), "dashboard") {
		t.Fatalf("another session: status=%d body=%s, want 403 THREAD_FORBIDDEN with no text", other.Code, other.Body.String())
	}
	if unnamed := apitest.BearerRequest(t, handler, http.MethodGet, directBlocks, nil); unnamed.Code != http.StatusBadRequest ||
		!strings.Contains(unnamed.Body.String(), `"code":"SESSION_REQUIRED"`) {
		t.Fatalf("a bearer naming no session: status=%d body=%s, want 400 SESSION_REQUIRED", unnamed.Code, unnamed.Body.String())
	}
	if malformed := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/messages/7430fab/blocks?session=s1", nil); malformed.Code != http.StatusBadRequest ||
		!strings.Contains(malformed.Body.String(), `"code":"MESSAGE_ID_INPUT"`) {
		t.Fatalf("a non-uuid message id: status=%d body=%s, want 400 MESSAGE_ID_INPUT", malformed.Code, malformed.Body.String())
	}

	if _, err := database.Pool.Exec(context.Background(), `update message_block_state set owed_at = now() where message_id = $1`, message.ID); err != nil {
		t.Fatalf("owe the message an index: %v", err)
	}
	owedMessage, _ := read("an owed message", "/api/v1/messages/"+message.ID+"/blocks", true)
	requireRead("an owed message", owedMessage, "message", message.ID, nil, false, "")
	stillOwed("an owed message", "message_block_state", "message_id", message.ID)
}

// A direct message has no address, so none of its blocks can be named: the references route
// never reads one, whatever issue key the reference spells, and so never hands a session its text
// or the message's, which GET /api/v1/messages/{id}/blocks reads only to a session in the
// conversation.
func TestADirectMessagesBlockHasNoAddress(t *testing.T) {
	t.Parallel()
	handler, _, direct, _, _ := testserver.DirectConversationFrom(t, "alice")
	for _, key := range []string{"TEST-1", "NONE-9"} {
		reference := "dispatch://" + key + "/message/" + direct.ID + "#b-b1"
		response := apitest.BearerRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(reference), nil)
		if response.Code < http.StatusBadRequest || strings.Contains(response.Body.String(), "dashboard") {
			t.Fatalf("?to=%s: status=%d body=%s, want a refusal that carries none of the direct message's text", reference, response.Code, response.Body.String())
		}
	}
}
