//go:build testhooks

package conversations_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type keptItems struct {
	world    *testserver.AsOfThreadWorld
	database *store.Store
}

func newKeptItems(t *testing.T, project string) keptItems {
	t.Helper()
	world, _ := testserver.NewAsOfThreadWorld(t, project)
	return keptItems{world: world, database: api.ServerDepsForTest(world.Served).Store}
}

func (k keptItems) exec(t *testing.T, statement string, args ...any) {
	t.Helper()
	if _, err := k.database.Pool.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

// indexOutsideAWrite indexes comment as the reconciliation of the block index does.
func (k keptItems) indexOutsideAWrite(t *testing.T, comment string) {
	t.Helper()
	indexed, err := refs.IndexOwedItemBlocks(t.Context(), k.database.Pool.Begin, refs.OwedItemBlock{Kind: refs.ItemComment, ID: comment}, apitest.TestOrigins)
	if err != nil || !indexed {
		t.Fatalf("the block index indexed comment %s = %v (%v), want it indexed", comment, indexed, err)
	}
}

// oweAnIndex leaves comment as an older build's index did, whose sum is not this build's.
func (k keptItems) oweAnIndex(t *testing.T, comment string) {
	t.Helper()
	k.exec(t, `update comment_block_state set body_sha256 = 'the sum of an older build', owed_at = now() where comment_id = $1`, comment)
}

// read is the issue's comments as login reads them out of the list that the server keeps. Each has to be the item that login reads by
// the comment's id, with its deliveries and without them: that read keeps nothing.
func (k keptItems) read(t *testing.T, login, when string) *core.CommentList {
	t.Helper()
	served, issue := k.world.Served, k.world.Issue
	ctx := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, apitest.CommentListOf(issue), nil, login)).Context()
	who, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		t.Fatalf("%s is not admitted", login)
	}
	snapshot, err := k.database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	kit := conversationkit.Of(served.Server)
	basis, err := kit.ReadCommentListBasisOn(ctx, snapshot, core.IssueOwner(issue))
	if err != nil {
		t.Fatal(err)
	}
	list, err := kit.CommentItems(ctx, snapshot, who, core.IssueOwner(issue), "", true, basis, true)
	if err != nil || list == nil {
		t.Fatalf("read the comments of %s as items %s: %v, %v", issue, when, list, err)
	}
	rows, err := snapshot.Query(ctx, `select id::text from comments where issue_key = $1 order by created_at, id`, issue)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(ids)
	found := list.Among(ids)
	for _, deliveries := range []bool{true, false} {
		posts, err := conversations.Of(served.Server).ReadPosts(ctx, snapshot, ids, conversations.PostParts{Trees: true, Deliveries: deliveries})
		if err != nil {
			t.Fatal(err)
		}
		if len(found) != len(list.Rows) || len(found) != len(ids) || len(posts) != len(ids) {
			t.Fatalf("%s, the list keeps %d comments and gives %d of the %d that the issue has, of which %s reads %d by id", when, len(list.Rows), len(found), len(ids), login, len(posts))
		}
		for index, row := range found {
			want, err := json.Marshal(&posts[index].CommentItem)
			if err != nil {
				t.Fatal(err)
			}
			if got := row.AppendItem(nil, deliveries); !bytes.Equal(got, want) {
				t.Errorf("%s, with its deliveries %t, %s reads the kept item\n\t%s\nwant it as read by its id\n\t%s", when, deliveries, login, got, want)
			}
		}
	}
	return list
}

func itemMember(t *testing.T, list *core.CommentList, comment, name string) string {
	t.Helper()
	row := keptRowOf(list, comment)
	if row == nil {
		t.Fatalf("the list keeps no comment %s", comment)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(row.Encoded, &members); err != nil {
		t.Fatal(err)
	}
	return string(members[name])
}

func TestAKeptCommentItemIsWhatItsOwnReadGives(t *testing.T) {
	t.Parallel()
	kept := newKeptItems(t, "KEPTI")
	world := kept.world
	parent := world.Comment(t, map[string]any{"body": "Alpha & <omega>.\n\nBeta."})
	still := world.Comment(t, map[string]any{"body": "A comment that nothing changes."})
	var written, onParent string
	before := kept.read(t, "alice", "before any write")
	for _, step := range []struct {
		write   string
		do      func()
		comment *string
	}{
		{"once a comment was written", func() {
			written = world.Comment(t, map[string]any{"body": "A **second** comment, written after the list was kept."})
		}, &written},
		{"once a reply named a block of the first comment", func() {
			onParent = world.Comment(t, map[string]any{"body": "On beta.", "reply_to": parent, "reply_to_block": "b2"})
		}, &onParent},
		{"once the first comment was edited", func() {
			apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/comments/"+parent, map[string]any{"body": "Alpha & <omega>.\n\nBeta, rewritten."}, "alice")
		}, &parent},
		{"once an edit changed what the reply shows", func() {
			apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/comments/"+parent, map[string]any{"body": "Alpha & <omega>.\n\nBeta, rewritten again."}, "alice")
		}, &onParent},
		{"once the block that the reply names read otherwise and no mark told of it", func() {
			seq := apitest.CommentWatermark(t, kept.database, world.Issue)
			kept.exec(t, `update comment_blocks set excerpt = 'Beta, in other and longer words.' where comment_id = $1 and block_id = 'b2'`, parent)
			if after := apitest.CommentWatermark(t, kept.database, world.Issue); after != seq {
				t.Fatalf("the change of the block moved the watermark from %d to %d; this case needs a change that moves none", seq, after)
			}
		}, &onParent},
		{"once the second comment was resolved", func() {
			apitest.AsOfWrite(t, world.Handler, http.MethodPut, "/api/v2/comments/"+written+"/state", map[string]any{"state": "resolved"}, "alice")
		}, &written},
		{"once the second comment named a session", func() {
			kept.exec(t, `insert into comment_mentions (comment_id, target, delivery, resolved_session_id) values ($1, 'session:s1', 'steer', 's1')`, written)
		}, &written},
		{"once a try to deliver it was made", func() { claimCommentDelivery(t, world.Served, world.Issue, written) }, &written},
		{"once the try failed", func() {
			kept.exec(t, `update comment_deliveries set state = 'failed', error = 'refused', claimed_at = null where comment_id = $1`, written)
		}, &written},
		{"once it was tried again", func() {
			kept.exec(t, `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1, 'session:s1', 2, 'steer', 's1', 'sent')`, written)
		}, &written},
		{"once an index outside a write counted the first comment's words again", func() {
			kept.oweAnIndex(t, parent)
			kept.indexOutsideAWrite(t, parent)
		}, &parent},
		{"once the reply was deleted", func() {
			apitest.AsOfWrite(t, world.Handler, http.MethodDelete, "/api/v2/comments/"+onParent, nil, "alice")
		}, &onParent},
	} {
		step.do()
		world.Settle(t)
		after := kept.read(t, "alice", step.write)
		if row := keptRowOf(after, *step.comment); row == keptRowOf(before, *step.comment) {
			t.Errorf("%s, the list gives the item of %s that it kept before", step.write, *step.comment)
		}
		if row := keptRowOf(after, still); row != keptRowOf(before, still) {
			t.Errorf("%s, the item of a comment that nothing changed was made again", step.write)
		}
		before = after
	}
}

// TestAKeptCommentItemTakesTheRevisionOfItsFirstIndex has a comment as an older build writes one, which no index has counted.
func TestAKeptCommentItemTakesTheRevisionOfItsFirstIndex(t *testing.T) {
	t.Parallel()
	kept := newKeptItems(t, "KEPTF")
	still := kept.world.Comment(t, map[string]any{"body": "A comment that nothing changes."})
	var comment string
	if err := kept.database.Pool.QueryRow(t.Context(), `
		insert into comments (issue_key, author, body) values ($1, '{"kind":"user","id":"alice"}', 'Which colour?') returning id::text`,
		kept.world.Issue).Scan(&comment); err != nil {
		t.Fatal(err)
	}
	before := kept.read(t, "alice", "before the first index")
	if revision := itemMember(t, before, comment, "words_revision"); revision != `"0"` {
		t.Fatalf("before its first index the comment's words are at %s, want \"0\"", revision)
	}
	seq := apitest.CommentWatermark(t, kept.database, kept.world.Issue)
	kept.indexOutsideAWrite(t, comment)
	if after := apitest.CommentWatermark(t, kept.database, kept.world.Issue); after != seq {
		t.Fatalf("the first index moved the watermark from %d to %d; this case needs an index that moves none", seq, after)
	}
	after := kept.read(t, "alice", "after the first index")
	if revision := itemMember(t, after, comment, "words_revision"); revision != `"1"` {
		t.Errorf("after its first index the comment's words are at %s, want \"1\"", revision)
	}
	if keptRowOf(after, still) != keptRowOf(before, still) {
		t.Error("the item of a comment that nothing changed was made again")
	}
}

func TestAKeptCommentItemLosesTheDocumentThatItsReaderMayNoLongerRead(t *testing.T) {
	t.Parallel()
	kept := newKeptItems(t, "KEPTL")
	document := apitest.UploadDocument(t, kept.world.Handler, "/api/v1/issues/"+kept.world.Issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	comment := kept.world.Comment(t, map[string]any{"body": "A remark on the private passage.",
		"anchor": map[string]any{"artifact": document.Artifact.Slug, "quote": "The private passage."}})
	kept.world.Settle(t)
	names := func(login, want, when string) {
		t.Helper()
		if got := itemMember(t, kept.read(t, login, when), comment, "question_document"); got != want {
			t.Errorf("%s, %s's item names the document %s, want %s", when, login, got, want)
		}
	}
	shown := `"` + document.Artifact.ID + `"`
	names("alice", shown, "while everybody reads the document")
	names("bob", shown, "while everybody reads the document")
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor()))
	if err != nil {
		t.Fatal(err)
	}
	apitest.SetScopedDocumentVisibility(t, kept.database, document.Artifact.RefKey, reserved)
	names("bob", "null", "once the document is alice's alone")
	names("alice", shown, "once the document is alice's alone")
	names("bob", "null", "after alice's read")
}

// TestAnIndexOutsideAWriteMarksTheCommentWhoseWordsItCounts has no reply to the comment, so the mark of the replies raises nothing.
func TestAnIndexOutsideAWriteMarksTheCommentWhoseWordsItCounts(t *testing.T) {
	t.Parallel()
	for _, index := range []struct {
		name, project string
		run           func(t *testing.T, kept keptItems, comment string)
	}{
		{"the index that a comment is owed", "MARKO", func(t *testing.T, kept keptItems, comment string) {
			kept.oweAnIndex(t, comment)
			kept.indexOutsideAWrite(t, comment)
		}},
		{"a re-index under this build's grammar", "MARKG", func(t *testing.T, kept keptItems, comment string) {
			kept.exec(t, `update comment_block_state set body_sha256 = 'the sum of an older build' where comment_id = $1`, comment)
			owed := refs.Owed{Queue: refs.RefsFormsOwed, Kind: "comment", ID: comment}
			if err := kept.database.Pool.QueryRow(t.Context(), `insert into refs_forms_owed (kind, id) values ('comment', $1) returning enqueued_at`, comment).Scan(&owed.EnqueuedAt); err != nil {
				t.Fatal(err)
			}
			if indexed, err := refs.ReindexOwed(t.Context(), kept.database.Pool.Begin, owed, apitest.TestOrigins); err != nil || !indexed {
				t.Fatalf("the re-index of comment %s = %v (%v), want it indexed", comment, indexed, err)
			}
		}},
	} {
		t.Run(index.name, func(t *testing.T) {
			t.Parallel()
			kept := newKeptItems(t, index.project)
			comment := kept.world.Comment(t, map[string]any{"body": "Alpha.\n\nBeta."})
			kept.world.Settle(t)
			revision := func() (counted int) {
				t.Helper()
				if err := kept.database.Pool.QueryRow(t.Context(), `select revision from comment_block_state where comment_id = $1`, comment).Scan(&counted); err != nil {
					t.Fatal(err)
				}
				return counted
			}
			target := apitest.CommentListOf(kept.world.Issue)
			counted, seq := revision(), apitest.CommentWatermark(t, kept.database, kept.world.Issue)
			validator := testserver.CommentListValidator(t, kept.world.Handler, target, "GET "+target+" before the index")
			index.run(t, kept, comment)
			if now := revision(); now != counted+1 {
				t.Fatalf("the index left the words at revision %d, want %d", now, counted+1)
			}
			var marked int64
			if err := kept.database.Pool.QueryRow(t.Context(), `select seq from comment_list_marks where comment_id = $1`, comment).Scan(&marked); err != nil {
				t.Fatal(err)
			}
			if raised := apitest.CommentWatermark(t, kept.database, kept.world.Issue); raised != seq+1 || marked != raised {
				t.Errorf("the index raised the list's watermark from %d to %d and the comment is marked at %d, want one raise that marks it", seq, raised, marked)
			}
			testserver.RequireMovedValidator(t, kept.world.Handler, target, validator, index.name)
		})
	}
}

// TestCommentItemsAreThoseOfTheSnapshotThatJudgedTheirReader edits the comment after the snapshot, and then reads the list anew, so that
// the server keeps a list that the snapshot does not know.
func TestCommentItemsAreThoseOfTheSnapshotThatJudgedTheirReader(t *testing.T) {
	t.Parallel()
	kept := newKeptItems(t, "KEPTS")
	comment := kept.world.Comment(t, map[string]any{"body": "Which colour?"})
	kept.world.Settle(t)
	kept.read(t, "alice", "before the edit")
	served, owner := kept.world.Served, core.IssueOwner(kept.world.Issue)
	ctx := testserver.WithAdmittedCaller(t, served, apitest.NewDispatchRequest(t, http.MethodGet, apitest.CommentListOf(kept.world.Issue), nil, "alice")).Context()
	who, _, _ := core.AdmittedCallerIn(ctx)
	kit := conversationkit.Of(served.Server)
	snapshot, err := kept.database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = snapshot.Rollback(ctx) }()
	basis, err := kit.ReadCommentListBasisOn(ctx, snapshot, owner)
	if err != nil {
		t.Fatal(err)
	}
	apitest.AsOfWrite(t, kept.world.Handler, http.MethodPatch, "/api/v2/comments/"+comment, map[string]any{"body": "Which colour, then?"}, "alice")
	list, err := kit.CommentItems(ctx, snapshot, who, owner, "", true, basis, true)
	if err != nil || list == nil {
		t.Fatalf("the items of the snapshot are %v (%v), want the list as it holds it", list, err)
	}
	if body := itemMember(t, list, comment, "body"); body != `"Which colour?"` {
		t.Errorf("in a snapshot from before the edit the comment says %s", body)
	}
	kept.read(t, "alice", "after the edit")
	if list, err := kit.CommentItems(ctx, snapshot, who, owner, "", true, basis, true); err != nil || list != nil {
		t.Errorf("once the server keeps a later list, the items of the snapshot are %v (%v), want none", list, err)
	}
}
