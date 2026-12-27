package store_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedFirstCarryMigration is mirror_carry_arm, the first migration from which a mirror carries a
// base write: from its commit on, a base write of a message inserts the comment of the same id.
const movedFirstCarryMigration = 20261224170109

// movedPostID is the uuid of the n-th post a moved posts' test writes.
func movedPostID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// windowOf is the embeddings id of window suffix of post id on side, "message" or "comment".
func windowOf(side, id, suffix string) string { return side + "/" + id + "#" + suffix }

// openMovedWindowPosts is a database migrated through the base this release stands on, holding
// project MIRROR and its issue MIRROR-1 (newMirrorPosts), and every migration of this release
// above that base, in the order the runner applies them, for the test to apply one at a time.
func openMovedWindowPosts(t *testing.T) (*mirrorPosts, []int) {
	t.Helper()
	p := newMirrorPosts(t, store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration))
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	var versions []int
	for _, entry := range entries {
		digits, _, _ := strings.Cut(entry.Name(), "_")
		version, err := strconv.Atoi(digits)
		if err == nil && strings.HasSuffix(entry.Name(), ".up.sql") && version > storetest.MovedPostsBaseMigration {
			versions = append(versions, version)
		}
	}
	slices.Sort(versions)
	return p, versions
}

// migrationsIn is each of versions from first, inclusive, to end, exclusive.
func migrationsIn(versions []int, first, end int) []int {
	var in []int
	for _, version := range versions {
		if version >= first && version < end {
			in = append(in, version)
		}
	}
	return in
}

// migrateOneAtATime applies each of versions in turn, one run of the runner each, as boots that
// each bring one more migration would, and calls after, where it is not nil, once each has
// committed.
func (p *mirrorPosts) migrateOneAtATime(versions []int, after func(version int)) {
	p.t.Helper()
	for _, version := range versions {
		if err := p.database.MigrateThrough(p.ctx, version); err != nil {
			p.t.Fatalf("apply migration %d: %v", version, err)
		}
		if after != nil {
			after(version)
		}
	}
}

// exec runs one statement on its own and answers the rows it changed.
func (p *mirrorPosts) exec(what, statement string, args ...any) int64 {
	p.t.Helper()
	tag, err := p.database.Pool.Exec(p.ctx, statement, args...)
	if err != nil {
		p.t.Fatalf("%s: %v", what, err)
	}
	return tag.RowsAffected()
}

// values is the one text column query answers, row by row.
func (p *mirrorPosts) values(query string, args ...any) []string {
	p.t.Helper()
	rows, err := p.database.Pool.Query(p.ctx, query, args...)
	if err != nil {
		p.t.Fatalf("read %q: %v", query, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		p.t.Fatalf("read %q: %v", query, err)
	}
	return values
}

// baseMessage writes message id on issue as the base's message route writes a post, by SQL alone.
func (p *mirrorPosts) baseMessage(id, issue, body string) {
	p.t.Helper()
	p.exec("the base's message "+id, `insert into messages (id, issue_key, author, body) values ($1, $2, $3, $4)`, id, issue, mirrorAlice, body)
}

// baseReply writes message id as the base writes a reply to message parent, on the parent's issue.
func (p *mirrorPosts) baseReply(id, parent, body string) {
	p.t.Helper()
	p.exec("the base's reply "+id, `
		insert into messages (id, issue_key, author, body, in_reply_to)
		select $1, issue_key, $2, $3, id from messages where id = $4`, id, mirrorBob, body, parent)
}

// baseDirectMessage writes message id as the base writes a direct message to session: no issue, and
// the session as its target.
func (p *mirrorPosts) baseDirectMessage(id, session, body string) {
	p.t.Helper()
	p.exec("the base's direct message "+id, `insert into messages (id, author, body, target) values ($1, $2, $3, 'session:' || $4)`,
		id, mirrorAlice, body, session)
}

// baseCommentReply writes comment id as the base's comment route writes a reply to comment parent,
// on the parent's issue: a reply to a post the base reads among the issue's comments.
func (p *mirrorPosts) baseCommentReply(id, parent, body string) {
	p.t.Helper()
	p.exec("the base's comment reply "+id, `
		insert into comments (id, issue_key, author, body, reply_to)
		select $1, issue_key, $2, $3, id from comments where id = $4`, id, mirrorBob, body, parent)
}

// baseWindow writes window suffix of post id on side, "message" or "comment", with text, as the
// base's block-index tick writes one: the owner's state stamped beside it, and the window through
// embeddings_enqueue_window.
func (p *mirrorPosts) baseWindow(side, id, suffix, text string) {
	p.t.Helper()
	p.exec("the base's window "+windowOf(side, id, suffix), `
		with stamped as (
			insert into embedding_window_states (kind, owner_key, block_state, written_at)
			values ($1, $2, 'base', now())
			on conflict (kind, owner_key) do update set written_at = excluded.written_at
		)
		select embeddings_enqueue_window($1, $2 || '#' || $3, $4, array[$3])`, side+"_block", side+"/"+id, suffix, text)
}

// embedWindow gives window id of kind the vector of value in every dimension, made by model, at
// the window's current text, as an embed scan commits one (embedqueue's commitEmbeddingChunk).
func (p *mirrorPosts) embedWindow(kind, id, model string, value float32) {
	p.t.Helper()
	if changed := p.exec("embed window "+id, `
		update embeddings e
		set embedding = array_fill($4::real, array[1536])::vector, embedded_hash = e.content_hash, model = $3,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		where e.kind = $1 and e.id = $2`, kind, id, model, value); changed != 1 {
		p.t.Fatalf("embed window %s of kind %s: changed %d rows, want 1", id, kind, changed)
	}
}

// releaseOnePost writes comment id as release 1's comment routes write a post, with the columns
// api's queueCommentRow names, among which is no mark: on issue, or with none to session, and in
// reply to comment parent where parent is not empty.
func (p *mirrorPosts) releaseOnePost(id, issue, session, parent, body string) {
	p.t.Helper()
	p.exec("release 1's post "+id, `
		insert into comments (id, issue_key, direct_session_id, author, body, reply_to, answers, created_at, send_key_form)
		values ($1, nullif($2, ''), nullif($3, ''), $4, $5, nullif($6, '')::uuid, nullif($6, '')::uuid, now(),
		        case when $2 = '' then 'message' else 'comment' end)`,
		id, issue, session, mirrorBob, body, parent)
}

// index indexes the blocks of post id of kind as the block-index tick indexes an owed item.
func (p *mirrorPosts) index(kind refs.ItemKind, id string) {
	p.t.Helper()
	if indexed, err := refs.IndexOwedItemBlocks(p.ctx, p.database.Pool, refs.OwedItemBlock{Kind: kind, ID: id}, mirrorOrigins); err != nil || !indexed {
		p.t.Fatalf("index %s %s: %t (%v)", kind, id, indexed, err)
	}
}

// windows writes the windows of post id of kind as the window arm does, in a transaction of its
// own.
func (p *mirrorPosts) windows(kind refs.ItemKind, id string) {
	p.t.Helper()
	p.write(fmt.Sprintf("the windows of %s %s", kind, id), func(tx pgx.Tx) error {
		written, err := refs.WriteItemWindows(p.ctx, tx, kind, id)
		if err == nil && !written {
			err = errors.New("the window arm wrote no window")
		}
		return err
	})
}

// messageRoutes is the Dispatch API on p's database, built as cmd/dispatch builds it (api.NewDeps
// and api.Register) with no listener and no NATS, so its writes commit and send nothing. A request
// names its person in identity.UserHeader. The server ends with the test, before the pool closes.
func (p *mirrorPosts) messageRoutes() http.Handler {
	p.t.Helper()
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		p.t.Fatalf("parse the shared agent token: %v", err)
	}
	caller := identity.HeaderIdentity{People: peoplestore.NewPgPeopleStore(p.database.Pool, auth.SingleSigningKey("signing-key"), nil)}
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: p.database, Events: broker, Identity: caller, Origins: mirrorOrigins, Settle: 20 * time.Millisecond})
	p.t.Cleanup(func() {
		if err := documents.Shutdown(p.ctx); err != nil {
			p.t.Errorf("shut the document service down: %v", err)
		}
	})
	deps, err := api.NewDeps(api.DepsInput{
		Store: p.database, Identity: caller, AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: broker,
	})
	if err != nil {
		p.t.Fatalf("build the Dispatch API's dependencies: %v", err)
	}
	routes := http.NewServeMux()
	p.t.Cleanup(api.Register(routes, p.t.Context(), deps).Wait)
	return routes
}

// postThrough sends body to POST path on routes as person alice and answers the id of the post
// the route answers 201 with.
func (p *mirrorPosts) postThrough(routes http.Handler, path string, body map[string]any) string {
	p.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		p.t.Fatalf("encode the body of POST %s: %v", path, err)
	}
	request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set(identity.UserHeader, "alice")
	answer := httptest.NewRecorder()
	routes.ServeHTTP(answer, request)
	var post struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &post); answer.Code != http.StatusCreated || err != nil || post.ID == "" {
		p.t.Fatalf("POST %s answered %d %s, want 201 with the post", path, answer.Code, answer.Body.String())
	}
	return post.ID
}

// copyMovedVectors runs the vector copy (docs.CopyMovedEmbeddings) until it answers done.
func (p *mirrorPosts) copyMovedVectors() {
	p.t.Helper()
	for runs := 1; ; runs++ {
		done, err := docs.CopyMovedEmbeddings(p.ctx, p.database.Pool)
		if err != nil {
			p.t.Fatalf("run the vector copy: %v", err)
		}
		if done {
			return
		}
		if runs == movedCopyRuns {
			p.t.Fatalf("the vector copy is not done after %d runs", movedCopyRuns)
		}
	}
}

// embedPending runs the embed queue (embedqueue.ProcessBatch) with deps until a batch embeds
// nothing: each batch claims the pending rows that are due and settles them with their vectors.
func (p *mirrorPosts) embedPending(deps embedqueue.Deps) {
	p.t.Helper()
	for batches := 1; ; batches++ {
		succeeded, failed, _, _, err := embedqueue.ProcessBatch(p.ctx, deps)
		if err != nil || failed != 0 {
			p.t.Fatalf("embed the pending windows: %d failed (%v)", failed, err)
		}
		if succeeded == 0 {
			return
		}
		if batches == 100 {
			p.t.Fatal("the embed queue never emptied")
		}
	}
}

// expectCommentMark holds comments.moved of comment id to want.
func (p *mirrorPosts) expectCommentMark(what, id string, want bool) {
	p.t.Helper()
	if marked := p.value(p.t, `select moved::text from comments where id = $1`, id); marked != strconv.FormatBool(want) {
		p.t.Errorf("%s: comment %s reads moved %s, want %t", what, id, marked, want)
	}
}

// expectWindowMarks holds the comment_block windows of comment id to exactly suffixes, each marked
// as want.
func (p *mirrorPosts) expectWindowMarks(what, id string, want bool, suffixes ...string) {
	p.t.Helper()
	var held []string
	for _, window := range p.values(`
		select split_part(id, '#', 2) || '=' || moved::text from embeddings
		where kind = 'comment_block' and split_part(id, '#', 1) = 'comment/' || $1 order by id`, id) {
		suffix, marked, _ := strings.Cut(window, "=")
		held = append(held, suffix)
		if marked != strconv.FormatBool(want) {
			p.t.Errorf("%s: window %s reads moved %s, want %t", what, windowOf("comment", id, suffix), marked, want)
		}
	}
	if !slices.Equal(held, suffixes) {
		p.t.Errorf("%s: comment %s holds the comment_block windows %v, want %v", what, id, held, suffixes)
	}
}

// expectEveryWindowMarkedAsItsComment holds every comment_block window to its comment's mark: a
// window of a moved post marked, and a window of any other comment unmarked.
func (p *mirrorPosts) expectEveryWindowMarkedAsItsComment(what string) {
	p.t.Helper()
	for _, window := range p.values(`
		select e.id || ' reads moved ' || e.moved::text || ' where its comment reads ' || c.moved::text
		from embeddings e join comments c on c.id::text = split_part(split_part(e.id, '#', 1), '/', 2)
		where e.kind = 'comment_block' and e.moved <> c.moved order by e.id`) {
		p.t.Errorf("%s: window %s", what, window)
	}
}

// TestEveryWindowOfAMovedPostCarriesTheMark writes moved posts as the base and release 1 write
// them, on a database it migrates one migration at a time, and reads the mark of each comment and
// each comment_block window right after the write that makes it (comments.moved, embeddings.moved).
//   - Before the migrations, the base writes a post it indexes and windows, its window pending, and
//     a post whose window holds a vector.
//   - After each migration from the arm (movedFirstCarryMigration) to the newest, before the copy
//     (store.CopyMovedPosts), the base writes by SQL a message, a reply to it, the message's window,
//     a comment_block window of the comment the mirror inserted for the message, as its tick writes
//     one, and a comment reply to that comment, as its comment route writes one: each comment and
//     window is marked.
//   - After the copy, every comment that has a message of the same id is marked, and so are the park
//     twin of the pending window and the vector copy's twin of the embedded one; a base message and
//     its window, and a base edit of it that adds a window, written by SQL; a release-1 reply in a
//     moved thread, which the mirror carries to the message side, and its windows; and a release-1
//     edit that adds a window id. The coverage pass's drop of another embedder's vectors and the
//     queue's claim and settle that embed them again leave every window of a moved post marked.
//   - A release-1 post that starts a conversation through a comment route and a reply in that
//     thread, written as the route's insert writes them, and a post that starts a conversation
//     through each comment-backed message route, sent to the Dispatch API cmd/dispatch builds, are
//     unmarked, and so are their windows.
//
// Production change that fails it: the mark's triggers committed after the arm (the base's
// comment reply and comment window written in between are unmarked), the embeddings trigger dropped
// (the new window of an edited moved post is unmarked), the comments trigger dropped (the release-1
// reply in a moved thread is unmarked and not carried), or a comment-backed message route's insert
// that marks a post that starts a conversation.
func TestEveryWindowOfAMovedPostCarriesTheMark(t *testing.T) {
	t.Parallel()
	p, migrations := openMovedWindowPosts(t)
	posts := 0
	post := func() string {
		posts++
		return movedPostID(posts)
	}

	stored, embedded := post(), post()
	p.baseMessage(stored, "MIRROR-1", "The stored post.")
	p.write("the base's index and windows of "+stored, func(tx pgx.Tx) error {
		if err := storetest.IndexBaseMessage(p.ctx, tx, stored, time.Now(), mirrorOrigins); err != nil {
			return err
		}
		return storetest.WindowBaseMessage(p.ctx, tx, stored)
	})
	p.baseMessage(embedded, "MIRROR-1", "The embedded post.")
	p.baseWindow("message", embedded, "b1", "The embedded post.")
	p.embedWindow("message_block", windowOf("message", embedded, "b1"), "base-model", 0.5)

	p.migrateOneAtATime(migrationsIn(migrations, 0, movedFirstCarryMigration), nil)
	p.migrateOneAtATime(migrationsIn(migrations, movedFirstCarryMigration, math.MaxInt), func(version int) {
		at := func(what string) string { return fmt.Sprintf("after migration %d, %s", version, what) }
		message, reply, commentReply := post(), post(), post()
		p.baseMessage(message, "MIRROR-1", "A message the base writes in the migration window.")
		p.expectCommentMark(at("the comment of the base's message"), message, true)
		p.baseReply(reply, message, "A reply the base writes in the migration window.")
		p.expectCommentMark(at("the comment of the base's reply"), reply, true)
		p.baseWindow("message", message, "b1", "A message the base writes in the migration window.")
		p.baseWindow("comment", message, "b1", "A message the base writes in the migration window.")
		p.expectWindowMarks(at("the base's comment_block window of the comment the mirror inserted"), message, true, "b1")
		p.baseCommentReply(commentReply, message, "A comment reply the base writes in the migration window.")
		p.expectCommentMark(at("the base's comment reply to the comment the mirror inserted"), commentReply, true)
	})
	storetest.CopyMovedPosts(t, p.database)
	p.expectEveryWindowMarkedAsItsComment("after the copy")

	if unmarked := p.values(`select c.id::text from comments c join messages m on m.id = c.id where not c.moved order by c.id`); len(unmarked) != 0 {
		t.Errorf("after the copy the comments %v, each of a message of the same id, are unmarked, want every one marked", unmarked)
	}
	p.expectCommentMark("the comment the copy wrote of the stored post", stored, true)
	p.expectWindowMarks("the park twin of the stored post's pending window", stored, true, "b1")
	p.copyMovedVectors()
	p.expectWindowMarks("the vector copy's twin of the embedded post's window", embedded, true, "b1")

	written := post()
	p.baseMessage(written, "MIRROR-1", "A message the base writes after the copy.")
	p.expectCommentMark("the comment of the base's message after the copy", written, true)
	p.baseWindow("message", written, "b1", "A message the base writes after the copy.")
	p.expectWindowMarks("the twin of the base's window after the copy", written, true, "b1")
	p.baseEdit(written, "A message the base edits after the copy.\n\nIts second paragraph.")
	p.baseWindow("message", written, "b1", "A message the base edits after the copy.")
	p.baseWindow("message", written, "b2", "Its second paragraph.")
	p.expectWindowMarks("the twins of the base's windows of its edit", written, true, "b1", "b2")

	reply := post()
	p.releaseOnePost(reply, "MIRROR-1", "", stored, "A reply release 1 writes in the moved thread.")
	p.expectCommentMark("release 1's reply in a moved thread", reply, true)
	if carried := p.value(t, `select exists (select from messages where id = $1)::text`, reply); carried != "true" {
		t.Errorf("release 1's reply in a moved thread has no message of its id, want the mirror to carry it")
	}
	p.index(refs.ItemComment, reply)
	p.windows(refs.ItemComment, reply)
	p.expectWindowMarks("the windows of release 1's reply in a moved thread", reply, true, "b1")

	p.releaseOneEdit(stored, "The stored post.\n\n# A part release 1 adds\n\nIts own window.")
	p.windows(refs.ItemComment, stored)
	p.expectWindowMarks("the windows of release 1's edit of the stored post, the second a new window id", stored, true, "b1", "b2")

	deps := embedqueue.Deps{Store: p.database, Embedder: embed.NewDev()}
	if err := embedqueue.Cover(p.ctx, deps); err != nil {
		t.Fatalf("run the coverage pass: %v", err)
	}
	if cleared := p.value(t, `select (embedding is null)::text from embeddings where kind = 'comment_block' and id = $1`,
		windowOf("comment", embedded, "b1")); cleared != "true" {
		t.Errorf("the coverage pass left the base-model vector of %s, want it dropped for the configured embedder", windowOf("comment", embedded, "b1"))
	}
	p.expectEveryWindowMarkedAsItsComment("after the coverage pass dropped another embedder's vectors")
	p.embedPending(deps)
	if model := p.value(t, `select coalesce(model, '<none>') from embeddings where kind = 'comment_block' and id = $1`,
		windowOf("comment", embedded, "b1")); model != deps.Embedder.Identity() {
		t.Errorf("after the queue's batches %s holds a vector of %s, want one of %s", windowOf("comment", embedded, "b1"), model, deps.Embedder.Identity())
	}
	p.expectEveryWindowMarkedAsItsComment("after the queue claimed and settled every pending window")

	started, threadReply := post(), post()
	p.releaseOnePost(started, "MIRROR-1", "", "", "A conversation release 1 starts on the issue.")
	p.releaseOnePost(threadReply, "MIRROR-1", "", started, "A reply in the thread release 1 started.")
	routes := p.messageRoutes()
	issueMessage := p.postThrough(routes, "/api/v1/issues/MIRROR-1/messages", map[string]any{
		"body": "A conversation release 1's issue message route starts.",
	})
	directMessage := p.postThrough(routes, "/api/v1/agents/s-direct/messages", map[string]any{
		"body": "A direct conversation release 1's agent message route starts.", "delivery": "steer",
	})
	for _, unmarked := range []struct {
		what, id     string
		routeIndexed bool
	}{
		{"release 1's post that starts a conversation through a comment route", started, false},
		{"a reply in a thread release 1 started", threadReply, false},
		{"release 1's post that starts a conversation through POST /api/v1/issues/{key}/messages", issueMessage, true},
		{"release 1's direct post that starts a conversation through POST /api/v1/agents/{session_id}/messages", directMessage, true},
	} {
		p.expectCommentMark(unmarked.what, unmarked.id, false)
		if !unmarked.routeIndexed {
			p.index(refs.ItemComment, unmarked.id)
		}
		p.windows(refs.ItemComment, unmarked.id)
		p.expectWindowMarks("the windows of "+unmarked.what, unmarked.id, false, "b1")
		if carried := p.value(t, `select exists (select from messages where id = $1)::text`, unmarked.id); carried != "false" {
			t.Errorf("%s has a message of its id, want none", unmarked.what)
		}
	}
	p.expectEveryWindowMarkedAsItsComment("at the end")
}
