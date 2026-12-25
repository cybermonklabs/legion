package store_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedParkedAt is the fixed far-future time the parking trigger gives a pending message-side row.
var movedParkedAt = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// movedTestVector is a vector of the dimensions meaning_vectors takes, for a window's embed.
const movedTestVector = `array_fill(0.25::real, array[1536])::vector`

// movedWindow is one window row of embeddings as the test reads it.
type movedWindow struct {
	found                bool
	embedded, current    bool
	model                *string
	contentHash          string
	nextAttemptAt        time.Time
	due, pending, parked bool
}

// movedWindowID is the id of the first window of post on the side kind names: message/<id>#b1 or
// comment/<id>#b1, or the post's own id for its whole-text message row.
func movedWindowID(kind, post string) string {
	switch kind {
	case "message_block":
		return "message/" + post + "#b1"
	case "comment_block":
		return "comment/" + post + "#b1"
	}
	return post
}

// readMovedWindow reads the first window of post on the side kind names (movedWindowID).
func readMovedWindow(t *testing.T, ctx context.Context, database *store.Store, kind, post string) movedWindow {
	t.Helper()
	var w movedWindow
	err := database.Pool.QueryRow(ctx, `
		select embedding is not null, embedded_hash is not distinct from content_hash, model, content_hash, next_attempt_at,
		       next_attempt_at <= now(), embedded_hash is distinct from content_hash and not dead,
		       next_attempt_at = '9999-12-31 00:00:00+00'
		from embeddings where kind = $1 and id = $2`, kind, movedWindowID(kind, post)).
		Scan(&w.embedded, &w.current, &w.model, &w.contentHash, &w.nextAttemptAt, &w.due, &w.pending, &w.parked)
	if err == nil {
		w.found = true
	} else if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the %s window of %s: %v", kind, post, err)
	}
	return w
}

// TestAPendingMessageWindowIsParked writes windows of moved posts as the base writes them, before
// and after the migrations, and reads where each build's scan finds them: a pending message-side
// row is parked at the fixed far-future time, so only its comment-side twin is ever claimed.
//   - Each window pending at the migration has a claimable twin with no vector, and meaning_vectors
//     holds no row of the twin; a window claimed at the migration gives a twin due at the claim's
//     next_attempt_at, and an update shaped like extendClaim's on the parked row moves the twin's
//     next_attempt_at later.
//   - A message_block window written after the migrations is parked and its twin eligible, the
//     scan's predicate selects the twin alone, and the vector an embed writes on the twin reaches
//     the message row; a pending whole-text message row is parked.
//   - A comment-side window written over the text of a message window embedded before the
//     migration takes its twin's vector and stays current, and an embedder change that drops the
//     message row's vector drops the twin's too, which the copy-over does not bring back.
//   - The vector copy (docs.CopyMovedEmbeddings) then writes a pending window's stale vector onto
//     its twin, which stays claimable, and leaves a twin an embed wrote before the copy reached it.
//
// Production change that fails it: a migration without the parking trigger, a park-and-twin
// step of the copy that copies a stale vector or makes a claimed twin due at once, a parking trigger
// that leaves a renewed claim's twin as it was, a key trigger without the copy-over, or a park
// twin the vector copy cannot tell from a twin an embed wrote.
func TestAPendingMessageWindowIsParked(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := store.OpenMigratedTestStoreForTest(t, storetest.MovedPostsBaseMigration)
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	message := func(body string) string {
		t.Helper()
		return queryOne[string](t, ctx, database, "the message "+body,
			`insert into messages (issue_key, author, body) values ('PARK-1', '{"kind":"user","id":"alice"}', $1) returning id::text`, body)
	}
	exec("write the project", `insert into projects (key, name, default_assignee) values ('PARK', 'Parked windows', 'alice')`)
	exec("write the issue", `insert into issues (key, project_key, number, title, created_by, rank)
		values ('PARK-1', 'PARK', 1, 'Parked windows', '{"kind":"user","id":"alice"}', 'U0001')`)
	stale, claimed, embedded, later, whole := message("Stale."), message("Claimed."), message("Embedded."), message("Later."), message("Whole.")
	embeddedFirst := message("Stale, its twin embedded before the vector copy.")
	window := movedWindowID
	enqueue := func(kind, id, text string) {
		t.Helper()
		exec("write the "+kind+" window of "+id, `select embeddings_enqueue_window($1, $2, $3, array[$2])`, kind, window(kind, id), text)
	}
	embed := func(kind, id, model string) {
		t.Helper()
		exec("embed the "+kind+" window of "+id, `
			update embeddings e set embedding = `+movedTestVector+`, embedded_hash = e.content_hash, model = $3,
			       embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
			where kind = $1 and id = $2`, kind, window(kind, id), model)
	}

	for _, id := range []string{stale, embeddedFirst} {
		enqueue("message_block", id, "The text the vector was made of.")
		embed("message_block", id, "test-model")
		enqueue("message_block", id, "The text after an edit.")
	}
	enqueue("message_block", claimed, "A window a scan claimed.")
	exec("claim the window", `update embeddings set next_attempt_at = now() + interval '10 minutes' where kind = 'message_block' and id = $1`,
		window("message_block", claimed))
	claimedUntil := readMovedWindow(t, ctx, database, "message_block", claimed).nextAttemptAt
	enqueue("message_block", embedded, "An embedded window.")
	embed("message_block", embedded, "test-model")

	if err := database.Migrate(ctx); err != nil {
		t.Fatalf("apply this release's migrations over the windows: %v", err)
	}
	storetest.CopyMovedPosts(t, database)

	if m := readMovedWindow(t, ctx, database, "message_block", stale); !m.parked {
		t.Errorf("the message window pending at the migration is due at %s, want parked at %s", m.nextAttemptAt, movedParkedAt)
	}
	twin := readMovedWindow(t, ctx, database, "comment_block", stale)
	switch {
	case !twin.found:
		t.Errorf("the message window pending at the migration has no comment_block twin")
	case twin.embedded || twin.model != nil:
		t.Errorf("the twin of the window pending at the migration holds a vector (model %v), want none: its message row's vector is stale", twin.model)
	case !twin.pending || !twin.due:
		t.Errorf("the twin of the window pending at the migration is pending %v and due %v (at %s), want claimable", twin.pending, twin.due, twin.nextAttemptAt)
	}
	if copies := queryOne[int](t, ctx, database, "the twin's meaning vector",
		`select count(*) from meaning_vectors where kind = 'comment_block' and id = $1`, window("comment_block", stale)); copies != 0 {
		t.Errorf("meaning_vectors holds %d rows of the twin of the window pending at the migration, want none", copies)
	}

	claimedTwin := readMovedWindow(t, ctx, database, "comment_block", claimed)
	if !claimedTwin.found || !claimedTwin.nextAttemptAt.Equal(claimedUntil) {
		t.Errorf("the twin of the window claimed at the migration is due at %s (found %v), want the claim's %s", claimedTwin.nextAttemptAt, claimedTwin.found, claimedUntil)
	}
	exec("renew the claim as extendClaim does", `
		update embeddings e set next_attempt_at = now() + interval '20 minutes'
		where e.kind = 'message_block' and e.id = $1 and e.content_hash = $2`,
		window("message_block", claimed), claimedTwin.contentHash)
	if m := readMovedWindow(t, ctx, database, "message_block", claimed); !m.parked {
		t.Errorf("the renewed message window is due at %s, want parked again", m.nextAttemptAt)
	}
	if renewed := readMovedWindow(t, ctx, database, "comment_block", claimed); !renewed.nextAttemptAt.After(claimedUntil) {
		t.Errorf("after the renewal the claimed window's twin is due at %s, want later than the claim's %s", renewed.nextAttemptAt, claimedUntil)
	}

	enqueue("message_block", later, "A window the base writes after the migrations.")
	if m := readMovedWindow(t, ctx, database, "message_block", later); !m.parked {
		t.Errorf("the message window written after the migrations is due at %s, want parked", m.nextAttemptAt)
	}
	if c := readMovedWindow(t, ctx, database, "comment_block", later); !c.found || !c.pending || !c.due {
		t.Errorf("the twin of the window written after the migrations is found %v, pending %v and due %v, want eligible", c.found, c.pending, c.due)
	}
	var claimable []string
	rows, err := database.Pool.Query(ctx, `
		select kind from embeddings
		where id in ($1, $2) and embedded_hash is distinct from content_hash and next_attempt_at <= now() and not dead
		order by kind`, window("message_block", later), window("comment_block", later))
	if err != nil {
		t.Fatalf("scan the pending windows: %v", err)
	}
	for rows.Next() {
		var kind string
		if err := rows.Scan(&kind); err != nil {
			t.Fatalf("scan the pending windows: %v", err)
		}
		claimable = append(claimable, kind)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("scan the pending windows: %v", err)
	}
	if len(claimable) != 1 || claimable[0] != "comment_block" {
		t.Errorf("a scan claims %v of the window written after the migrations, want its comment_block twin alone", claimable)
	}
	embed("comment_block", later, "test-model")
	if m := readMovedWindow(t, ctx, database, "message_block", later); !m.embedded || !m.current || m.model == nil || *m.model != "test-model" {
		t.Errorf("after the twin's embed the message window holds a vector %v, current %v, model %v, want the twin's vector", m.embedded, m.current, m.model)
	}

	exec("write the whole text of a message", `select embeddings_enqueue('message', $1, 'The whole text of a message.')`, whole)
	if w := readMovedWindow(t, ctx, database, "message", whole); !w.parked {
		t.Errorf("the pending whole-text message row is due at %s, want parked", w.nextAttemptAt)
	}

	enqueue("comment_block", embedded, "An embedded window.")
	if c := readMovedWindow(t, ctx, database, "comment_block", embedded); !c.embedded || !c.current || c.pending {
		t.Errorf("the comment window written over the text of an embedded message window holds a vector %v and is current %v, want the message window's vector", c.embedded, c.current)
	}
	exec("drop the vectors of another embedder", `
		with picked as (
			select kind, id from embeddings
			where kind = 'message_block' and embedding is not null and model is distinct from 'another-model'
			for update skip locked
		)
		update embeddings e
		set embedding = null, model = null, embedded_hash = null, embedded_at = null,
		    attempt_count = case when e.embedded_hash = e.content_hash then 0 else e.attempt_count end,
		    confirmed_failures = case when e.embedded_hash = e.content_hash then 0 else e.confirmed_failures end,
		    next_attempt_at = case when e.embedded_hash = e.content_hash then now() else e.next_attempt_at end,
		    pending_since = case when e.embedded_hash = e.content_hash then now() else e.pending_since end
		from picked
		where e.kind = picked.kind and e.id = picked.id and e.id = $1`, window("message_block", embedded))
	if m := readMovedWindow(t, ctx, database, "message_block", embedded); m.embedded || !m.parked {
		t.Errorf("after the embedder change the message window holds a vector %v and is parked %v, want no vector and parked", m.embedded, m.parked)
	}
	if c := readMovedWindow(t, ctx, database, "comment_block", embedded); c.embedded || !c.pending || !c.due {
		t.Errorf("after the embedder change the twin holds a vector %v, pending %v, due %v, want no vector and claimable", c.embedded, c.pending, c.due)
	}

	embed("comment_block", embeddedFirst, "twin-model")
	for done, runs := false, 0; !done; runs++ {
		if runs == 20 {
			t.Fatalf("the vector copy is not done after %d runs", runs)
		}
		var err error
		if done, err = docs.CopyMovedEmbeddings(ctx, database.Pool); err != nil {
			t.Fatalf("run the vector copy: %v", err)
		}
	}
	if c := readMovedWindow(t, ctx, database, "comment_block", stale); !c.embedded || c.current || c.model == nil || *c.model != "test-model" || !c.pending || !c.due {
		t.Errorf("after the vector copy the twin of the window pending at the migration holds a vector %v, current %v, model %v, pending %v, due %v; want the message row's stale vector, still claimable",
			c.embedded, c.current, c.model, c.pending, c.due)
	}
	if c := readMovedWindow(t, ctx, database, "comment_block", embeddedFirst); !c.embedded || !c.current || c.model == nil || *c.model != "twin-model" {
		t.Errorf("after the vector copy the twin an embed wrote first holds a vector %v, current %v, model %v; want the embed's own vector of twin-model", c.embedded, c.current, c.model)
	}
}
