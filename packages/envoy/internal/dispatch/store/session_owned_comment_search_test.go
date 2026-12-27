package store

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// searchItemsCommentOwnerVersion is the migration that keeps a comment with no issue and no
// document out of search_items and deletes such a comment's row that stands.
const searchItemsCommentOwnerVersion = 20261227170015

// A comment with no issue and no document, a post of a direct conversation or a message to a role
// carried to the comment side, is in no search source of either build. Its insert or edit by SQL,
// as each build's writer and the mirror write it, stores no vector and queues no search item,
// while an issue's comment stores its vector and queues its item as before. Neither build's drain
// of a queue row that names it nor its fill writes its row of search_items, and a direct upsert of
// that row is dropped, so the keyword arm that reads search_items never answers it and its words
// never enter the index's statistics. The migration deletes such a row that stood before it.
//
// The control drops search_items_comment_owner: the upsert a base build's fill or worker sends for
// the direct post, whose comment source reads every comment, then stores its row, so it is the
// trigger that keeps that build's row out. This build's own drain and fill leave the post out by
// their comment source's filter (searchItemSources) as well, so they cannot show the trigger.
func TestASessionOwnedCommentStoresNoSearchVectorAndQueuesNoSearchItem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)
	issue := seedSearchItemsIssue(t, store, 1, "The comments' issue")
	drainSearchItems(t, store)

	direct, carried, ownedLater, onIssue := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, row := range []struct {
		name      string
		id        string
		statement string
		args      []any
		// searched is whether the comment holds a vector and its write queued its item.
		searched bool
	}{
		{"a session's direct post", direct,
			`insert into comments (id, direct_session_id, author, body, send_key_form) values ($1, 'sess-1', $2, 'A direct post about tables.', 'message')`,
			[]any{direct, searchItemsAlice}, false},
		{"the direct post's edit", direct,
			`update comments set body = 'A direct post about tables, edited.', edited_at = now() where id = $1`, []any{direct}, false},
		{"a carried post to a role with no owner", carried,
			`insert into comments (id, carried_role, author, body, send_key_form) values ($1, 'role:reviewer', $2, 'A post to a role about tables.', 'message')`,
			[]any{carried, searchItemsAlice}, false},
		{"a carried post to a role whose owner is set later", ownedLater,
			`insert into comments (id, carried_role, author, body, send_key_form) values ($1, 'role:reviewer', $2, 'Another post to a role about tables.', 'message')`,
			[]any{ownedLater, searchItemsAlice}, false},
		{"its owner set", ownedLater,
			`update comments set direct_session_id = 'sess-2' where id = $1`, []any{ownedLater}, false},
		{"an issue's comment", onIssue,
			`insert into comments (id, issue_key, author, body) values ($1, $2, $3, 'A comment on the issue about tables.')`,
			[]any{onIssue, issue, searchItemsAlice}, true},
		{"the issue's comment's edit", onIssue,
			`update comments set body = 'A comment on the issue about tables, edited.', edited_at = now() where id = $1`, []any{onIssue}, true},
	} {
		seedSearchItemsExec(t, store, row.name, row.statement, row.args...)
		var vector bool
		if err := store.Pool.QueryRow(ctx, `select search is not null from comments where id = $1`, row.id).Scan(&vector); err != nil {
			t.Fatalf("%s: read the comment's vector: %v", row.name, err)
		}
		if vector != row.searched {
			t.Errorf("after %s the comment holds a search vector: %v, want %v", row.name, vector, row.searched)
		}
		var queued int
		if err := store.Pool.QueryRow(ctx,
			`select count(*) from search_items_queue where kind = 'comment' and item_id = $1`, row.id).Scan(&queued); err != nil {
			t.Fatalf("%s: read the queue: %v", row.name, err)
		}
		if want := map[bool]int{true: 1, false: 0}[row.searched]; queued != want {
			t.Errorf("%s queued %d rows for the comment, want %d", row.name, queued, want)
		}
		drainSearchItems(t, store)
	}

	// held fails for each comment whose row search_items holds otherwise than want says.
	held := func(when string, want map[string]bool) {
		t.Helper()
		stored := storedSearchItems(t, store)
		for id, wanted := range want {
			if _, got := stored[searchItemKey{"comment", id}]; got != wanted {
				t.Errorf("%s search_items holds a row for comment %s: %v, want %v", when, id, got, wanted)
			}
		}
	}
	owned := map[string]bool{direct: false, carried: false, ownedLater: false, onIssue: true}
	held("after the worker drained each write", owned)

	// A queue row that names a direct post, as a trigger of an earlier text wrote one.
	seedSearchItemsExec(t, store, "a queue row of the direct post",
		`insert into search_items_queue (kind, item_id) values ('comment', $1)`, direct)
	drainSearchItems(t, store)
	held("after the worker drained a queue row of the direct post", owned)

	restartSearchItemsFill(t, store)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill the search items: %v", err)
	}
	held("after a fill from its start", owned)

	// The upsert a base build's fill or worker writes for a comment, its comment source reading
	// every comment.
	const baseUpsert = `
		insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('comment', $1, now(), 'comment', $1, 'A direct post about tables.', to_tsvector('simple', 'tables'))
		on conflict (kind, id) do update set text = excluded.text, search = excluded.search`
	seedSearchItemsExec(t, store, "a direct upsert of the direct post's row", baseUpsert, direct)
	held("after a direct upsert of the direct post's row", owned)

	t.Run("the migration deletes the row of such a comment that stood before it", func(t *testing.T) {
		t.Parallel()
		before := openMigratedTestStore(t, migrationBefore(t, searchItemsCommentOwnerVersion))
		seedSearchItemsProject(t, before)
		issue := seedSearchItemsIssue(t, before, 1, "The comments' issue")
		direct, onIssue := uuid.NewString(), uuid.NewString()
		seedSearchItemsExec(t, before, "a session's direct post",
			`insert into comments (id, direct_session_id, author, body, send_key_form) values ($1, 'sess-1', $2, 'A direct post.', 'message')`, direct, searchItemsAlice)
		seedSearchItemsExec(t, before, "an issue's comment",
			`insert into comments (id, issue_key, author, body) values ($1, $2, $3, 'A comment on the issue.')`, onIssue, issue, searchItemsAlice)
		for _, id := range []string{direct, onIssue} {
			seedSearchItemsExec(t, before, "a row of search_items", `
				insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
				values ('comment', $1, now(), 'comment', $1, 'A post.', to_tsvector('simple', 'post'))`, id)
		}
		migrateThrough(t, before, searchItemsCommentOwnerVersion)
		stored := storedSearchItems(t, before)
		if _, ok := stored[searchItemKey{"comment", direct}]; ok {
			t.Errorf("after the migration search_items still holds the direct post's row")
		}
		if _, ok := stored[searchItemKey{"comment", onIssue}]; !ok {
			t.Errorf("after the migration search_items no longer holds the issue comment's row")
		}
	})

	t.Run("control: with search_items_comment_owner dropped, a base build's upsert writes the direct post's row", func(t *testing.T) {
		seedSearchItemsExec(t, store, "the trigger dropped", `drop trigger search_items_comment_owner on search_items`)
		seedSearchItemsExec(t, store, "a base build's upsert of the direct post's row", baseUpsert, direct)
		if _, ok := storedSearchItems(t, store)[searchItemKey{"comment", direct}]; !ok {
			t.Errorf("with the trigger dropped a base build's upsert writes no row of the direct post: the test no longer shows that the trigger keeps it out")
		}
	})
}
