package store_test

import (
	"bytes"
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedFirstCarryMigration is mirror_carry_arm, the first migration from which a mirror carries a
// base write: from its commit on, a base write of a message inserts the comment of the same id.
const movedFirstCarryMigration = 20261227170109

// movedPostID is the uuid of the n-th post a moved posts' test writes.
func movedPostID(n int) string { return fmt.Sprintf("00000000-0000-4000-8000-%012d", n) }

// openMovedPostMigrations is a database migrated through the base this release stands on, holding
// project MIRROR and its issue MIRROR-1 (newMirrorPosts), and every migration of this release
// above that base, in the order the runner applies them, for the test to apply one at a time.
func openMovedPostMigrations(t *testing.T) (*mirrorPosts, []int) {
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

// baseCommentReply writes comment id as the base's comment route writes a reply to comment parent,
// on the parent's issue: a reply to a post the base reads among the issue's comments.
func (p *mirrorPosts) baseCommentReply(id, parent, body string) {
	p.t.Helper()
	p.exec("the base's comment reply "+id, `
		insert into comments (id, issue_key, author, body, reply_to)
		select $1, issue_key, $2, $3, id from comments where id = $4`, id, mirrorBob, body, parent)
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

// expectCommentMark holds comments.moved of comment id to want.
func (p *mirrorPosts) expectCommentMark(what, id string, want bool) {
	p.t.Helper()
	if marked := p.value(p.t, `select moved::text from comments where id = $1`, id); marked != strconv.FormatBool(want) {
		p.t.Errorf("%s: comment %s reads moved %s, want %t", what, id, marked, want)
	}
}

// TestEveryCommentOfAMovedPostCarriesTheMark writes moved posts as the base and release 1 write
// them, on a database it migrates one migration at a time, and reads the mark of each comment right
// after the write that makes it (comments.moved).
//   - Before the migrations, the base writes a post.
//   - After each migration from the arm (movedFirstCarryMigration) to the newest, before the copy
//     (store.CopyMovedPosts), the base writes by SQL a message, a reply to it, and a comment reply to
//     the comment the mirror inserted for the message, as its comment route writes one: each comment
//     is marked.
//   - After the copy, every comment that has a message of the same id is marked, and so are the
//     comment of a base message, and a release-1 reply in a moved thread, which the mirror carries to
//     the message side.
//   - A release-1 post that starts a conversation through a comment route and a reply in that
//     thread, written as the route's insert writes them, and a post that starts a conversation
//     through each comment-backed message route, sent to the Dispatch API cmd/dispatch builds, are
//     unmarked.
//
// Production change that fails it: the mark's trigger committed after the arm (the base's comment
// reply written in between is unmarked), the trigger dropped (the release-1 reply in a moved thread
// is unmarked and not carried), or a comment-backed message route's insert that marks a post that
// starts a conversation.
func TestEveryCommentOfAMovedPostCarriesTheMark(t *testing.T) {
	t.Parallel()
	p, migrations := openMovedPostMigrations(t)
	posts := 0
	post := func() string {
		posts++
		return movedPostID(posts)
	}

	stored := post()
	p.baseMessage(stored, "MIRROR-1", "The stored post.")

	p.migrateOneAtATime(migrationsIn(migrations, 0, movedFirstCarryMigration), nil)
	p.migrateOneAtATime(migrationsIn(migrations, movedFirstCarryMigration, math.MaxInt), func(version int) {
		at := func(what string) string { return fmt.Sprintf("after migration %d, %s", version, what) }
		message, reply, commentReply := post(), post(), post()
		p.baseMessage(message, "MIRROR-1", "A message the base writes in the migration window.")
		p.expectCommentMark(at("the comment of the base's message"), message, true)
		p.baseReply(reply, message, "A reply the base writes in the migration window.")
		p.expectCommentMark(at("the comment of the base's reply"), reply, true)
		p.baseCommentReply(commentReply, message, "A comment reply the base writes in the migration window.")
		p.expectCommentMark(at("the base's comment reply to the comment the mirror inserted"), commentReply, true)
	})
	storetest.CopyMovedPosts(t, p.database)

	if unmarked := p.values(`select c.id::text from comments c join messages m on m.id = c.id where not c.moved order by c.id`); len(unmarked) != 0 {
		t.Errorf("after the copy the comments %v, each of a message of the same id, are unmarked, want every one marked", unmarked)
	}
	p.expectCommentMark("the comment the copy wrote of the stored post", stored, true)

	written := post()
	p.baseMessage(written, "MIRROR-1", "A message the base writes after the copy.")
	p.expectCommentMark("the comment of the base's message after the copy", written, true)

	reply := post()
	p.releaseOnePost(reply, "MIRROR-1", "", stored, "A reply release 1 writes in the moved thread.")
	p.expectCommentMark("release 1's reply in a moved thread", reply, true)
	if carried := p.value(t, `select exists (select from messages where id = $1)::text`, reply); carried != "true" {
		t.Errorf("release 1's reply in a moved thread has no message of its id, want the mirror to carry it")
	}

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
	for _, unmarked := range []struct{ what, id string }{
		{"release 1's post that starts a conversation through a comment route", started},
		{"a reply in a thread release 1 started", threadReply},
		{"release 1's post that starts a conversation through POST /api/v1/issues/{key}/messages", issueMessage},
		{"release 1's direct post that starts a conversation through POST /api/v1/agents/{session_id}/messages", directMessage},
	} {
		p.expectCommentMark(unmarked.what, unmarked.id, false)
		if carried := p.value(t, `select exists (select from messages where id = $1)::text`, unmarked.id); carried != "false" {
			t.Errorf("%s has a message of its id, want none", unmarked.what)
		}
	}
}
