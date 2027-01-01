//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type ownerlessThread struct {
	tour                       *testserver.RouteTour
	handler                    http.Handler
	database                   *store.Store
	issue, project             string
	post, reply                string
	tailBlock                  string
	kept, keptReply, keptBlock string
	document, documentID       string
	citer                      string
	controls                   []ownerlessControl
}

type ownerlessControl struct {
	name, marker         string
	id, reply, tailBlock string
	ref                  string
}

const (
	ownerlessHead  = "Heronsong"
	ownerlessTail  = "Kestrelfall"
	ownerlessReply = "Wrenhollow"
)

var ownerlessWords = []string{ownerlessHead, ownerlessTail, ownerlessReply}

const keptText = "A comment on the issue."

func newOwnerlessThread(t *testing.T) ownerlessThread {
	t.Helper()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	thread := ownerlessThread{tour: tour, handler: tour.Handler, database: tour.Database, issue: issue.Key, project: tour.ProjectOf(t, issue)}

	thread.kept = apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{"body": "First draft of the kept comment."}, "alice").ID
	apitest.RequireEdit(t, "edit kept", apitest.EditCommentAs(t, tour.Handler, thread.kept, keptText+"\n\nIts second block.", nil, nil))
	thread.keptReply = apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{"body": "A reply on the issue.", "reply_to": thread.kept}, "alice").ID
	thread.keptBlock = apitest.CommentBlockIDs(t, tour.Database, thread.kept)[0]

	document := testserver.CreateProjectDocument(t, tour.Handler, thread.project, "Design notes", "# Design notes\n")
	thread.document, thread.documentID = "dispatch://"+thread.project+"/artifact/"+document.Slug, document.ID
	thread.citer = apitest.CreateThreadComment(t, tour.Handler, tour.Issue(t).Key, map[string]any{
		"body": "Cites dispatch://" + issue.Key + " and " + thread.document + ".",
	}, "alice").ID

	onIssue := func(input map[string]any) string {
		return apitest.CreateThreadComment(t, tour.Handler, issue.Key, input, "alice").ID
	}
	onDocument := func(input map[string]any) string { return thread.commentOnDocument(t, input) }
	post := thread.writeSided(t, onIssue, ownerlessHead, ownerlessTail, ownerlessReply+", a reply in the direct conversation.")
	thread.post, thread.reply, thread.tailBlock = post.id, post.reply, post.tailBlock
	for _, control := range []struct {
		name, marker string
		create       func(map[string]any) string
		ref          func(id string) string
	}{
		{"the comment on the issue", "Otterbank", onIssue, thread.ref},
		{"the comment on the project document", "Larchmere", onDocument, func(id string) string { return thread.document + "/comment/" + id }},
	} {
		written := thread.writeSided(t, control.create, control.marker, control.marker, control.marker+" answers "+control.name+".")
		thread.controls = append(thread.controls, ownerlessControl{
			name: control.name, marker: control.marker, id: written.id, reply: written.reply, tailBlock: written.tailBlock, ref: control.ref(written.id),
		})
	}

	apitest.SeedExec(t, tour.Database, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
	apitest.SeedExec(t, tour.Database, "the post and its reply with no owner",
		`update comments set issue_key = null, artifact_id = null where id = any($1::uuid[])`, []string{thread.post, thread.reply})
	testserver.AwaitBackgroundWrites(t, tour.Served)
	thread.requireFixture(t)
	return thread
}

func (thread ownerlessThread) requireFixture(t *testing.T) {
	ctx := context.Background()
	var authors []string
	var ownerless, history, tailIndexed, cited, holders int
	if err := thread.database.Pool.QueryRow(ctx, `
		select (select array_agg(c.author ->> 'kind' order by c.id) from comments c where c.id = any($1::uuid[])),
		       (select count(*) from comments c where c.id = any($1::uuid[]) and c.issue_key is null and c.artifact_id is null),
		       (select count(*) from post_body_history h where h.comment_id::text = $2 and strpos(h.body, $3) > 0),
		       (select count(*) from comment_blocks b join comment_block_texts x on x.comment_id = b.comment_id and x.block_id = b.block_id
		        where b.comment_id::text = $2 and b.block_id = $4 and b.position is not null and strpos(x.text, $5) > 0),
		       (select count(distinct r.to_kind || ':' || r.to_id) from refs r
		        where strpos(r.from_id, $2) > 0
		          and (r.to_id = $6 or r.to_id = (select a.ref_key from artifacts a where a.id::text = $7) or strpos(r.to_id, $8) > 0)),
		       (select count(*) from comments c where strpos(c::text, $9) > 0 or strpos(c::text, $5) > 0 or strpos(c::text, $10) > 0)
	`, []string{thread.post, thread.reply}, thread.post, ownerlessHead+", the first draft.", thread.tailBlock, ownerlessTail,
		thread.issue, thread.documentID, thread.kept, ownerlessHead, ownerlessReply).Scan(&authors, &ownerless, &history, &tailIndexed, &cited, &holders); err != nil {
		t.Fatalf("read the fixture's side records: %v", err)
	}
	if !slices.Equal(authors, []string{"user", "user"}) {
		t.Errorf("the post and its reply are written by %v, want two people", authors)
	}
	if ownerless != 2 {
		t.Errorf("%d of the post and its reply have no issue and no document, want both", ownerless)
	}
	if history != 1 {
		t.Errorf("the post keeps %d edits holding its first draft, want one", history)
	}
	if tailIndexed == 0 {
		t.Errorf("the post holds no indexed block %s holding %q past the event log's cut", thread.tailBlock, ownerlessTail)
	}
	if cited != 3 {
		t.Errorf("the post's indexed edges reach %d of the issue, the document and the kept comment's block, want all three", cited)
	}
	if holders != 2 {
		t.Errorf("%d comments rows hold a marker of the thread, want the post's and the reply's, which the scan below leaves to them", holders)
	}
	rows, err := thread.database.Pool.Query(ctx, `select tablename from pg_tables where schemaname = 'public'`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read table names: %v", err)
	}
	ownRecords := []string{"comments", "post_body_history", "comment_blocks", "comment_block_texts", "events"}
	var elsewhere []string
	for _, table := range tables {
		alien, args := `true`, []any{ownerlessHead, ownerlessTail, ownerlessReply}
		if slices.Contains(ownRecords, table) {
			alien, args = `strpos(t::text, $4) = 0 and strpos(t::text, $5) = 0`, append(args, thread.post, thread.reply)
		}
		var held int
		if err := thread.database.Pool.QueryRow(ctx, `select count(*) from `+pgx.Identifier{table}.Sanitize()+` t
			where (strpos(t::text, $1) > 0 or strpos(t::text, $2) > 0 or strpos(t::text, $3) > 0) and `+alien, args...).Scan(&held); err != nil {
			t.Fatalf("read the rows of %s that hold a marker: %v", table, err)
		}
		if held > 0 {
			elsewhere = append(elsewhere, fmt.Sprintf("%s (%d)", table, held))
		}
	}
	if len(elsewhere) > 0 {
		t.Errorf("rows other than the post's and its reply's own comment rows, edit history, blocks, block texts and events hold a marker of the thread: %v", elsewhere)
	}
}

var ownerlessTables = []string{
	"comments", "comment_blocks", "comment_block_texts", "comment_block_state", "comment_block_refs", "comment_mentions",
	"comment_deliveries", "delivery_intents", "comment_thread_follows", "post_body_history", "refs",
}

func (thread ownerlessThread) ownerlessRows(t *testing.T) map[string]string {
	t.Helper()
	rows := make(map[string]string, len(ownerlessTables))
	for _, table := range ownerlessTables {
		var digest string
		if err := thread.database.Pool.QueryRow(context.Background(), `
			select count(*) || ':' || coalesce(sum(hashtextextended(t::text, 0)), 0) from `+table+` t
			where strpos(t::text, $1) > 0 or strpos(t::text, $2) > 0`, thread.post, thread.reply).Scan(&digest); err != nil {
			t.Fatalf("read the rows of %s that name the post or its reply: %v", table, err)
		}
		rows[table] = digest
	}
	return rows
}

func (thread ownerlessThread) commentOnDocument(t *testing.T, input map[string]any) string {
	t.Helper()
	created := apitest.DispatchRequest(t, thread.handler, http.MethodPost, "/api/v1/artifacts/"+thread.documentID+"/comments", input, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("comment on the project document: status=%d body=%s", created.Code, created.Body.String())
	}
	return apitest.DecodeBody[model.Comment](t, created).ID
}

type sidedComment struct{ id, tailBlock, reply string }

func (thread ownerlessThread) writeSided(t *testing.T, create func(map[string]any) string, head, tail, reply string) sidedComment {
	t.Helper()
	id := create(map[string]any{
		"body": head + ", the first draft.", "mentions": []map[string]any{{"target": "session:" + apitest.TourRecipient}}, "delivery": "btw",
	})
	if attempts := testserver.SettledCommentDeliveries(t, thread.database, id); len(attempts) != 1 || attempts[0].State != "sent" {
		t.Fatalf("the mention of %s in comment %s settled %#v, want one attempt, sent", apitest.TourRecipient, id, attempts)
	}
	body := longCommentBody(t, head+" opens this comment.", tail+" closes it past the cut, citing "+
		refs.BlockRef(thread.ref(thread.kept), thread.keptBlock)+", dispatch://"+thread.issue+" and "+thread.document+".")
	apitest.RequireEdit(t, "edit comment "+id, apitest.EditCommentAs(t, thread.handler, id, body, nil, nil))
	blocks := apitest.CommentBlockIDs(t, thread.database, id)
	return sidedComment{id: id, tailBlock: blocks[len(blocks)-1], reply: create(map[string]any{"body": reply, "reply_to": id})}
}

func longCommentBody(t *testing.T, head, tail string) string {
	t.Helper()
	paragraphs := []string{head}
	filler := strings.TrimSpace(strings.Repeat("Filler of a long comment. ", 40))
	for len(strings.Join(paragraphs, "\n\n")) <= contracts.DispatchEventBodyMax {
		paragraphs = append(paragraphs, filler)
	}
	body := strings.Join(append(paragraphs, tail), "\n\n")
	start := len(utf16.Encode([]rune(body[:strings.Index(body, tail)])))
	if cut, isCut := model.EventBody(body); !isCut || strings.Contains(cut, tail) || start < contracts.DispatchEventBodyMax {
		t.Fatalf("the body's event copy is cut %v and holds its tail %v, its tail at unit %d: want its tail past unit %d, wholly past the cut",
			isCut, strings.Contains(cut, tail), start, contracts.DispatchEventBodyMax)
	}
	return body
}

func (thread ownerlessThread) ref(id string) string { return commentRef(thread.issue, id) }

func commentRef(key, id string) string { return "dispatch://" + key + "/comment/" + id }

type ownerlessReader struct {
	name    string
	request func(*http.Request)
}

var ownerlessReaders = []ownerlessReader{
	{"a person", func(request *http.Request) { request.Header.Set("X-Dispatch-User", "alice") }},
	{"an agent", func(request *http.Request) { request.Header.Set("Authorization", "Bearer agent-token") }},
}

func readTreesAs(handler http.Handler, path string, reader func(*http.Request)) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodGet, path, nil)
	reader(request)
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

func requireNoOwnerlessText(t *testing.T, step string, answer *httptest.ResponseRecorder) {
	t.Helper()
	for _, word := range ownerlessWords {
		if strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s: status=%d, and the answer holds %q: %.3000s", step, answer.Code, word, answer.Body.String())
		}
	}
}

func requireOwnerlessRefused(t *testing.T, step string, answer *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if answer.Code != status || code != "" && apitest.RefusalCode(answer.Body.Bytes()) != code {
		t.Errorf("%s: status=%d body=%.3000s, want %d %s", step, answer.Code, answer.Body.String(), status, code)
	}
}

func requireControlRead(t *testing.T, step string, answer *httptest.ResponseRecorder, word string) {
	t.Helper()
	requireNoOwnerlessText(t, step, answer)
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
		t.Errorf("%s: status=%d body=%.3000s, want 200 holding %q", step, answer.Code, answer.Body.String(), word)
	}
}

func answerOn(route core.ApiRouteForTest, code apicode.Code) (int, string) {
	if route.Version == core.ApiV2ForTest {
		return code.Status(), code.Name()
	}
	return code.V1Status(), code.V1Name()
}

// Every route the server mounts whose {id} names a comment, each method, read and write, on /api/v1
// and /api/v2 alike, refuses a comment that has no issue and no document with exactly 403
// THREAD_FORBIDDEN and changes nothing. The fixture's post and reply are written by a person and
// have no issue and no document, the post keeps its first draft in its history, an indexed block
// past the event log's cut and its indexed edges to the issue, the document and the kept comment's
// block, and no row but the post's and the reply's own comment rows, history, blocks, block texts
// and events holds a marker of the thread. The walk takes each route whose table entry names its
// {id} a comment (an idRoute of kind comment) and each whose pattern starts /comments/{id}, and
// fails where the two sets differ, where a route of either has no request, and where a request of
// its own tables, ownerlessV1Requests' and the route tour's steps of /comments/{id}, goes unsent.
// Dispatch keeps a record of a session's use and of the projects that its tokens name, also where it
// refuses the request. So each of the mentioned session's two tokens first reads a comment. Then the
// post's id and the reply's are each sent, in the requests that
// TestEveryCommentRouteAnswersACommentThatHasAnOwner finds answered, under:
//   - the route's own credential, a person's (a personal token holding the person scope, as a
//     bearer, where the route refuses a cookie) and a broker-issued token of the session the post
//     mentions that names no project, each refused 403 THREAD_FORBIDDEN, each write under an
//     Idempotency-Key of its own, and each read that takes as_of also at a time after the fixture
//     was written;
//   - a token of that session that names a project, under which each write is refused 403
//     PROJECT_SCOPE by the project check first and each read 403 THREAD_FORBIDDEN;
//   - no credential, a bearer no credential matches, and, on GET /api/v1/comments/{id} and PUT
//     /api/v2/comments/{id}/state, a broker-issued token the broker answers inactive, each answered
//     401 exactly as an id no row has, its headers and body included;
//   - a browser's sign-in with no bearer (X-Dispatch-User, which the test server takes for a
//     browser's person as production takes a sign-in cookie) on a route only a bearer may call,
//     with no Idempotency-Key and no Dispatch-Going-Run, answered the route's refusal of a
//     browser, 403 REPLY_FORBIDDEN, exactly as an id no row has;
//   - on a write, the route's own credential naming in Dispatch-Going-Run a run no one recorded,
//     refused 403 THREAD_FORBIDDEN before the run check's 404.
//
// The /api/v2 document lists THREAD_FORBIDDEN on each operation of /api/v2 that refuses it. No row
// of the database but the proofs and the token use a credential's check records differs once every
// refused request has answered, a delivery attempt or intent the relay no longer works included
// with its claim and its tries, and request_keys holds no row under a key sent. The thread routes
// whose {id} names a thread of no kind, PUT /api/v1/me/threads/{id}/read and the read and write of
// a thread's mark, answer each control and answer the ownerless thread as they answer the control
// on the issue; the answers of the session the post mentions list each control, which mentions it
// too, and neither the post nor the reply; and every route whose table entry does not name its
// {id} a comment, sent either ownerless id, answers no text of the thread. The refusals hold again
// once a project is private. After every send of the walk, each row of the post's tables that
// names the post or the reply reads as before, and no event the walk appended names either, but
// for the read marks the thread routes write, as they write them for the control.
func TestEveryCommentRouteRefusesAnOwnerlessComment(t *testing.T) {
	ownerlessCheckpoint(t, "schedule.begin")
	t.Parallel()
	ownerlessCheckpoint(t, "schedule.end")
	ownerlessCheckpoint(t, "thread-fixture.begin")
	thread := newOwnerlessThread(t)
	ownerlessCheckpoint(t, "thread-fixture.end")
	ownerlessCheckpoint(t, "route-fixtures.begin")
	walk := newOwnerlessWalk(t, thread)
	ownerlessCheckpoint(t, "route-fixtures.end")
	ownerlessCheckpoint(t, "token-setup.begin")
	walk.useBothTokens(t)
	ownerlessCheckpoint(t, "token-setup.end")
	ownerlessCheckpoint(t, "initial-snapshot.begin")
	ownerlessBefore, walkFrom := thread.walkStart(t)
	ownerlessCheckpoint(t, "initial-snapshot.end")
	ownerlessCheckpoint(t, "public-refusals.begin")
	walk.refuseEach(t, false)
	ownerlessCheckpoint(t, "public-refusals.end")
	ownerlessCheckpoint(t, "openapi.begin")
	walk.requireDocumented(t)
	ownerlessCheckpoint(t, "openapi.end")
	marksFrom := apitest.LastEventID(t, walk.tour.Database)
	ownerlessCheckpoint(t, "thread-marks.begin")
	walk.markThreads(t)
	ownerlessCheckpoint(t, "thread-marks.end")
	marksTo := apitest.LastEventID(t, walk.tour.Database)
	ownerlessCheckpoint(t, "answer-lists.begin")
	walk.listAnswers(t)
	ownerlessCheckpoint(t, "answer-lists.end")
	ownerlessCheckpoint(t, "other-routes.begin")
	walk.sendOtherRoutes(t)
	ownerlessCheckpoint(t, "other-routes.end")
	ownerlessCheckpoint(t, "make-private.begin")
	testserver.MadePrivateUntilHeld(t, walk.tour, walk.tour.Project(t))
	ownerlessCheckpoint(t, "make-private.end")
	ownerlessCheckpoint(t, "private-refusals.begin")
	walk.refuseEach(t, true)
	ownerlessCheckpoint(t, "private-refusals.end")
	ownerlessCheckpoint(t, "final-snapshot.begin")
	thread.requireUnchangedSince(t, ownerlessBefore, walkFrom, marksFrom, marksTo)
	ownerlessCheckpoint(t, "final-snapshot.end")
}

func ownerlessCheckpoint(t *testing.T, phase string) {
	t.Helper()
	now := time.Now()
	deadline, hasDeadline := t.Deadline()
	t.Logf("ownerless-checkpoint %s unix_ns=%d deadline_ns=%d has_deadline=%t", phase, now.UnixNano(), deadline.UnixNano(), hasDeadline)
}

// On the fixture and the walk of TestEveryCommentRouteRefusesAnOwnerlessComment, each request
// answers 2xx as it is made, for a comment on an issue, and each read answers each control with its
// own word, under the route's own credential and under each credential of that test that is no
// refusal's. While no project is private, a key sent twice with the post is refused twice rather
// than replayed, and a write of a comment on an issue under that key is answered as a new one and
// claims the key.
//
// The writes of /api/v1 that take a body answer a comment on an issue and, on the follower writes
// and PATCH /api/v1/comments/{id}, one on a project document as follows: a body one byte past the
// route's limit is refused 413; the follower writes, whose handler reads no body, answer an Expect:
// 100-continue body never sent with their final 204 and no 100 Continue; a body cut short of its
// declared length is refused 400 INVALID_JSON without a key and, on the edit, 400
// REQUEST_BODY_UNREADABLE under a key of its own, which then holds no row in request_keys. Each
// keyed write of /api/v1 in the walk, under an invalid key or a key in flight, its body announced
// with Expect: 100-continue and never sent, is refused before any 100 Continue. Over a real
// connection, a keyed edit of a comment on an issue sent whole, after which the client closes its
// side, is answered 200, saves the edit and leaves one row under its key, and a repeat of a key in
// flight sent so with another body is answered 422 KEY_REUSED and changes neither the held key's
// row nor the comment.
func TestEveryCommentRouteAnswersACommentThatHasAnOwner(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	thread.tour.ShareCommentIssue(t)
	walk := newOwnerlessWalk(t, thread)
	walk.readEach(t)
	requireBodyPolicy(t, thread, walk)
	walk.refuseRepeat(t)
}

// On the fixture and the walk of TestEveryCommentRouteRefusesAnOwnerlessComment, every route of a
// comment answers a whole id no row has, and a short id only the post or the reply holds, with the
// 404 the route's table entry names, where the first 8 characters of a comment on an issue are
// answered as its whole id. After those sends, each row of the post's tables that names the post
// or the reply reads as before, and no event they appended names either.
func TestEveryCommentRouteAnswersAnOwnerlessCommentsShortIDAsMissing(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	walk := newOwnerlessWalk(t, thread)
	ownerlessBefore, walkFrom := thread.walkStart(t)
	walk.answerShortIDs(t)
	thread.requireUnchangedSince(t, ownerlessBefore, walkFrom, walkFrom, walkFrom)
}

// On the fixture and the walk of TestEveryCommentRouteRefusesAnOwnerlessComment, the id of a
// direct message that no comment holds is answered on every route exactly as an id no row has,
// under a person's credential, a restricted member's and, on a write that sends a body, a person's
// with a malformed body, which the decoder of /api/v2 answers 400 INVALID_JSON; on a write, under
// the route's own credential naming in Dispatch-Going-Run a run no one recorded, without a key
// and, where its route is keyed, under a key of its own, both 404 GOING_REQUEST_NOT_FOUND, and the
// sight gate's 404 once a project is private; on a keyed write, a person's two sends of it under
// one key are answered as two sends of an id no row has under a key of its own, the second from
// the stored answer with Idempotency-Replayed, and neither once a project is private. Each write
// of the walk under such an id, its body announced with Expect: 100-continue and held until the
// later build's copy of the message commits, reads its body before it answers and is refused 403
// THREAD_FORBIDDEN without a key and, where its route is keyed, under a key of its own, which it
// never claims and under which request_keys then holds no row; the same write of another
// message's id, held and released with no copy, is answered exactly as an id no row holds. The
// state write under the project-naming token is refused 403 PROJECT_SCOPE before it reads its
// body. A write the walk sends with no body sends an empty object under a person's token, which
// its route reads, and on the two followers routes also under the followed session's own token,
// whose body the route's caller rule reads first. No refused write leaves a follower of the copy.
// After every send of the walk, each row of the post's tables that names the post or the reply
// reads as before, and no event the walk appended names either. With the later build's copy of a
// message committed just after the first run's read, a read of the message's id is refused 403
// THREAD_FORBIDDEN by the read just around the handler; a keyed write held at its body until the
// copy commits claims no key before its 403; and a keyed write whose copy commits just after the
// second run's read is refused with no Idempotency-Key named on it and no row in request_keys. A
// repeat whose key's first request is in flight, held at its body until that request has answered
// and the copy has committed, is refused so too and replays nothing.
func TestEveryCommentRouteAnswersAMessagesIDAsNoRowAndRefusesItsCopy(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]func(*testing.T){
		"a read whose copy commits after the first run":         readOfAMessagesIDWhoseCopyCommitsAfterTheFirstRun,
		"a keyed write held at its body":                        keyedWriteHeldAtItsBody,
		"a keyed write whose copy commits after the second run": keyedWriteWhoseCopyCommitsAfterTheSecondRun,
		"a repeat of a key in flight held at its body":          repeatOfAKeyInFlightHeldAtItsBody,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			row(t)
		})
	}
	thread := newOwnerlessThread(t)
	walk := newOwnerlessWalk(t, thread)
	ownerlessBefore, walkFrom := thread.walkStart(t)
	walk.answerAsMissing(t, false)
	walk.holdWrites(t)
	testserver.MadePrivateUntilHeld(t, walk.tour, walk.tour.Project(t))
	walk.answerAsMissing(t, true)
	thread.requireUnchangedSince(t, ownerlessBefore, walkFrom, walkFrom, walkFrom)
}

func (thread ownerlessThread) walkStart(t *testing.T) (map[string]string, int64) {
	testserver.AwaitBackgroundWrites(t, thread.tour.Served)
	return thread.ownerlessRows(t), apitest.LastEventID(t, thread.database)
}

func (thread ownerlessThread) requireUnchangedSince(t *testing.T, before map[string]string, walkFrom, marksFrom, marksTo int64) {
	testserver.AwaitBackgroundWrites(t, thread.tour.Served)
	after := thread.ownerlessRows(t)
	for _, table := range ownerlessTables {
		if before[table] != after[table] {
			t.Errorf("after the walk the rows of %s that name the post or its reply read %s, want them as before: %s", table, after[table], before[table])
		}
	}
	var named []string
	if err := thread.database.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(e.type || ' ' || e.payload::text order by e.id), '{}') from events e
		where e.id > $1 and not (e.type = 'user_thread_state.updated' and e.id > $4 and e.id <= $5) and (strpos(e::text, $2) > 0 or strpos(e::text, $3) > 0)
	`, walkFrom, thread.post, thread.reply, marksFrom, marksTo).Scan(&named); err != nil {
		t.Fatalf("read the events of the walk that name the post or its reply: %v", err)
	}
	if len(named) != 0 {
		t.Errorf("the walk appended events that name the post or its reply, want none: %.3000s", strings.Join(named, "\n"))
	}
}

type heldBody struct {
	reached, release   chan struct{}
	reading, releasing sync.Once
	rest               io.Reader
}

func serveHeld(t *testing.T, handler http.Handler, request *http.Request) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	request.Header.Set("Expect", "100-continue")
	return serveHeldUnannounced(t, handler, request)
}

func serveHeldUnannounced(t *testing.T, handler http.Handler, request *http.Request) (*heldBody, <-chan *httptest.ResponseRecorder) {
	t.Helper()
	body := &heldBody{reached: make(chan struct{}), release: make(chan struct{}), rest: request.Body}
	testcleanup.Add(t, body.Free)
	request.Body = io.NopCloser(body)
	served := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		handler.ServeHTTP(answer, request)
		served <- answer
	}()
	return body, served
}

func (body *heldBody) Read(p []byte) (int, error) {
	body.reading.Do(func() {
		close(body.reached)
		<-body.release
	})
	return body.rest.Read(p)
}

func (body *heldBody) Free() { body.releasing.Do(func() { close(body.release) }) }

func (body *heldBody) wasRead() (struct{}, bool) {
	select {
	case <-body.reached:
		return struct{}{}, true
	default:
		return struct{}{}, false
	}
}

// A delegated write of a comment that has no issue and no document, on each route of a comment the
// delegated-write gate holds, is refused 403 DELEGATION_ONLY_TOKEN by the project check, to which
// the guard leaves a project-scoped credential's write, before the gate reads its body: a
// delegation-only token names exactly one project, and such a comment belongs to none. The body
// sent is no JSON, which the gate answers 400 INVALID_JSON once it reads it, as it answers the same
// write of a comment on an issue of the token's project.
func TestADelegatedWriteOfAnOwnerlessCommentIsRefusedBeforeItsBody(t *testing.T) {
	t.Parallel()
	rig := testserver.NewDelegationAPIRig(t)
	own := testserver.SeedProject(t, rig.BrokerTokenRig, "ACME", "Ownerless delegation")
	ownerless := testserver.SeededID(t, rig.BrokerTokenRig, "comment", "/api/v1/issues/"+own.Issue+"/comments", map[string]any{"body": "A post to one session."})
	apitest.SeedExec(t, rig.Database, "the drop of comments_one_owner_or_session", `alter table comments drop constraint comments_one_owner_or_session`)
	apitest.SeedExec(t, rig.Database, "the comment with no owner", `update comments set issue_key = null, artifact_id = null where id = $1`, ownerless)
	send := func(route core.ApiRouteForTest, id string) *httptest.ResponseRecorder {
		request := rig.Caller.Presenting(t, route.Method, strings.Replace(route.Pattern, "{id}", id, 1), rig.Token, nil)
		request.Body, request.ContentLength = io.NopCloser(strings.NewReader("{")), 1
		request.Header.Set("Content-Type", "application/json")
		return rig.Serve(request)
	}
	gated := 0
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if route.Delegation == "" || route.IDs == nil || route.IDs.Kind != "comment" {
			continue
		}
		gated++
		name := route.Method + " " + route.Pattern
		if refused := send(route, ownerless); refused.Code != http.StatusForbidden || apitest.GateRefusalOf(refused).Code != apitest.DelegationOnlyCode {
			t.Errorf("%s of the comment with no owner: %d %s, want 403 %s", name, refused.Code, refused.Body.String(), apitest.DelegationOnlyCode)
		}
		if control := send(route, own.Comment); control.Code != http.StatusBadRequest || apitest.GateRefusalOf(control).Code != "INVALID_JSON" {
			t.Errorf("%s of the comment on the issue: %d %s, want 400 INVALID_JSON", name, control.Code, control.Body.String())
		}
	}
	if gated == 0 {
		t.Fatal("the delegated-write gate holds no route of a comment")
	}
}

// The reads of the reference graph skip a comment that has no issue and no document, its node and
// its blocks: a reference to or from it, or to or from its block past the event log's cut,
// under the key of the issue it was written on or a key no issue holds, answers 404 on /api/v1 and
// /api/v2. The backlinks of the comment whose block it cites, of that block, of the issue and of the
// document it cites, and the references the issue's and the document's own routes read, list no
// node of it or of its blocks, where they list citer, which cites the issue and the document as the
// post does, and the controls' blocks, which cite the same block. The batched reference read answers
// it, its block and its reply gone, with no name and no tree, and each member of a read of several
// records, on /api/v1 and /api/v2, that names it gives its single read's refusal. No answer holds
// any text of the thread, and a comment on an issue and one on a project document, written as the
// post is, read as they did under their own references and under the key no issue holds, each read
// answering its own word. That holds where the post's node and its reply's are live and where they
// are gone, the two states a comment's node is written in, and where they are visible to their author
// alone, whom the read there is then by.
func TestTheReferenceReadsSkipAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	author := ownerlessReaders[:1]
	for _, stored := range []struct {
		state, visibility string
		readers           []ownerlessReader
	}{
		{"live", "project", ownerlessReaders}, {"gone", "project", author}, {"live", "author", author},
	} {
		t.Run(stored.state+" for the "+stored.visibility, func(t *testing.T) {
			nodes, err := thread.database.Pool.Exec(context.Background(), `
				update graph_nodes set state = $2, visibility = $3 where kind = 'comment' and id = any($1)
			`, []string{thread.post, thread.reply}, stored.state, stored.visibility)
			if err != nil || nodes.RowsAffected() != 2 {
				t.Fatalf("store the nodes of the post and its reply: %d rows, %v, want 2", nodes.RowsAffected(), err)
			}
			thread.requireReferenceReadsSkipIt(t, stored.readers)
		})
	}
}

func (thread ownerlessThread) requireReferenceReadsSkipIt(t *testing.T, readers []ownerlessReader) {
	t.Helper()
	post, tail := thread.ref(thread.post), refs.BlockRef(thread.ref(thread.post), thread.tailBlock)
	kept, keptBlock := thread.ref(thread.kept), refs.BlockRef(thread.ref(thread.kept), thread.keptBlock)
	unheld := thread.project + "-9999"
	for _, reader := range readers {
		for _, version := range []string{"v1", "v2"} {
			references := func(query url.Values) (string, *httptest.ResponseRecorder) {
				path := "/api/" + version + "/references?" + query.Encode()
				return "GET " + path + " as " + reader.name, readTreesAs(thread.handler, path, reader.request)
			}
			for _, key := range []string{thread.issue, unheld} {
				comment := commentRef(key, thread.post)
				block := refs.BlockRef(comment, thread.tailBlock)
				for _, query := range []url.Values{{"to": {comment}}, {"to": {block}}, {"from": {comment}}, {"from": {block}}} {
					step, answer := references(query)
					requireOwnerlessRefused(t, step, answer, http.StatusNotFound, "NOT_FOUND")
				}
			}
			for _, control := range thread.controls {
				for _, ref := range []string{control.ref, commentRef(unheld, control.id)} {
					block := refs.BlockRef(ref, control.tailBlock)
					for _, read := range []struct {
						query url.Values
						word  string
					}{
						{url.Values{"to": {ref}}, control.marker},
						{url.Values{"to": {block}}, control.marker},
						{url.Values{"from": {ref}}, refs.BlockRef(control.ref, control.tailBlock)},
						{url.Values{"from": {block}}, control.marker},
					} {
						step, answer := references(read.query)
						requireControlRead(t, step, answer, read.word)
					}
				}
			}
			for _, cited := range []string{kept, keptBlock, "dispatch://" + thread.issue, thread.document} {
				step, backlinks := references(url.Values{"to": {cited}})
				requireNoOwnerlessText(t, step, backlinks)
				if body := backlinks.Body.String(); backlinks.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) {
					t.Errorf("%s: status=%d body=%s, want 200 naming no node of the post or its reply", step, backlinks.Code, body)
				}
			}
			step, blockLinks := references(url.Values{"to": {keptBlock}})
			for _, control := range thread.controls {
				if body := blockLinks.Body.String(); !strings.Contains(body, control.id) || !strings.Contains(body, control.tailBlock) || !strings.Contains(body, control.marker) {
					t.Errorf("%s: body=%s, want the last block of %s, which cites the block as the post's does", step, body, control.name)
				}
			}
		}

		issueRefs, documentRefs := "/issues/"+thread.issue+"/references", "/artifacts/"+thread.documentID+"/references"
		for path, cites := range map[string]bool{
			"/api/v1" + issueRefs: true, "/api/v2" + issueRefs + "?relation=linked_from": true,
			"/api/v2" + issueRefs + "?relation=links": false, "/api/v2" + issueRefs + "?relation=members": false,
			"/api/v1" + documentRefs: true, "/api/v2" + documentRefs + "?direction=in": true, "/api/v2" + documentRefs + "?direction=out": false,
		} {
			references := readTreesAs(thread.handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, references)
			body := references.Body.String()
			if references.Code != http.StatusOK || strings.Contains(body, thread.post) || strings.Contains(body, thread.reply) ||
				cites && !strings.Contains(body, thread.citer) {
				t.Errorf("%s as %s: status=%d body=%s, want 200 naming no node of the post or its reply, and the comment that cites the owner where it lists those",
					path, reader.name, references.Code, body)
			}
		}
		replied := false
		for _, edge := range apitest.DecodeBody[model.GraphReferences](t, readTreesAs(thread.handler, "/api/v1/references?"+url.Values{"to": {kept}}.Encode(), reader.request)).Edges {
			replied = replied || edge.Node.ID == thread.keptReply
		}
		if !replied {
			t.Errorf("the backlinks of the comment the post cites as %s list no reply of it", reader.name)
		}

		named := []struct{ ref, word string }{{post, ""}, {tail, ""}, {thread.ref(thread.reply), ""}, {kept, keptText}}
		for _, control := range thread.controls {
			named = append(named, struct{ ref, word string }{control.ref, control.marker}, struct{ ref, word string }{refs.BlockRef(control.ref, control.tailBlock), control.marker})
		}
		cited := make([]string, len(named))
		for index, name := range named {
			cited[index] = name.ref
		}
		for _, path := range []string{"/api/v1/reference-targets?", "/api/v2/reference-targets?"} {
			answer := readTreesAs(thread.handler, path+url.Values{"ref": cited}.Encode(), reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, answer)
			var targets []displaymodel.ReferenceTarget
			if strings.HasPrefix(path, "/api/v1/") {
				targets = apitest.DecodeBody[displaymodel.ReferenceTargets](t, answer).Targets
			} else {
				targets = apitest.DecodeBody[core.PageForTest[displaymodel.ReferenceTarget]](t, answer).Items
			}
			if answer.Code != http.StatusOK || len(targets) != len(named) {
				t.Errorf("%s as %s: status=%d body=%s, want one member per reference", path, reader.name, answer.Code, answer.Body.String())
				continue
			}
			for index, target := range targets {
				switch want := named[index]; {
				case want.word == "" && (!target.Gone || target.Name != "" || target.TextTree != nil || target.Author != nil):
					t.Errorf("%s as %s: the member of %s is %#v, want it gone with no name, tree or author", path, reader.name, want.ref, target)
				case want.word != "" && (target.Gone || !strings.Contains(target.Name, want.word)):
					t.Errorf("%s as %s: the member of %s is %#v, want its name holding %q", path, reader.name, want.ref, target, want.word)
				}
			}
		}

		reads := []string{
			"/api/v1/comments/" + thread.post,
			"/api/v1/references?" + url.Values{"to": {tail}}.Encode(),
			"/api/v1/reference-targets?" + url.Values{"ref": {post}}.Encode(),
			"/api/v1/comments/" + thread.kept,
		}
		words := []string{`"THREAD_FORBIDDEN"`, "", "", keptText}
		for _, control := range thread.controls {
			reads, words = append(reads, "/api/v1/comments/"+control.id), append(words, control.marker)
		}
		for _, version := range []string{"v1", "v2"} {
			step := "the read of several records on /api/" + version + " as " + reader.name
			several := readTreesAs(thread.handler, apitest.ReferenceReadsOf(version, reads...), reader.request)
			requireNoOwnerlessText(t, step, several)
			members := apitest.DecodeBody[core.PageForTest[graph.ReferenceReadForTest]](t, several).Items
			statuses := make([]int, len(members))
			for index, member := range members {
				statuses[index] = member.Status
			}
			want := []int{http.StatusForbidden, http.StatusNotFound, http.StatusOK, http.StatusOK, http.StatusOK, http.StatusOK}
			if several.Code != http.StatusOK || !slices.Equal(statuses, want) {
				t.Errorf("%s: status=%d body=%s, want its members answered %v", step, several.Code, several.Body.String(), want)
				continue
			}
			for index, word := range words {
				if !strings.Contains(string(members[index].Body), word) {
					t.Errorf("%s: the member %s answered %s, want it holding %s", step, reads[index], members[index].Body, word)
				}
			}
			var gone displaymodel.ReferenceTargets
			if err := json.Unmarshal(members[2].Body, &gone); err != nil || len(gone.Targets) != 1 || !gone.Targets[0].Gone {
				t.Errorf("%s: its names read answered %s (%v), want the post gone", step, members[2].Body, err)
			}
		}
	}
}

// An id written short names no comment that has no issue and no document: a prefix the post of the
// ownerless thread shares with one comment on an issue names that comment, as a route's id and as a
// reference under the issue's key, and one it shares with two answers 409 ID_AMBIGUOUS listing
// those two alone, as a route's id, as a reference under the issue's key, and as the comment of a
// question map on /api/v1 and of the asks of /api/v2, with no text of it among their first lines.
func TestAShortIDSkipsAnOwnerlessComment(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	handler, issue := thread.handler, thread.issue
	one, every := thread.post[:13], thread.post[:8]
	group := []byte(thread.post[9:13])
	if group[0] == '0' {
		group[0] = '1'
	} else {
		group[0] = '0'
	}
	alongside, apart := one+"-4000-8000-000000000002", every+"-"+string(group)+"-4000-8000-000000000003"
	for id, body := range map[string]string{alongside: "A first remark on the issue.", apart: "A second remark on the issue."} {
		apitest.SeedExec(t, thread.database, "a comment on the issue that shares a prefix with the post",
			`insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`, id, issue, apitest.IdPrefixAuthor, body)
	}
	both := []string{alongside, apart}
	slices.Sort(both)
	reference := func(prefix string) string {
		return url.Values{"to": {commentRef(issue, prefix)}}.Encode()
	}

	for _, reader := range ownerlessReaders {
		for _, path := range []string{"/api/v1/comments/" + one, "/api/v2/comments/" + one, "/api/v1/references?" + reference(one), "/api/v2/references?" + reference(one)} {
			answer := readTreesAs(handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, answer)
			var named string
			switch {
			case strings.Contains(path, "/references?"):
				named = apitest.DecodeBody[model.GraphReferences](t, answer).Node.ID
			case strings.HasPrefix(path, "/api/v1/"):
				named = apitest.DecodeBody[struct{ Comment struct{ ID string } }](t, answer).Comment.ID
			default:
				named = apitest.DecodeBody[struct{ ID string }](t, answer).ID
			}
			if answer.Code != http.StatusOK || named != alongside {
				t.Errorf("%s as %s: status=%d body=%s, want 200 and the comment on the issue that carries the prefix", path, reader.name, answer.Code, answer.Body.String())
			}
		}
		for _, path := range []string{
			"/api/v1/comments/" + every, "/api/v2/comments/" + every,
			"/api/v1/references?" + reference(every), "/api/v2/references?" + reference(every),
			"/api/v1/references/questions?" + url.Values{"kind": {"comment"}, "id": {every}}.Encode(),
			"/api/v2/asks?" + url.Values{"source": {"comment:" + every}}.Encode(),
		} {
			ambiguous := readTreesAs(handler, path, reader.request)
			requireNoOwnerlessText(t, path+" as "+reader.name, ambiguous)
			answer := apitest.DecodeBody[core.AmbiguousIDErrorForTest](t, ambiguous)
			ids := make([]string, len(answer.Candidates))
			for index, candidate := range answer.Candidates {
				ids[index] = candidate.ID
			}
			slices.Sort(ids)
			if ambiguous.Code != http.StatusConflict || answer.Code != "ID_AMBIGUOUS" || !slices.Equal(ids, both) {
				t.Errorf("%s as %s: status=%d body=%s, want 409 ID_AMBIGUOUS listing the two comments on the issue alone",
					path, reader.name, ambiguous.Code, ambiguous.Body.String())
			}
		}
	}
}

func TestBlockTextsLeavesOutAnOwnerlessCommentsBlock(t *testing.T) {
	t.Parallel()
	thread := newOwnerlessThread(t)
	text := func(comment, block string) (string, bool) {
		t.Helper()
		var node string
		if err := thread.database.Pool.QueryRow(context.Background(), `
			select node_id from comment_blocks where comment_id = $1 and block_id = $2
		`, comment, block).Scan(&node); err != nil {
			t.Fatalf("read the node of block %s of comment %s: %v", block, comment, err)
		}
		target := refs.Target{Kind: refs.ItemComment.BlockKind(), ID: node}
		texts, _, err := refs.BlockTexts(context.Background(), thread.database.Pool, apitest.RecordedReader(t, thread.database.Pool, model.Actor{Kind: "user", ID: "alice"}), []refs.Target{target})
		if err != nil {
			t.Fatalf("read the text of block %s of comment %s: %v", block, comment, err)
		}
		read, answered := texts[target]
		return read, answered
	}
	if read, answered := text(thread.post, thread.tailBlock); answered {
		t.Errorf("the ownerless comment's block answers %q, want no text", read)
	}
	for _, control := range thread.controls {
		if read, answered := text(control.id, control.tailBlock); !answered || !strings.Contains(read, control.marker) {
			t.Errorf("the block of %s answers %q (answered %t), want its text", control.name, read, answered)
		}
	}
}
