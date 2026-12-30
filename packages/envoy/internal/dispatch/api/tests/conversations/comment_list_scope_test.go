//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type listReadNode struct {
	NodeType         string         `json:"Node Type"`
	Schema           string         `json:"Schema"`
	RelationName     string         `json:"Relation Name"`
	Rows             float64        `json:"Actual Rows"`
	Loops            float64        `json:"Actual Loops"`
	RemovedByFilter  float64        `json:"Rows Removed by Filter"`
	RemovedByRecheck float64        `json:"Rows Removed by Index Recheck"`
	Hit              int64          `json:"Shared Hit Blocks"`
	Read             int64          `json:"Shared Read Blocks"`
	Plans            []listReadNode `json:"Plans"`
}

func (node listReadNode) rowsExamined() float64 {
	rows := 0.0
	if node.RelationName != "" && strings.HasSuffix(node.NodeType, " Scan") &&
		node.Schema != "pg_catalog" && node.Schema != "information_schema" && node.Schema != "pg_toast" {
		rows = (node.Rows + node.RemovedByFilter + node.RemovedByRecheck) * node.Loops
	}
	for _, child := range node.Plans {
		rows += child.rowsExamined()
	}
	return rows
}

type listReadCost struct {
	buffers int64
	rows    float64
}

func readBuffers(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sent []apitest.ListReadStatement) int64 {
	t.Helper()
	return readListWork(t, pool, sent, false).buffers
}

func readListWork(t *testing.T, pool interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, sent []apitest.ListReadStatement, examineRows bool) listReadCost {
	t.Helper()
	explain := "explain (analyze, buffers, format json) "
	if examineRows {
		explain = "explain (analyze, buffers, verbose, format json) "
	}
	var cost listReadCost
	reads := 0
	for _, statement := range sent {
		head := strings.ToLower(strings.TrimSpace(statement.Sql))
		if !strings.HasPrefix(head, "select") && !strings.HasPrefix(head, "with") {
			continue
		}
		reads++
		var planJSON []byte
		if err := pool.QueryRow(context.Background(), explain+statement.Sql, statement.Args...).Scan(&planJSON); err != nil {
			t.Fatalf("explain %s: %v", statement.Sql, err)
		}
		var plans []struct {
			Plan listReadNode `json:"Plan"`
		}
		if err := json.Unmarshal(planJSON, &plans); err != nil || len(plans) != 1 {
			t.Fatalf("decode the plan of %s: %v (%s)", statement.Sql, err, planJSON)
		}
		cost.buffers += plans[0].Plan.Hit + plans[0].Plan.Read
		if examineRows {
			cost.rows += plans[0].Plan.rowsExamined()
		}
	}
	if reads == 0 {
		t.Fatalf("the read sent no statement that reads (%d sent), so nothing of it was counted", len(sent))
	}
	return cost
}

type longCommentList struct {
	recorder *apitest.ListReadStatements
	handler  http.Handler
	database *store.Store
	served   *api.ServerForTest
	world    *testserver.AsOfThreadWorld
	notes    string
	target   string
	held     int
}

func newLongCommentList(t *testing.T, key string) *longCommentList {
	t.Helper()
	list := &longCommentList{recorder: &apitest.ListReadStatements{}}
	list.handler, list.database, _, list.served = testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: apitest.NewAsOfListener(t), Tracer: list.recorder})
	apitest.AsOfWrite(t, list.handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": "Comment list costs"}, "alice")
	list.world = &testserver.AsOfThreadWorld{Handler: list.handler, Served: list.served}
	list.world.Issue = apitest.AsOfIssue(t, list.handler, map[string]any{"project": key, "title": "A long comment list"}).Key
	list.notes = apitest.UploadDocument(t, list.handler, "/api/v1/issues/"+list.world.Issue, "notes.md", "# Notes\n\nA passage.\n").Artifact.ID
	list.target = apitest.CommentListOf(list.world.Issue)
	return list
}

func (list *longCommentList) grow(t *testing.T, n int) {
	t.Helper()
	ctx := context.Background()
	third := (n - list.held) / 3
	if _, err := list.database.Pool.Exec(ctx, `
		with roots as (
			insert into comments (issue_key, author, body, created_at)
			select $1, '{"kind":"user","id":"alice"}', 'Root ' || ($3 + g), now() - ((10000 - $3 - g) || ' seconds')::interval
			from generate_series(1, $2) g
			returning id, created_at
		), replies as (
			insert into comments (issue_key, author, body, reply_to, created_at)
			select $1, '{"kind":"user","id":"alice"}', 'A reply.', id, created_at + interval '1 millisecond' from roots
			returning id
		)
		insert into comments (issue_key, author, body, anchor, created_at)
		select $1, '{"kind":"user","id":"alice"}', 'Anchored ' || ($3 + g),
		       jsonb_build_object('artifact_id', $4::text, 'quote', 'A passage.'), now() - ((10000 - $3 - g) || ' seconds')::interval
		from generate_series(1, $2) g`, list.world.Issue, third, list.held, list.notes); err != nil {
		t.Fatalf("write %d comments more: %v", 3*third, err)
	}
	if _, err := list.database.Pool.Exec(ctx, `analyze comments; analyze comment_list_marks`); err != nil {
		t.Fatalf("analyze: %v", err)
	}
	list.held += 3 * third
	list.world.Settle(t)
}

// A comment list's validator and the update of a kept list must not examine more application rows
// as untouched comments accumulate. Count every relation scan outside the system catalogs,
// including rejected rows and repeated loops, rather than rows returned: a selective answer can
// still scan the list. Buffer counts include backend-local catalog cache work that varies
// independently of list length, while a full scan of a compact list can fit within the buffer
// allowance. The row count detects that work even when the logged buffer totals do not.
func TestACommentListsValidatorAndKeptUpdateReadAsMuchOfALongList(t *testing.T) {
	t.Parallel()
	list := newLongCommentList(t, "COSTL")
	pool, target := list.database.Pool, list.target
	type cost struct{ conditional, update listReadCost }
	measure := func(n int) cost {
		t.Helper()
		list.grow(t, n)
		etag := apitest.ListETagOf(t, testserver.ListRead(t, list.handler, target, apitest.BrowserListRead), fmt.Sprintf("GET %s of %d comments", target, list.held))
		list.recorder.Take()
		conditional := testserver.ListRead(t, list.handler, target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag, Counted: true})
		if conditional.Code != http.StatusNotModified {
			t.Fatalf("GET %s of %d comments with the validator just given: status=%d, want 304", target, list.held, conditional.Code)
		}
		var measured cost
		measured.conditional = readListWork(t, pool, list.recorder.Take(), true)
		list.world.Comment(t, map[string]any{"body": "One more."})
		list.held++
		list.world.Settle(t)
		updated := testserver.ListRead(t, list.handler, target, apitest.ListReadOptions{Trees: true, Gzip: true, Etag: etag, Counted: true})
		if updated.Code != http.StatusOK {
			t.Fatalf("GET %s of %d comments after one more: status=%d, want 200", target, list.held, updated.Code)
		}
		if core.CommentListCacheGetForTest((*api.ServerCommentListsForTest(list.served)), *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: list.world.Issue, Trees: true})) == nil {
			t.Fatalf("GET %s of %d comments kept no list, so no update was measured", target, list.held)
		}
		measured.update = readListWork(t, pool, list.recorder.Take(), true)
		return measured
	}
	short, long := measure(60), measure(480)
	const slack = 64
	if long.conditional.rows > short.conditional.rows+slack {
		t.Errorf("a 304 examines %.0f rows of a list of %d comments and %.0f of one of about 60: the validator reads the comments",
			long.conditional.rows, list.held, short.conditional.rows)
	}
	if long.update.rows > short.update.rows+slack {
		t.Errorf("an update after one comment examines %.0f rows of a list of %d comments and %.0f of one of about 60: the update reads comments no mark names",
			long.update.rows, list.held, short.update.rows)
	}
	t.Logf("rows examined: 304 %.0f (about 60 comments) and %.0f (%d); update %.0f and %.0f",
		short.conditional.rows, long.conditional.rows, list.held, short.update.rows, long.update.rows)
	t.Logf("buffers: 304 %d (about 60 comments) and %d (%d); update %d and %d",
		short.conditional.buffers, long.conditional.buffers, list.held, short.update.buffers, long.update.buffers)
}

// A whole build of a comment list - a read with no list kept, the first after a server starts and
// the first after the cache drops the list - reads little more of the database for each comment
// it adds: the pages of the comments and of their side tables, and no read of its own for each
// comment's documents. Those are read for the whole list in one pass over the rows the build
// already holds (refs.CommentScopes): each ask and each issue spec once, each comment a listed
// comment's walk passes read only where the list does not hold it, and no reader's predicate where
// the store reserves no node a scope reads. A walk of each comment's chain, read once per comment,
// read about 23 buffers for each. Each build is counted on the statements it sends, each run again
// under EXPLAIN (readBuffers).
func TestACommentListsWholeBuildReadsLittleMoreForEachComment(t *testing.T) {
	t.Parallel()
	list := newLongCommentList(t, "COSTB")
	build := func(n int) int64 {
		t.Helper()
		list.grow(t, n)
		(*api.ServerCommentListsForTest(list.served)) = api.NewCommentListCacheForTest(api.CommentListCacheBytesForTest)
		(*api.ServerListAnswersForTest(list.served)) = api.NewListAnswerCacheForTest(api.ListAnswerCacheBytesForTest)
		list.recorder.Take()
		what := fmt.Sprintf("GET %s of %d comments with no list kept", list.target, list.held)
		built := testserver.ListRead(t, list.handler, list.target, apitest.ListReadOptions{Trees: true, Gzip: true, Counted: true})
		buffers := readBuffers(t, list.database.Pool, list.recorder.Take())
		var rows []struct {
			ID               string  `json:"id"`
			Body             string  `json:"body"`
			ReplyTo          *string `json:"reply_to"`
			QuestionDocument *string `json:"question_document"`
		}
		if err := json.Unmarshal(testserver.CommentListBody(t, built, what), &rows); err != nil {
			t.Fatalf("%s: decode the list: %v", what, err)
		}
		if len(rows) != list.held {
			t.Fatalf("%s answers %d comments", what, len(rows))
		}
		named := make(map[string]*string, len(rows))
		for _, row := range rows {
			named[row.ID] = row.QuestionDocument
		}
		for _, row := range rows {
			if strings.HasPrefix(row.Body, "Anchored") && (row.QuestionDocument == nil || *row.QuestionDocument != list.notes) {
				t.Fatalf("%s names %v for the anchored comment %s, want the notes %s", what, row.QuestionDocument, row.ID, list.notes)
			}
			if row.ReplyTo != nil && !reflect.DeepEqual(row.QuestionDocument, named[*row.ReplyTo]) {
				t.Fatalf("%s names %v for the reply %s and %v for its root %s", what, row.QuestionDocument, row.ID, named[*row.ReplyTo], *row.ReplyTo)
			}
		}
		return buffers
	}
	short := build(60)
	shortHeld := list.held
	long := build(480)
	const commentsPerBuffer = 4
	added := list.held - shortHeld
	if long-short > int64(added/commentsPerBuffer) {
		t.Errorf("a whole build reads %d buffers of a list of %d comments and %d of one of %d: %.1f for each of the %d comments added, where it may read one for every %d",
			long, list.held, short, shortHeld, float64(long-short)/float64(added), added, commentsPerBuffer)
	}
	t.Logf("buffers: whole build %d (%d comments) and %d (%d)", short, shortHeld, long, list.held)
}

func replyBlockDocumentOf(t *testing.T, answer []byte, id, what string) string {
	t.Helper()
	var rows []struct {
		ID         string                     `json:"id"`
		ReplyBlock map[string]json.RawMessage `json:"reply_block"`
	}
	if err := json.Unmarshal(answer, &rows); err != nil {
		t.Fatalf("%s: decode: %v", what, err)
	}
	for _, row := range rows {
		if row.ID != id {
			continue
		}
		if row.ReplyBlock == nil {
			return "no block"
		}
		member, held := row.ReplyBlock["question_document"]
		if !held {
			return "absent"
		}
		return string(member)
	}
	t.Fatalf("%s holds no row of comment %s", what, id)
	return ""
}

// A reply quoting a block of a comment anchored to a document reserved for alice names that
// document in its block for alice and none for bob, each read built from the list kept by the read
// before it as production keeps it: the list warmed as every reader, then alice, bob, alice, bob,
// bob and alice, each sending the other's validator, which no read answers 304. Each read answers
// the list read whole for its reader. Then the document opens to bob, a write of a visibility that
// marks the comments that name it, and bob's old validator gets a 200 whose reply's block names it.
func TestAKeptCommentListAnswersEachReaderTheDocumentOfTheBlockAReplyQuotes(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "KEPTB")
	handler, served := world.Handler, world.Served
	private := apitest.UploadDocument(t, handler, "/api/v1/issues/"+world.Issue, "private-notes.md", "# Private notes\n\nThe private passage.\n")
	parent := world.Comment(t, map[string]any{"body": "Alpha.\n\nBeta.",
		"anchor": map[string]any{"artifact": private.Artifact.Slug, "quote": "The private passage."}})
	reply := world.Comment(t, map[string]any{"body": "On beta, written on the issue.", "reply_to_block": "b2", "reply_to": parent})
	reserved, err := graphstoretest.VisibilityFor(graphstore.VisibilityAuthor, graphstore.ProvesAuthor(apitest.PrivateNodeAuthor()))
	if err != nil {
		t.Fatalf("the visibility of a document reserved for alice: %v", err)
	}
	apitest.SetScopedDocumentVisibility(t, api.ServerDepsForTest(served).System, private.Artifact.RefKey, reserved)
	world.Settle(t)
	target := apitest.CommentListOf(world.Issue)
	readers := map[string]model.Actor{"alice": apitest.PrivateNodeAuthor(), "bob": apitest.PrivateNodeReader()}
	quoted := map[string]string{"alice": `"` + private.Artifact.ID + `"`, "bob": "null"}

	everybody := api.ServerCommentListWarmReaderForTest(served, *api.ServerLifetimeForTest(served))
	basis, err := api.ServerReadCommentListBasisForTest(served, everybody, core.IssueOwnerForTest(world.Issue))
	if err != nil {
		t.Fatalf("read the list's basis: %v", err)
	}
	if _, err := api.ServerCommentListAnswerForTest(served, everybody, core.EveryReaderForTest, core.IssueOwnerForTest(world.Issue), "", world.Issue, true, basis); err != nil {
		t.Fatalf("warm the list as every reader: %v", err)
	}
	if core.CommentListCacheGetForTest(served.CommentLists, *core.NewCommentListKeyForTest(core.CommentListKeyFieldsForTest{Owner: world.Issue, Trees: true})) == nil {
		t.Fatal("the warmed list is not the one that everybody shares")
	}
	etags := map[string]string{}
	for index, login := range []string{"alice", "bob", "alice", "bob", "bob", "alice"} {
		what := fmt.Sprintf("%s's read %d of %s", login, index+1, target)
		other := map[string]string{"alice": "bob", "bob": "alice"}[login]
		response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: login, Trees: true, Gzip: true, Etag: etags[other]})
		if response.Code == http.StatusNotModified {
			t.Fatalf("%s with %s's validator was answered 304", what, other)
		}
		etags[login] = response.Header().Get("ETag")
		answer := testserver.CommentListBody(t, response, what)
		if whole := wholeCommentList(t, served, readers[login], core.IssueOwnerForTest(world.Issue), "", true); !bytes.Equal(answer, whole) {
			t.Fatalf("%s answers other bytes than the list read whole for %s:\n\tread:  %s\n\twhole: %s", what, login, abbreviate(answer), abbreviate(whole))
		}
		if got := replyBlockDocumentOf(t, answer, reply, what); got != quoted[login] {
			t.Fatalf("%s: the reply's block names %s, want %s", what, got, quoted[login])
		}
	}
	apitest.SetScopedDocumentVisibility(t, api.ServerDepsForTest(served).System, private.Artifact.RefKey, graphstore.VisibilityProject)
	response := testserver.ListRead(t, handler, target, apitest.ListReadOptions{Login: "bob", Trees: true, Gzip: true, Etag: etags["bob"]})
	if response.Code == http.StatusNotModified {
		t.Fatal("bob's read once the document opened to him was answered 304 on his old validator")
	}
	answer := testserver.CommentListBody(t, response, "bob's read once the document opened to him")
	if got := replyBlockDocumentOf(t, answer, reply, "bob's read once the document opened to him"); got != `"`+private.Artifact.ID+`"` {
		t.Fatalf("bob's read once the document opened to him: the reply's block names %s, want the document", got)
	}
}
