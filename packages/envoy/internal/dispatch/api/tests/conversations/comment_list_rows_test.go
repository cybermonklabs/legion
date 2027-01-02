//go:build testhooks

package conversations_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
	"unsafe"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/attempts"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testwait"
)

var commentListVariants = []apitest.ListReadOptions{{Trees: true, Gzip: true}, {Trees: true}, {Gzip: true}, {}}

func wholeCommentList(t *testing.T, served *api.ServerForTest, who model.Actor, owner core.OwnerForTest, filter string, trees bool) []byte {
	t.Helper()
	ctx := context.Background()
	comments, err := api.ServerLoadOwnerCommentsForTest(served, ctx, api.ServerDepsForTest(served).Store.Pool, core.EveryReaderForTest, who, owner, filter)
	if err != nil {
		t.Fatalf("read the list whole: %v", err)
	}
	reader := api.ServerReadDisplayTreesForTest(served, ctx, trees)
	reads := texttrees.ShapedComments(comments, reader)
	reader.Resolve()
	encoded, _, err := core.EncodeListAnswerForTest(reads, false)
	if err != nil {
		t.Fatalf("encode the list whole: %v", err)
	}
	return encoded
}

func sharesRows(before, after *core.CommentListForTest) bool {
	if before == nil || after == nil {
		return false
	}
	held := make(map[*core.CommentListRowForTest]bool, len(core.CommentListRowsForTest(before)))
	for _, row := range core.CommentListRowsForTest(before) {
		held[row] = true
	}
	for _, row := range core.CommentListRowsForTest(after) {
		if held[row] {
			return true
		}
	}
	return false
}

func commentListCacheHolds(cache *core.CommentListCacheForTest) (held int64, lists, evicted int) {
	core.CommentListCacheMuForTest(cache).Lock()
	defer core.CommentListCacheMuForTest(cache).Unlock()
	return core.CommentListCacheHeldForTest(cache), len(core.CommentListCacheItemsForTest(cache)), core.CommentListCacheEvictedForTest(cache)
}

func requireKeptListAsBuilt(t *testing.T, served *api.ServerForTest, handler http.Handler, issue, write string, fromKept bool) {
	t.Helper()
	target := apitest.CommentListOf(issue)
	for _, variant := range commentListVariants {
		what := fmt.Sprintf("GET %s (trees %t, gzip %t) after %s", target, variant.Trees, variant.Gzip, write)
		key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: issue, Trees: variant.Trees})
		before := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), key)
		kept := testserver.CommentListBody(t, testserver.ListRead(t, handler, target, variant), what)
		if variant.Gzip {
			switch shared := sharesRows(before, core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), key)); {
			case fromKept && !shared:
				t.Fatalf("%s was not built from the list the server kept", what)
			case !fromKept && shared:
				t.Fatalf("%s was not built whole", what)
			}
		}
		if whole := wholeCommentList(t, served, apitest.PrivateNodeAuthor(), core.IssueOwnerForTest(issue), "", variant.Trees); !bytes.Equal(kept, whole) {
			t.Fatalf("%s answers other bytes than the list read whole:\n\tkept:  %s\n\twhole: %s",
				what, abbreviate(kept), abbreviate(whole))
		}
	}
}

func requireBrowserListBuilt(t *testing.T, world *testserver.AsOfThreadWorld, what string, fromKept bool) {
	t.Helper()
	target := apitest.CommentListOf(world.Issue)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: world.Issue, Trees: true})
	before := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(world.Served)), key)
	read := testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, target, apitest.BrowserListRead), "GET "+target+" "+what)
	switch shared := sharesRows(before, core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(world.Served)), key)); {
	case fromKept && !shared:
		t.Fatalf("GET %s %s was not built from the list the server kept", target, what)
	case !fromKept && shared:
		t.Fatalf("GET %s %s was not built whole", target, what)
	}
	if whole := wholeCommentList(t, world.Served, apitest.PrivateNodeAuthor(), core.IssueOwnerForTest(world.Issue), "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s %s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			target, what, abbreviate(read), abbreviate(whole))
	}
}

func claimCommentDelivery(t *testing.T, served *api.ServerForTest, comment string) {
	t.Helper()
	ctx := context.Background()
	tx, err := api.ServerBeginForTest(served, ctx)
	if err != nil {
		t.Fatalf("open the claim's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := attempts.OpenNext(ctx, tx, attempts.Next{
		PostID: comment, Target: "session:s1", Delivery: "steer", RequestedBy: model.Actor{Kind: "user", ID: "alice"},
	}); err != nil {
		t.Fatalf("claim the delivery attempt: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the claim: %v", err)
	}
}

func abbreviate(answer []byte) string {
	if len(answer) > 600 {
		return string(answer[:600]) + "…"
	}
	return string(answer)
}

// Every write a comment list shows is read by the next build from the kept list: each kind of
// write raises the mark of the comment it writes (migration 20261213074229), and a write that
// raised none would leave the kept row stale, so that build would answer other bytes than the
// whole one. The reply to a block shows the block's text, which a write of the post holding the
// block changes with no write of the reply, so every build reads that block again. The texts hold
// characters the list's encoder escapes, which an encoder of the kept rows that wrote them as they
// are would not. The watermark's table truncated, as a restore truncates it, gives it new storage
// (CommentListStamp), so the next read builds the list whole.
func TestAKeptCommentListAnswersWhatTheWholeBuildAnswers(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "KEPTL")
	handler, served := world.Handler, world.Served
	database := api.ServerDepsForTest(served).Store
	target := apitest.CommentListOf(world.Issue)
	parent := world.Comment(t, map[string]any{"body": "Alpha & <omega>.\n\nBeta."})
	ask := apitest.DecodeBody[model.Ask](t, apitest.AsOfSessionWrite(t, handler, http.MethodPost, "/api/v1/issues/"+world.Issue+"/asks", map[string]any{
		"question": "Which day do we ship?\n\nThe second paragraph of the question.",
		"options":  []map[string]string{{"label": "Monday"}, {"label": "Tuesday"}},
	})).ID
	world.Settle(t)
	for _, variant := range commentListVariants {
		testserver.CommentListBody(t, testserver.ListRead(t, handler, target, variant), "GET "+target+" before any write")
	}

	var written, onParent string
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		if _, err := database.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	steps := []struct {
		write string
		do    func()
		whole bool
	}{
		{write: "a comment was written", do: func() {
			written = world.Comment(t, map[string]any{"body": "A **second** comment, written after the list was kept."})
		}},
		{write: "a reply named a block of the first comment", do: func() {
			onParent = world.Comment(t, map[string]any{"body": "On beta.", "reply_to": parent, "reply_to_block": "b2"})
		}},
		{write: "the first comment was edited, which rewrites the block its reply shows and writes no row of the reply", do: func() {
			apitest.AsOfWrite(t, handler, http.MethodPatch, "/api/v2/comments/"+parent, map[string]any{"body": "Alpha & <omega>.\n\nBeta, rewritten."}, "alice")
		}},
		{write: "a reply named a part of the ask", do: func() {
			world.Comment(t, map[string]any{"body": "Monday works.", "ask_id": ask, "reply_to_block": "b2"})
		}},
		{write: "the ask was reworded, which rewrites the part its reply shows", do: func() {
			apitest.AsOfSessionWrite(t, handler, http.MethodPatch, "/api/v1/asks/"+ask, map[string]any{
				"question": "Which day do we ship?\n\nThe second paragraph, reworded.",
			})
		}},
		{write: "the second comment was resolved", do: func() {
			apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v2/comments/"+written+"/state", map[string]any{"state": "resolved"}, "alice")
		}},
		{write: "the second comment was reopened, which moves the mark at the kept watermark", do: func() {
			apitest.AsOfWrite(t, handler, http.MethodPut, "/api/v2/comments/"+written+"/state", map[string]any{"state": "open"}, "alice")
		}},
		{write: "a mention row was written", do: func() {
			exec(`insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
				values ($1, 'session:s1', 'steer', 's1')`, written)
		}},
		{write: "a delivery attempt was claimed", do: func() { claimCommentDelivery(t, served, written) }},
		{write: "the delivery attempt failed", do: func() {
			exec(`update comment_deliveries set state = 'failed', error = 'refused', claimed_at = null where comment_id = $1`, written)
		}},
		{write: "the session took the post and promised a write receipt", do: func() {
			exec(`update comment_deliveries set session_id = 's1', accepted_at = now(), accepted_as = $2, write_receipt = $3, write_receipt_at = now(),
				write_receipt_promised_at = now() where comment_id = $1`, written, conversations.AcceptedAsUserTurn, model.WriteReceiptPending)
		}},
		{write: "the session's write receipt came, which writes no other column", do: func() {
			exec(`update comment_deliveries set write_receipt = $2, write_receipt_at = now() where comment_id = $1`, written, model.WriteReceiptWritten)
		}},
		{write: "the delivery attempt was removed", do: func() { exec(`delete from comment_deliveries where comment_id = $1`, written) }},
		{write: "the mention row was removed", do: func() { exec(`delete from comment_mentions where comment_id = $1`, written) }},
		{write: "the reply to the block was deleted by its author", do: func() {
			apitest.AsOfWrite(t, handler, http.MethodDelete, "/api/v2/comments/"+onParent, nil, "alice")
		}},
		{write: "the second comment's row was deleted", do: func() { exec(`delete from comments where id = $1`, written) }},
		{write: "the list's watermark started again and a comment was written", do: func() {
			exec(`truncate table comment_watermarks`)
			world.Comment(t, map[string]any{"body": "A comment written once the watermark started again."})
		}, whole: true},
		{write: "a comment was written after the list was built whole", do: func() {
			world.Comment(t, map[string]any{"body": "A comment written after the whole build."})
		}},
	}
	for _, step := range steps {
		step.do()
		world.Settle(t)
		requireKeptListAsBuilt(t, served, handler, world.Issue, step.write, !step.whole)
	}
}

func keptRowOf(list *core.CommentListForTest, id string) *core.CommentListRowForTest {
	if list == nil {
		return nil
	}
	for _, row := range core.CommentListRowsForTest(list) {
		if core.CommentListRowIdForTest(row) == id {
			return row
		}
	}
	return nil
}

func questionDocumentOf(t *testing.T, answer []byte, id, what string) string {
	t.Helper()
	var rows []map[string]json.RawMessage
	if err := json.Unmarshal(answer, &rows); err != nil {
		t.Fatalf("%s: decode the list: %v", what, err)
	}
	for _, row := range rows {
		var rowID string
		if err := json.Unmarshal(row["id"], &rowID); err != nil || rowID != id {
			continue
		}
		member, named := row["question_document"]
		if !named {
			return "absent"
		}
		var document *string
		if err := json.Unmarshal(member, &document); err != nil {
			t.Fatalf("%s: decode the question_document of comment %s: %v", what, id, err)
		}
		if document == nil {
			return "null"
		}
		return *document
	}
	t.Fatalf("%s holds no row of comment %s", what, id)
	return ""
}

func TestAKeptCommentListAnswersEachReaderTheDocumentsTheReaderResolvesAgainst(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "KEPTR")
	handler, served := world.Handler, world.Served
	private := apitest.UploadDocument(t, handler, "/api/v1/issues/"+world.Issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	onPrivate := world.Comment(t, map[string]any{"body": "A remark on the private passage.",
		"anchor": map[string]any{"artifact": private.Artifact.Slug, "quote": "The private passage."}})
	onIssue := world.Comment(t, map[string]any{"body": "A remark on the issue."})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	apitest.SetScopedDocumentVisibility(t, api.ServerDepsForTest(served).Store, private.Artifact.RefKey, reserved)
	world.Settle(t)

	target := apitest.CommentListOf(world.Issue)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: world.Issue, Trees: true})
	readers := map[string]model.Actor{"alice": apitest.PrivateNodeAuthor(), "bob": apitest.PrivateNodeReader()}
	onIssueNames := ""
	read := func(login, want, when string) *core.CommentListForTest {
		t.Helper()
		what := fmt.Sprintf("%s's read of %s %s", login, target, when)
		(*api.ServerListAnswersForTest(served)) = requestkit.NewListAnswerCacheForTest(requestkit.ListAnswerCacheBytesForTest)
		answer := testserver.CommentListBody(t, testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: login, Trees: true, Gzip: true}), what)
		if whole := wholeCommentList(t, served, readers[login], core.IssueOwnerForTest(world.Issue), "", true); !bytes.Equal(answer, whole) {
			t.Fatalf("%s answers other bytes than the list read whole for %s:\n\tread:  %s\n\twhole: %s",
				what, login, abbreviate(answer), abbreviate(whole))
		}
		if got := questionDocumentOf(t, answer, onPrivate, what); got != want {
			t.Fatalf("%s names %s for the comment on the reserved document, want %s", what, got, want)
		}
		got := questionDocumentOf(t, answer, onIssue, what)
		if onIssueNames == "" {
			onIssueNames = got
		}
		if got != onIssueNames || got == "absent" {
			t.Fatalf("%s names %s for the comment on the issue, want %s, as the first read named it", what, got, onIssueNames)
		}
		kept := core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(served)), key)
		if kept == nil {
			t.Fatalf("%s kept no list", what)
		}
		return kept
	}
	requireBuiltFrom := func(before, after *core.CommentListForTest, what string) {
		t.Helper()
		if keptRowOf(after, onIssue) != keptRowOf(before, onIssue) {
			t.Fatalf("%s was not built from the list kept before it: the row of the comment on the issue was made again", what)
		}
		if keptRowOf(after, onPrivate) == keptRowOf(before, onPrivate) {
			t.Fatalf("%s answered the row of the comment on the reserved document that the read before it kept", what)
		}
	}
	first := read("alice", private.Artifact.ID, "first")
	second := read("bob", "null", "after alice's")
	requireBuiltFrom(first, second, "bob's read after alice's")
	third := read("alice", private.Artifact.ID, "after bob's")
	requireBuiltFrom(second, third, "alice's read after bob's")
	fourth := read("bob", "null", "after alice's second")
	requireBuiltFrom(third, fourth, "bob's read after alice's second")

	apitest.SetScopedDocumentVisibility(t, api.ServerDepsForTest(served).Store, private.Artifact.RefKey, graphstore.VisibilityProject)
	opened := read("bob", private.Artifact.ID, "once the document opened to him")
	requireBuiltFrom(fourth, opened, "bob's read once the document opened to him")
}

func freezeCommentListRows(t *testing.T, served *api.ServerForTest) {
	t.Helper()
	ctx := context.Background()
	testwait.Until(t, "every row of comment_list_marks and comment_watermarks frozen", func() (int64, bool) {
		if _, err := api.ServerDepsForTest(served).Store.Pool.Exec(ctx, `vacuum (freeze) comment_list_marks, comment_watermarks`); err != nil {
			t.Fatalf("freeze the comment lists' rows: %v", err)
		}
		var unfrozen int64
		if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(ctx, `
			select (select count(*) from comment_list_marks m, pg_class c
			        where c.oid = 'comment_list_marks'::regclass and age(m.xmin) <= age(c.relfrozenxid))
			     + (select count(*) from comment_watermarks w, pg_class c
			        where c.oid = 'comment_watermarks'::regclass and age(w.xmin) <= age(c.relfrozenxid))
		`).Scan(&unfrozen); err != nil {
			t.Fatalf("count the comment lists' rows not frozen: %v", err)
		}
		return unfrozen, unfrozen == 0
	})
}

// VACUUM FREEZE leaves the xmin a read of a row answers as it was: since PostgreSQL 9.4 a frozen
// row keeps the id of the transaction that wrote it, and a bit of its header says it is frozen,
// and a plain VACUUM gives a table no new storage. So a list whose marks and watermark were frozen
// between a read and the next write still finds the mark at the new watermark under the
// transaction that raised it (commentList.continuedBy), and builds from the kept list.
func TestAKeptCommentListBuildsFromItsMarksOnceTheirRowsAreFrozen(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "FROZE")
	world.Comment(t, map[string]any{"body": "The first comment."})
	world.Settle(t)
	requireBrowserListBuilt(t, world, "at the first read", false)
	world.Comment(t, map[string]any{"body": "The second comment, <read> & kept."})
	world.Settle(t)
	requireBrowserListBuilt(t, world, "after a comment was written", true)

	freezeCommentListRows(t, world.Served)
	third := world.Comment(t, map[string]any{"body": "The third comment."})
	world.Settle(t)
	requireBrowserListBuilt(t, world, "after the rows were frozen and a comment was written", true)
	freezeCommentListRows(t, world.Served)
	claimCommentDelivery(t, world.Served, third)
	world.Settle(t)
	requireBrowserListBuilt(t, world, "after the rows were frozen and the newest comment was written again", true)
}

type restoredCommentList struct {
	target     string
	owner      core.OwnerForTest
	column     string
	columnType string
	value      string
	owners     string
	ownerKey   string
	comment    func(body string) string
}

func newRestoredCommentList(t *testing.T, project string, document bool) (*testserver.AsOfThreadWorld, restoredCommentList) {
	t.Helper()
	world, _ := testserver.NewAsOfThreadWorld(t, project)
	if !document {
		return world, restoredCommentList{
			target: apitest.CommentListOf(world.Issue), owner: core.IssueOwnerForTest(world.Issue), column: "issue_key", columnType: "text", value: world.Issue,
			owners: "issues", ownerKey: "key",
			comment: func(body string) string { return world.Comment(t, map[string]any{"body": body}) },
		}
	}
	id := apitest.DecodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/projects/"+project+"/artifacts",
		map[string]string{"name": "notes.md", "content": "# Notes\n\nThe notes.\n"}, "alice")).Artifact.ID
	return world, restoredCommentList{
		target: "/api/v1/artifacts/" + id + "/comments", owner: core.OwnerForTest{ArtifactID: &id}, column: "artifact_id", columnType: "uuid", value: id,
		owners: "artifacts", ownerKey: "id",
		comment: func(body string) string {
			return apitest.DecodeBody[model.Comment](t, apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+id+"/comments",
				map[string]any{"body": body}, "alice")).ID
		},
	}
}

type commentListHistory struct {
	watermark int64
	marked    []string
	seqs      []int64
	lastSeq   int64
}

func readCommentListHistory(t *testing.T, served *api.ServerForTest, list restoredCommentList) commentListHistory {
	t.Helper()
	var history commentListHistory
	if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(context.Background(), `
		select coalesce((select seq from comment_watermarks where `+list.column+` = $1), 0),
		       coalesce((select array_agg(comment_id::text order by seq) from comment_list_marks where `+list.column+` = $1), '{}'),
		       coalesce((select array_agg(seq order by seq) from comment_list_marks where `+list.column+` = $1), '{}'),
		       (select last_seq from `+list.owners+` where `+list.ownerKey+` = $1)
	`, list.value).Scan(&history.watermark, &history.marked, &history.seqs, &history.lastSeq); err != nil {
		t.Fatalf("read the history of %s: %v", list.target, err)
	}
	return history
}

func restoreCommentList(t *testing.T, served *api.ServerForTest, list restoredCommentList, history commentListHistory, gone []string,
	also ...func(exec func(statement string, args ...any))) {
	t.Helper()
	ctx := context.Background()
	tx, err := api.ServerDepsForTest(served).Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the restore of %s: %v", list.target, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("restore %s: %s: %v", list.target, statement, err)
		}
	}
	exec(`set local session_replication_role = replica`)
	for _, trigger := range commentListTriggers {
		exec(`alter table ` + trigger.table + ` disable trigger ` + trigger.name)
	}
	exec(`delete from comments where id = any($1::uuid[])`, gone)
	exec(`create temporary table dumped_watermarks on commit drop as select * from comment_watermarks`)
	exec(`create temporary table dumped_marks on commit drop as select * from comment_list_marks`)
	exec(`truncate comment_watermarks, comment_list_marks`)
	exec(`insert into comment_watermarks select * from dumped_watermarks`)
	exec(`insert into comment_list_marks select * from dumped_marks`)
	exec(`delete from comment_list_marks where `+list.column+` = $1 and seq > $2`, list.value, history.watermark)
	exec(`insert into comment_list_marks (`+list.column+`, comment_id, seq)
		select $1::`+list.columnType+`, h.comment_id, h.seq from unnest($2::uuid[], $3::bigint[]) as h(comment_id, seq)
		where not exists (select 1 from comment_list_marks m where m.`+list.column+` = $1::`+list.columnType+` and m.comment_id = h.comment_id)`,
		list.value, history.marked, history.seqs)
	exec(`update comment_watermarks set seq = $2 where `+list.column+` = $1`, list.value, history.watermark)
	for _, write := range also {
		write(exec)
	}
	for _, trigger := range commentListTriggers {
		exec(`alter table ` + trigger.table + ` enable always trigger ` + trigger.name)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the restore of %s: %v", list.target, err)
	}
}

var commentListTriggers = []struct{ table, name string }{
	{"comments", "comments_watermark"},
	{"comment_mentions", "comment_mentions_watermark"},
	{"comment_deliveries", "comment_deliveries_watermark"},
	{"comment_watermarks", "comment_watermarks_guard"},
	{"comment_list_marks", "comment_list_marks_guard"},
	{"comments", "comments_scope_marks"},
	{"asks", "asks_scope_marks"},
	{"artifacts", "artifacts_scope_marks"},
	{"graph_nodes", "graph_nodes_scope_marks_insert"},
	{"graph_nodes", "graph_nodes_scope_marks_delete"},
	{"graph_nodes", "graph_nodes_scope_marks_update"},
}

func restoreEvents(list restoredCommentList, history commentListHistory) func(exec func(statement string, args ...any)) {
	return func(exec func(statement string, args ...any)) {
		exec(`delete from events where `+list.column+` = $1 and seq > $2`, list.value, history.lastSeq)
		exec(`update `+list.owners+` set last_seq = $2 where `+list.ownerKey+` = $1`, list.value, history.lastSeq)
	}
}

func requireListAsReadWhole(t *testing.T, world *testserver.AsOfThreadWorld, list restoredCommentList, when string) {
	t.Helper()
	read := testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" "+when)
	if whole := wholeCommentList(t, world.Served, apitest.PrivateNodeAuthor(), list.owner, "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s %s answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			list.target, when, abbreviate(read), abbreviate(whole))
	}
}

// A database restored under a running server takes a list's history back, and the writes since
// raise its watermark again, up to the kept one or past it: their marks then sit at or below the
// kept watermark, where a build from the kept list does not look. The restore gave the list's
// tables new storage (CommentListStamp), so the next read builds the list whole and answers what
// the database holds, on an issue's list and on a project document's.
func TestAKeptCommentListAnswersTheRestoredDatabaseOnceWritesCatchUp(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		for _, writesAfter := range []int{3, 5} {
			kind := "an issue's list"
			if document {
				kind = "a document's list"
			}
			t.Run(fmt.Sprintf("%s, %d writes after the restore", kind, writesAfter), func(t *testing.T) {
				t.Parallel()
				world, list := newRestoredCommentList(t, "RESTO", document)
				served := world.Served
				list.comment("Written before the list was kept.")
				world.Settle(t)
				testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" before the restore")
				history := readCommentListHistory(t, served, list)
				var gone []string
				for n := range 3 {
					gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
				}
				world.Settle(t)
				testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" after the writes the restore takes back")
				kept := readCommentListHistory(t, served, list).watermark

				restoreCommentList(t, served, list, history, gone)
				for n := range writesAfter {
					list.comment(fmt.Sprintf("Written after the restore, %d.", n))
				}
				world.Settle(t)
				switch now := readCommentListHistory(t, served, list).watermark; {
				case writesAfter == 3 && now != kept:
					t.Fatalf("three writes after the restore raised the watermark to %d, want the %d the list was kept at, which this case is about", now, kept)
				case writesAfter == 5 && now <= kept:
					t.Fatalf("five writes after the restore raised the watermark to %d, want past the %d the list was kept at, which this case is about", now, kept)
				}
				requireListAsReadWhole(t, world, list, "after the restore")
			})
		}
	}
}

// The writes after a restore can bring both counters an issue's list validator stands on, its
// watermark and the issue's last_seq, to the values a kept answer was read at, with other
// comments. The storage the restore rewrote is hashed beside them (CommentListETag), so the
// validator given before the restore is not answered 304, and the answer kept under it is not
// written: the read answers what the database holds.
func TestARestoreThatBringsACommentListsCountersBackAnswersNoValidatorOrAnswerGivenBeforeIt(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "RESTE", false)
	served := world.Served
	list.comment("Written before the list was kept.")
	world.Settle(t)
	testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" before the restore")
	history := readCommentListHistory(t, served, list)
	var gone []string
	for n := range 3 {
		gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
	}
	world.Settle(t)
	etag := apitest.ListETagOf(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" before the restore")
	before := readCommentListHistory(t, served, list)

	restoreCommentList(t, served, list, history, gone, restoreEvents(list, history))
	for n := range 3 {
		list.comment(fmt.Sprintf("Written after the restore, %d.", n))
	}
	world.Settle(t)
	if after := readCommentListHistory(t, served, list); after.watermark != before.watermark || after.lastSeq != before.lastSeq {
		t.Fatalf("the writes after the restore brought the watermark to %d and last_seq to %d, want the %d and %d the kept answer was read at, which this case is about",
			after.watermark, after.lastSeq, before.watermark, before.lastSeq)
	}

	revalidated := testserver.ListRead(t, world.Handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag})
	if revalidated.Code == http.StatusNotModified {
		t.Fatalf("GET %s with the validator given before the restore was answered 304 after it", list.target)
	}
	read := testserver.CommentListBody(t, revalidated, "GET "+list.target+" with the validator given before the restore")
	if whole := wholeCommentList(t, served, apitest.PrivateNodeAuthor(), list.owner, "", true); !bytes.Equal(read, whole) {
		t.Fatalf("GET %s with the validator given before the restore answers other bytes than the list read whole:\n\tread:  %s\n\twhole: %s",
			list.target, abbreviate(read), abbreviate(whole))
	}
	requireListAsReadWhole(t, world, list, "after the restore")
}

// The /api/v2 reads of a comment list, a page of an issue's and of a document's, hash the
// watermark's stamp beside the two counters too (issueCommentsV2ETag, artifactCommentsV2ETag). So
// a restore whose writes bring both counters back to the values a page was read at is answered
// the page the database holds, not a 304 and not the page kept under the validator given before it.
func TestARestoreThatBringsACommentListsCountersBackChangesItsV2Validator(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		kind := "an issue's page"
		if document {
			kind = "a document's page"
		}
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "RESTV", document)
			served := world.Served
			target := "/api/v2" + strings.TrimPrefix(list.target, "/api/v1")
			list.comment("Written before the page was read.")
			world.Settle(t)
			history := readCommentListHistory(t, served, list)
			var gone []string
			for n := range 3 {
				gone = append(gone, list.comment(fmt.Sprintf("Written before the restore, %d.", n)))
			}
			world.Settle(t)
			etag := apitest.ListETagOf(t, testserver.ListRead(t, world.Handler, target, apitest.ListReadOptions{}), "GET "+target+" before the restore")
			before := readCommentListHistory(t, served, list)

			restoreCommentList(t, served, list, history, gone, restoreEvents(list, history))
			for n := range 3 {
				list.comment(fmt.Sprintf("Written after the restore, %d.", n))
			}
			world.Settle(t)
			if after := readCommentListHistory(t, served, list); after.watermark != before.watermark || after.lastSeq != before.lastSeq {
				t.Fatalf("the writes after the restore brought the watermark to %d and last_seq to %d, want the %d and %d the page was read at, which this case is about",
					after.watermark, after.lastSeq, before.watermark, before.lastSeq)
			}

			revalidated := testserver.ListRead(t, world.Handler, target, apitest.ListReadOptions{Etag: etag})
			if revalidated.Code != http.StatusOK {
				t.Fatalf("GET %s with the validator given before the restore: status=%d body=%s, want 200", target, revalidated.Code, revalidated.Body.String())
			}
			var listed core.PageForTest[struct {
				ID string `json:"id"`
			}]
			if err := json.Unmarshal(revalidated.Body.Bytes(), &listed); err != nil {
				t.Fatalf("decode GET %s: %v", target, err)
			}
			read := make([]string, len(listed.Items))
			for index, comment := range listed.Items {
				read[index] = comment.ID
			}
			var stored []string
			if err := api.ServerDepsForTest(served).Store.Pool.QueryRow(context.Background(), `
				select coalesce(array_agg(id::text order by created_at, id), '{}') from comments where `+list.column+` = $1
			`, list.value).Scan(&stored); err != nil {
				t.Fatalf("read the comments of %s: %v", list.target, err)
			}
			if !slices.Equal(read, stored) {
				t.Fatalf("GET %s after the restore lists the comments %v, want the %v the database holds", target, read, stored)
			}
		})
	}
}

func plainExec(t *testing.T, served *api.ServerForTest, statement string, args ...any) {
	t.Helper()
	if _, err := api.ServerDepsForTest(served).Store.Pool.Exec(context.Background(), statement, args...); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
}

func execAs(served *api.ServerForTest, role, statement string, args ...any) error {
	ctx := context.Background()
	tx, err := api.ServerDepsForTest(served).Store.Pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select set_config('session_replication_role', $1, true)`, role); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, statement, args...); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// A kept list reads only the comments marked past its watermark, so a watermark set back, or a
// mark deleted, lowered or moved, would hide writes from it (migration 20261213074229's guards).
// Each such write in plain SQL is refused, in an ordinary session and under
// session_replication_role = replica alike, since the guards fire in every session, and the
// triggers' own writes still raise both.
func TestTheCommentListGuardsRefuseARewindADeleteAndAMove(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "GUARD", false)
	written := list.comment("A comment with a mark.")
	world.Settle(t)
	before := readCommentListHistory(t, world.Served, list)
	for _, role := range []string{"origin", "replica"} {
		for _, statement := range []string{
			`update comment_watermarks set seq = seq - 1 where issue_key = $1`,
			`update comment_watermarks set seq = seq where issue_key = $1`,
			`update comment_watermarks set issue_key = issue_key || '-moved', seq = seq + 1 where issue_key = $1`,
			`delete from comment_watermarks where issue_key = $1`,
			`update comment_list_marks set seq = seq - 1 where issue_key = $1`,
			`update comment_list_marks set comment_id = gen_random_uuid(), seq = seq + 1 where issue_key = $1`,
			`delete from comment_list_marks where issue_key = $1`,
		} {
			err := execAs(world.Served, role, statement, world.Issue)
			if !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
				t.Errorf("%s, session_replication_role %s: %v, want the guard's refusal", statement, role, err)
			}
		}
	}
	apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/comments/"+written, map[string]any{"body": "Edited after the refused writes."}, "alice")
	world.Settle(t)
	after := readCommentListHistory(t, world.Served, list)
	newest := len(after.marked) - 1
	if after.watermark <= before.watermark || newest < 0 || after.marked[newest] != written || after.seqs[newest] != after.watermark {
		t.Fatalf("after an edit the watermark is %d (was %d) and the marks %v at %v, want the watermark raised and %s marked at it",
			after.watermark, before.watermark, after.marked, after.seqs, written)
	}
}

// A delete under ALTER TABLE ... DISABLE TRIGGER raises no watermark and marks nothing, as a
// restore that loads with --disable-triggers writes. Disabling the trigger writes its catalogue
// row again, which the lists' stamp reads (commentListStorageSQL), so a read after it is enabled
// again as the migration made it builds the list whole and answers without the deleted comment.
// While the trigger stays disabled, writes move nothing the stamp holds, so no storage stands then
// (CommentListStamp.settle): a second delete in that state still gets the whole list, never a 304
// to the validator before it.
func TestAKeptCommentListSeesADeleteUnderADisabledTrigger(t *testing.T) {
	t.Parallel()
	for _, enabled := range []bool{false, true} {
		t.Run(fmt.Sprintf("the trigger enabled again before the read=%t", enabled), func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "DISAB", false)
			list.comment("Kept.")
			gone := list.comment("Deleted while the trigger is off.")
			later := list.comment("Deleted later while the trigger is still off.")
			world.Settle(t)
			requireListAsReadWhole(t, world, list, "before the delete")
			etag := apitest.ListETagOf(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" before the delete")
			plainExec(t, world.Served, `alter table comments disable trigger comments_watermark`)
			plainExec(t, world.Served, `delete from comments where id = $1`, gone)
			if enabled {
				plainExec(t, world.Served, `alter table comments enable always trigger comments_watermark`)
			}
			revalidated := testserver.ListRead(t, world.Handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag})
			if revalidated.Code == http.StatusNotModified {
				t.Fatalf("GET %s with the validator given before the delete was answered 304", list.target)
			}
			requireListAsReadWhole(t, world, list, "after the delete")
			if enabled {
				return
			}
			etag = apitest.ListETagOf(t, revalidated, "GET "+list.target+" while the trigger is disabled")
			plainExec(t, world.Served, `delete from comments where id = $1`, later)
			if again := testserver.ListRead(t, world.Handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag}); again.Code == http.StatusNotModified {
				t.Fatalf("GET %s with the validator given while the trigger was disabled was answered 304 after another delete", list.target)
			}
			requireListAsReadWhole(t, world, list, "after another delete while the trigger is disabled")
		})
	}
}

// A trigger the lists' stamp expects that is missing, or that fires in ordinary sessions only as a
// data-only restore with --disable-triggers leaves it (ENABLE TRIGGER ALL), leaves the stamp no
// storage, and writes may then move no watermark (CommentListStamp.settle): every read builds the
// list whole, under a validator no other read is given, and neither the list nor its answer is
// kept for a read that could not take them. In each state a comment is then deleted and another
// edited under session_replication_role = replica, which the second state's trigger passes, and
// the read after them answers the database's rows.
func TestACommentListWithATriggerMissingOrNotAlwaysOnBuildsEveryReadWhole(t *testing.T) {
	t.Parallel()
	for _, state := range []struct{ name, statement string }{
		{"a trigger missing", `drop trigger comment_list_marks_guard on comment_list_marks`},
		{"a trigger firing in ordinary sessions only", `alter table comments enable trigger comments_watermark`},
	} {
		t.Run(state.name, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "NOTRG", false)
			list.comment("A comment.")
			gone := list.comment("Deleted under the replica role.")
			edited := list.comment("Edited under the replica role.")
			world.Settle(t)
			plainExec(t, world.Served, state.statement)
			etag := apitest.ListETagOf(t, testserver.ListRead(t, world.Handler, list.target, apitest.BrowserListRead), "GET "+list.target+" in that state")
			if err := execAs(world.Served, "replica", `delete from comments where id = $1`, gone); err != nil {
				t.Fatalf("delete a comment under the replica role: %v", err)
			}
			if err := execAs(world.Served, "replica", `update comments set body = 'Changed under the replica role.' where id = $1`, edited); err != nil {
				t.Fatalf("edit a comment under the replica role: %v", err)
			}
			again := testserver.ListRead(t, world.Handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag})
			if again.Code != http.StatusOK {
				t.Fatalf("GET %s with the validator just given: status=%d, want 200 in that state", list.target, again.Code)
			}
			if next := apitest.ListETagOf(t, again, "GET "+list.target+" again"); next == etag {
				t.Fatalf("GET %s gave the validator %s twice in that state", list.target, etag)
			}
			requireListAsReadWhole(t, world, list, "in that state")
			testserver.CommentListBody(t, testserver.ListRead(t, world.Handler, list.target, apitest.ListReadOptions{Trees: true}), "GET "+list.target+" plain")
			if core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(world.Served)), *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: list.value, Trees: true})) != nil {
				t.Fatalf("the server kept the list of %s, read in that state", list.target)
			}
			if held := (*api.ServerListAnswersForTest(world.Served)).Held(); held != 0 {
				t.Fatalf("the server kept %d bytes of list answers read in that state", held)
			}
		})
	}
}

// The marking triggers and the guards fire under session_replication_role = replica too, on tables
// whose storage stays as it was. In the first sequence, three comments are deleted there, then their
// marks' delete and a rewind of the watermark are refused, and five comments are posted through the
// server; in the second, a delete and an edit there are the only writes. Each read after them builds
// from the kept list and answers the rows the database holds.
func TestAKeptCommentListSeesWritesUnderTheReplicaRole(t *testing.T) {
	t.Parallel()
	for _, sequence := range []struct {
		name  string
		alone bool
	}{{"deletes, a refused rewind, then posts", false}, {"a delete and an edit alone", true}} {
		t.Run(sequence.name, func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "REPLI", false)
			list.comment("Kept.")
			before := readCommentListHistory(t, world.Served, list).watermark
			var written []string
			for n := range 3 {
				written = append(written, list.comment(fmt.Sprintf("Written before the replica-role writes, %d.", n)))
			}
			world.Settle(t)
			requireBrowserListBuilt(t, world, "before the replica-role writes", false)
			replica := func(what, statement string, args ...any) error {
				err := execAs(world.Served, "replica", statement, args...)
				if err != nil && !store.ReadSQLState(err).Is(pgerrcode.RaiseException) {
					t.Fatalf("%s under the replica role: %v", what, err)
				}
				return err
			}
			if sequence.alone {
				if replica("delete a comment", `delete from comments where id = $1`, written[0]) != nil ||
					replica("edit a comment", `update comments set body = 'Changed under the replica role.' where id = $1`, written[1]) != nil {
					t.Fatal("a delete or an edit of a comment under the replica role was refused")
				}
				requireBrowserListBuilt(t, world, "after a delete and an edit under the replica role", true)
				return
			}
			if replica("delete three comments", `delete from comments where id = any($1::uuid[])`, written) != nil {
				t.Fatal("the delete of three comments under the replica role was refused")
			}
			if replica("delete their marks", `delete from comment_list_marks where issue_key = $1 and comment_id = any($2::uuid[])`, world.Issue, written) == nil {
				t.Error("the delete of the deleted comments' marks under the replica role went through, want the guard's refusal")
			}
			if replica("set the watermark back", `update comment_watermarks set seq = $2 where issue_key = $1`, world.Issue, before) == nil {
				t.Error("the watermark set back under the replica role went through, want the guard's refusal")
			}
			for n := range 5 {
				list.comment(fmt.Sprintf("Posted after the replica-role writes, %d.", n))
			}
			world.Settle(t)
			requireBrowserListBuilt(t, world, "after the replica-role writes and five posts", true)
		})
	}
}

// continuedBy takes a reading as the kept list's history only under the same epoch and storage,
// at the kept watermark raised by the same transaction, or past it where the raise to the new
// watermark marked a comment. It refuses a raise that marked nothing, such as a hand-written
// UPDATE of the watermark.
func TestACommentListContinuesOnlyThroughARaiseThatMarked(t *testing.T) {
	t.Parallel()
	kept := conversationkit.NewCommentListForTest(*core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 5, RaisedBy: 100, Epoch: 1, Storage: "s"}), time.Time{}, nil, nil)
	marked := []core.CommentListMarkForTest{*core.NewCommentListMarkForTest(core.CommentListMarkFieldsForTest{Comment: [16]byte{1}, Seq: 6, Xmin: 200})}
	for _, reading := range []struct {
		name   string
		now    core.CommentListStampForTest
		marked []core.CommentListMarkForTest
		want   bool
	}{
		{"the same watermark raised by the same transaction", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 5, RaisedBy: 100, Epoch: 1, Storage: "s"}), nil, true},
		{"the same watermark raised by another transaction", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 5, RaisedBy: 101, Epoch: 1, Storage: "s"}), nil, false},
		{"a raise that marked a comment at the new watermark", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 6, RaisedBy: 200, Epoch: 1, Storage: "s"}), marked, true},
		{"a raise that marked nothing", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 6, RaisedBy: 200, Epoch: 1, Storage: "s"}), nil, false},
		{"a raise whose mark is another transaction's", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 6, RaisedBy: 201, Epoch: 1, Storage: "s"}), marked, false},
		{"a watermark set back", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 4, RaisedBy: 100, Epoch: 1, Storage: "s"}), nil, false},
		{"another epoch", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 6, RaisedBy: 200, Epoch: 2, Storage: "s"}), marked, false},
		{"another storage", *core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 6, RaisedBy: 200, Epoch: 1, Storage: "t"}), marked, false},
	} {
		if got := core.CommentListContinuedByForTest(kept, reading.now, reading.marked); got != reading.want {
			t.Errorf("%s: continuedBy answers %t, want %t", reading.name, got, reading.want)
		}
	}
}

// A restore can leave a list's watermark below marks that stay, here by emptying
// comment_watermarks as a data-only restore of that table alone does. A write of the comment
// marked highest, straight after, must still go through: its raise passes every mark of the list
// (comment_list_mark), so the guard that keeps a mark from going down never refuses it. The write
// is made three ways - in SQL, through the API, and as a delivery attempt's mention - each straight
// after a watermark emptied again, so each meets a watermark below the mark it moves, and the read
// builds the list whole and answers them.
func TestACommentWrittenAgainAfterItsWatermarkFellBelowItsMarkGoesThrough(t *testing.T) {
	t.Parallel()
	for _, document := range []bool{false, true} {
		t.Run(fmt.Sprintf("document=%t", document), func(t *testing.T) {
			t.Parallel()
			world, list := newRestoredCommentList(t, "BELOW", document)
			for range 3 {
				list.comment("Marked below the newest comment.")
			}
			highest := list.comment("Marked highest before the watermark fell.")
			world.Settle(t)
			requireListAsReadWhole(t, world, list, "before the watermark fell")
			for _, write := range []struct {
				name string
				run  func() error
			}{
				{"an SQL edit", func() error {
					_, err := api.ServerDepsForTest(world.Served).Store.Pool.Exec(context.Background(),
						`update comments set body = 'Edited in SQL once the watermark fell below its mark.' where id = $1`, highest)
					return err
				}},
				{"a PATCH", func() error {
					edited := apitest.AsOfWrite(t, world.Handler, http.MethodPatch, "/api/v2/comments/"+highest,
						map[string]any{"body": "Edited through the API once the watermark fell below its mark."}, "alice")
					if edited.Code != http.StatusOK {
						return fmt.Errorf("status=%d body=%s", edited.Code, edited.Body.String())
					}
					return nil
				}},
				{"a mention", func() error {
					_, err := api.ServerDepsForTest(world.Served).Store.Pool.Exec(context.Background(), `insert into comment_mentions (comment_id, target, delivery, resolved_session_id)
						values ($1, 'session:s1', 'steer', 's1')`, highest)
					return err
				}},
			} {
				before := readCommentListHistory(t, world.Served, list)
				if before.marked[len(before.marked)-1] != highest {
					t.Fatalf("before %s the comment marked highest is %s, want %s, which this case is about", write.name, before.marked[len(before.marked)-1], highest)
				}
				plainExec(t, world.Served, `truncate comment_watermarks`)
				if fell := readCommentListHistory(t, world.Served, list); fell.watermark >= fell.seqs[len(fell.seqs)-1] {
					t.Fatalf("before %s the watermark stands at %d, not below the highest mark %d, which this case is about", write.name, fell.watermark, fell.seqs[len(fell.seqs)-1])
				}
				if err := write.run(); err != nil {
					t.Errorf("%s of the comment marked highest, once the watermark fell below its mark: %v", write.name, err)
					continue
				}
				world.Settle(t)
				if after := readCommentListHistory(t, world.Served, list); after.seqs[len(after.seqs)-1] != after.watermark || after.watermark <= before.seqs[len(before.seqs)-1] {
					t.Fatalf("after %s the newest mark stands at %d and the watermark at %d, want the watermark raised past the earlier highest mark %d to the newest mark",
						write.name, after.seqs[len(after.seqs)-1], after.watermark, before.seqs[len(before.seqs)-1])
				}
				requireListAsReadWhole(t, world, list, "after "+write.name)
			}
		})
	}
}

// A data-only restore loads its rows with search_path empty (pg_dump's set_config), so the
// triggers its writes fire resolve no name that is not qualified. A mention written that way
// still raises its list and marks its comment.
func TestTheMarkingTriggersRunWithAnEmptySearchPath(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "EMPTY", false)
	written := list.comment("Its mention is written with no search path.")
	world.Settle(t)
	before := readCommentListHistory(t, world.Served, list).watermark
	ctx := context.Background()
	tx, err := api.ServerDepsForTest(world.Served).Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('search_path', '', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into public.comment_mentions (comment_id, target, delivery, resolved_session_id)
		values ($1, 'session:s1', 'steer', 's1')`, written); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit a mention written with an empty search path: %v", err)
	}
	if after := readCommentListHistory(t, world.Served, list); after.watermark <= before || after.marked[len(after.marked)-1] != written {
		t.Fatalf("after the mention the watermark is %d (was %d) and the newest mark %v, want it raised and %s marked", after.watermark, before, after.marked, written)
	}
}

// readOwnerCommentsAmong reads the comments whose ids it is given and no other, so an empty or nil
// set reads none, not the owner's whole list.
func TestReadOwnerCommentsAmongEmptyIDsReadsNoCommentList(t *testing.T) {
	t.Parallel()
	world, list := newRestoredCommentList(t, "AMONG", false)
	list.comment("Not selected by any set.")
	id := list.comment("Selected by its own id.")
	world.Settle(t)
	for _, ids := range [][]string{nil, {}, {id}} {
		comments, err := conversationkit.ReadOwnerCommentsAmongForTest(t.Context(), api.ServerDepsForTest(world.Served).Store.Pool, list.owner, "", ids)
		if err != nil {
			t.Fatal(err)
		}
		read := make([]string, len(comments))
		for index, comment := range comments {
			read[index] = comment.ID
		}
		if !slices.Equal(read, ids) {
			t.Errorf("read among %v returned the comments %v, want those ids alone", ids, read)
		}
	}
}

func TestACommentListCacheKeyOwnsItsStrings(t *testing.T) {
	t.Parallel()
	request := strings.Repeat("x", 1<<20)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: request[10:20], Filter: request[30:40]})
	kept := conversationkit.NewCommentListForTest(core.CommentListStampForTest{}, time.Time{}, nil, nil)
	cache := conversations.NewCommentListCacheForTest(1 << 20)
	cache.Put(key, kept)
	entry := core.CommentListCacheOrderForTest(cache).Front().Value.(*core.CommentListEntryForTest)
	for name, stored := range map[string]string{"owner": core.CommentListKeyOwnerForTest(core.CommentListEntryKeyForTest(entry)), "filter": core.CommentListKeyFilterForTest(core.CommentListEntryKeyForTest(entry))} {
		original := core.CommentListKeyOwnerForTest(&key)
		if name == "filter" {
			original = core.CommentListKeyFilterForTest(&key)
		}
		if unsafe.StringData(stored) == unsafe.StringData(original) {
			t.Errorf("the kept key's %s pins the request's 1 MiB string", name)
		}
	}
}

// A comment list's compressed answer is its pieces in one deflate stream, and it inflates to the
// plain answer byte for byte: after the first build, after a row in a full piece is rewritten,
// and after rows are added at the end. The full pieces the change leaves alone are not
// compressed again.
func TestACommentListsCompressedAnswerInflatesToItsPlainAnswer(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 13, 0, 0, 0, 0, time.UTC)
	row := func(index int, words string) *core.CommentListRowForTest {
		encoded, err := json.Marshal(map[string]any{"index": index, "body": strings.Repeat(words, 1+index%7)})
		if err != nil {
			t.Fatal(err)
		}
		return core.NewCommentListRowForTest(core.CommentListRowFieldsForTest{Id: fmt.Sprintf("%08d-0000-0000-0000-000000000000", index), CreatedAt: start.Add(time.Duration(index) * time.Second), Encoded: encoded})
	}
	words := strings.Repeat("a comment's words, with <html> and \"quotes\" in them ", 200)
	rows := make([]*core.CommentListRowForTest, 120)
	for index := range rows {
		rows[index] = row(index, words)
	}
	requireInflates := func(list *core.CommentListForTest, what string) {
		t.Helper()
		var want bytes.Buffer
		values := make([]json.RawMessage, len(core.CommentListRowsForTest(list)))
		for index, row := range core.CommentListRowsForTest(list) {
			values[index] = core.CommentListRowEncodedForTest(row)
		}
		if err := json.NewEncoder(&want).Encode(values); err != nil {
			t.Fatal(err)
		}
		if plain := core.CommentListPlainForTest(list); !bytes.Equal(plain, want.Bytes()) || len(plain) != core.CommentListSizeForTest(list) {
			t.Fatalf("%s: the plain answer is %d bytes (size says %d), want the %d the list's encoder writes",
				what, len(plain), core.CommentListSizeForTest(list), want.Len())
		}
		reader, err := gzip.NewReader(bytes.NewReader(core.CommentListGzippedForTest(list)))
		if err != nil {
			t.Fatalf("%s: the compressed answer is no gzip stream: %v", what, err)
		}
		inflated, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("%s: the compressed answer does not inflate: %v", what, err)
		}
		if !bytes.Equal(inflated, want.Bytes()) {
			t.Fatalf("%s: the compressed answer inflates to %d bytes, want the plain answer's %d", what, len(inflated), want.Len())
		}
	}

	first := conversationkit.NewCommentListForTest(*core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 1}), start, rows, nil)
	if len(core.CommentListPiecesForTest(first)) < 3 {
		t.Fatalf("%d rows of %d bytes were compressed in %d pieces; this case needs several", len(rows), core.CommentListSizeForTest(first), len(core.CommentListPiecesForTest(first)))
	}
	requireInflates(first, "the first build")

	changed := append([]*core.CommentListRowForTest(nil), rows...)
	changed[len(rows)/2] = row(len(rows)/2, "a rewritten comment ")
	for index := len(rows); index < len(rows)+5; index++ {
		changed = append(changed, row(index, words))
	}
	next := conversationkit.NewCommentListForTest(*core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 2}), start, changed, core.CommentListPiecesForTest(first))
	requireInflates(next, "a build after a row was rewritten and rows were added")
	if &core.CommentListPieceDeflatedForTest(&core.CommentListPiecesForTest(next)[0])[0] != &core.CommentListPieceDeflatedForTest(&core.CommentListPiecesForTest(first)[0])[0] {
		t.Error("the first piece, which the change left alone, was compressed again")
	}

	empty := conversationkit.NewCommentListForTest(*core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 3}), start, nil, nil)
	if got := string(core.CommentListPlainForTest(empty)); got != "[]\n" || core.CommentListSizeForTest(empty) != len(got) {
		t.Fatalf("the empty list answers %q (size %d), want %q", got, core.CommentListSizeForTest(empty), "[]\n")
	}
}

// A kept comment list is charged what keeping it costs: a cost for its entry, the bytes of its
// key's strings and the whole arrays its rows and pieces hold, not the part of them its JSON
// fills. The ?artifact= scope in the key is text a caller chooses, and a scope no comment is
// anchored in answers the empty list, so a caller asking for one made-up scope after another keeps
// an empty list under each: each is charged its entry and its key, the oldest leave, and the lists
// kept stay a bounded number. Charged only the JSON its rows and pieces fill, each empty list would
// cost nothing and none would leave, until the map of keys filled the process.
func TestAKeptCommentListIsChargedItsEntryItsKeyAndTheArraysItHolds(t *testing.T) {
	t.Parallel()
	const limit = 1 << 20
	cache := conversations.NewCommentListCacheForTest(limit)

	encoded := append(make([]byte, 0, 64<<10), `{"id":"00000000-0000-0000-0000-000000000001"}`...)
	row := core.NewCommentListRowForTest(core.CommentListRowFieldsForTest{Id: "00000000-0000-0000-0000-000000000001", Encoded: encoded})
	kept := conversationkit.NewCommentListForTest(*core.NewCommentListStampForTest(core.CommentListStampFieldsForTest{Watermark: 1}), time.Time{}, []*core.CommentListRowForTest{row}, nil)
	key := *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: "KEPT-1", Filter: strings.Repeat("f", 8<<10)})
	cache.Put(key, kept)
	least := int64(cap(core.CommentListRowEncodedForTest(row)) + cap(core.CommentListPieceDeflatedForTest(&core.CommentListPiecesForTest(kept)[0])) + len(core.CommentListKeyOwnerForTest(&key)) + len(core.CommentListKeyFilterForTest(&key)))
	if held, _, _ := commentListCacheHolds(cache); held < least {
		t.Fatalf("a list of one row, its %d bytes of JSON in an array of %d, under a key of %d bytes is charged %d bytes, less than the %d its arrays and its key hold",
			len(core.CommentListRowEncodedForTest(row)), cap(core.CommentListRowEncodedForTest(row)), len(core.CommentListKeyOwnerForTest(&key))+len(core.CommentListKeyFilterForTest(&key)), held, least)
	}

	const most = limit / 256
	empty := conversationkit.NewCommentListForTest(core.CommentListStampForTest{}, time.Time{}, nil, nil)
	for index := range 10_000 {
		cache.Put(*core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: core.CommentListKeyOwnerForTest(&key), Filter: fmt.Sprintf("made-up-%d", index)}), empty)
		held, lists, _ := commentListCacheHolds(cache)
		switch {
		case held > limit:
			t.Fatalf("after %d empty lists the cache is charged %d, over its %d bound", index+1, held, limit)
		case lists > most:
			t.Fatalf("after %d empty lists the cache keeps %d of them, more than the %d its bound holds", index+1, lists, most)
		}
	}
	if core.CommentListCacheGetForTest(cache, key) != nil {
		t.Error("the first list was kept though the empty lists that followed it passed the cache's whole bound")
	}
}
