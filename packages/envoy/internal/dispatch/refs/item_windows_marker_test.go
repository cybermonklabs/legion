package refs

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

type markedItem struct {
	kind      ItemKind
	insert    string
	writeText string
	writeElse string
}

var markedItems = []markedItem{{
	kind: ItemComment,
	insert: `insert into comments (issue_key, author, body)
	         values ('CORE-1', '{"kind":"user","id":"alice"}', 'The first paragraph.' || E'\n\n' || 'The second paragraph.')
	         returning id::text`,
	writeText: `update comments set body = 'One paragraph only, rewritten.', edited_at = now() where id = $1::uuid`,
	writeElse: `update comments set resolved = true where id = $1::uuid`,
}, {
	kind: ItemMessage,
	insert: `insert into messages (issue_key, author, body)
	         values ('CORE-1', '{"kind":"user","id":"alice"}', 'A message of one paragraph.')
	         returning id::text`,
	writeElse: `update messages set target = 'inbox' where id = $1::uuid`,
}, {
	kind: ItemAsk,
	insert: `insert into asks (issue_key, author, question, options)
	         values ('CORE-1', '{"kind":"user","id":"alice"}', 'Which transport?', '[{"label":"REST"}]')
	         returning id::text`,
	writeText: `update asks set question = 'Which transport ships at all?' where id = $1::uuid`,
	writeElse: `update asks set urgency = 'high' where id = $1::uuid`,
}}

func TestTheTriggerOwesAnItemItsWindowsAndWritingThemClearsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the marker fixture's transaction: %v", err)
	}
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the marker fixture: %v", err)
	}

	for _, item := range markedItems {
		t.Run(string(item.kind), func(t *testing.T) {
			var id string
			if err := database.Pool.QueryRow(ctx, item.insert).Scan(&id); err != nil {
				t.Fatalf("insert the %s: %v", item.kind, err)
			}

			requireWindowsOwed(t, database, item.kind, id, true, "the insert of the "+string(item.kind))
			requireListed(t, database, item.kind, id, false, "the "+string(item.kind)+" before its blocks are indexed")

			indexOwedItem(t, database, item.kind, id, "the insert")
			requireWindowsOwed(t, database, item.kind, id, true, "the index of the "+string(item.kind)+"'s blocks")
			requireListed(t, database, item.kind, id, true, "the indexed "+string(item.kind))
			if windows := windowIDsOf(t, database, item.kind, id); len(windows) != 0 {
				t.Fatalf("the index of the %s wrote the windows %v; the window arm writes an item's windows", item.kind, windows)
			}

			windowItem(t, database, item.kind, id, "the index of its blocks")
			requireWindowsOwed(t, database, item.kind, id, false, "the window arm's write of the "+string(item.kind)+"'s windows")
			requireListed(t, database, item.kind, id, false, "the windowed "+string(item.kind))
			if windows := windowIDsOf(t, database, item.kind, id); len(windows) == 0 {
				t.Fatalf("the windowed %s holds no window", item.kind)
			}

			if _, err := database.Pool.Exec(ctx, item.writeElse, id); err != nil {
				t.Fatalf("write another column of the %s: %v", item.kind, err)
			}
			requireWindowsOwed(t, database, item.kind, id, false, "a write of another column of the "+string(item.kind))

			if item.writeText != "" {
				if _, err := database.Pool.Exec(ctx, item.writeText, id); err != nil {
					t.Fatalf("write the %s's text again: %v", item.kind, err)
				}
				requireWindowsOwed(t, database, item.kind, id, true, "a write of the "+string(item.kind)+"'s text")
				requireListed(t, database, item.kind, id, true, "the rewritten "+string(item.kind))
				indexOwedItem(t, database, item.kind, id, "the rewritten text")
				requireWindowsOwed(t, database, item.kind, id, true, "the index of the rewritten "+string(item.kind))
				requireListed(t, database, item.kind, id, true, "the reindexed "+string(item.kind))
				windowItem(t, database, item.kind, id, "the index of the rewritten text")
				requireWindowsOwed(t, database, item.kind, id, false, "the window arm's write over the rewritten "+string(item.kind))
				requireListed(t, database, item.kind, id, false, "the rewindowed "+string(item.kind))
			}

			if _, err := database.Pool.Exec(ctx, `
				delete from embeddings where kind = $1 and split_part(id, '#', 1) = $2
			`, item.kind.WindowKind(), item.kind.WindowOwnerKey(id)); err != nil {
				t.Fatalf("remove the %s's window rows: %v", item.kind, err)
			}
			markWindowsOwed(t, database, item.kind, id)
			requireListed(t, database, item.kind, id, true, "the "+string(item.kind)+" whose window rows were removed")

			windowItem(t, database, item.kind, id, "the removal of its window rows")
			requireWindowsOwed(t, database, item.kind, id, false, "the window arm's write of the "+string(item.kind)+"'s windows")
			requireListed(t, database, item.kind, id, false, "the "+string(item.kind)+" the window arm windowed")
			if windows := windowIDsOf(t, database, item.kind, id); len(windows) == 0 {
				t.Fatalf("the %s holds no window after the window arm wrote them", item.kind)
			}
		})
	}
}

func TestTheWindowArmWaitsForTheItemsOwnerLockHoldingNoTransactionID(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	id := indexedComment(t, database)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
		t.Fatalf("hold the comment's owner lock: %v", err)
	}
	windowed := make(chan error, 1)
	go func() {
		windowed <- func() error {
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if _, err := WriteItemWindows(ctx, tx, ItemComment, id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}()
	}()
	if err, early, holdingXid := storetest.AwaitOwnerLockWaiter(t, database, "the window arm", windowed); early {
		t.Fatalf("the window arm answered (%v) while this test held the comment's owner lock: it wrote the windows "+
			"under no owner lock", err)
	} else if holdingXid != 0 {
		t.Fatalf("%d backends wait on the owner lock holding a transaction id, want none", holdingXid)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the owner lock: %v", err)
	}
	if err := testwait.Receive(t, "the window arm to write the comment's windows once the owner lock is released", windowed); err != nil {
		t.Fatalf("write the comment's windows: %v", err)
	}
	if windows := windowIDsOf(t, database, ItemComment, id); len(windows) == 0 {
		t.Fatal("the comment holds no window after the arm was let through")
	}
}

func TestACommentIndexedAtNoBlockIsListedAndWindowed(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the marker fixture's transaction: %v", err)
	}
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the marker fixture: %v", err)
	}
	const insertComment = `insert into comments (issue_key, author, body)
	                       values ('CORE-1', '{"kind":"user","id":"alice"}', $1) returning id::text`

	var empty string
	if err := database.Pool.QueryRow(ctx, insertComment, "").Scan(&empty); err != nil {
		t.Fatalf("insert the comment whose body is empty: %v", err)
	}
	requireWindowsOwed(t, database, ItemComment, empty, true, "the insert of the empty comment")
	requireListed(t, database, ItemComment, empty, false, "the empty comment before any index reaches it")

	indexOwedItem(t, database, ItemComment, empty, "the insert of the empty comment")
	requireWindowsOwed(t, database, ItemComment, empty, true, "the index of the empty comment")
	requireListed(t, database, ItemComment, empty, true, "the indexed empty comment")

	windowItem(t, database, ItemComment, empty, "the index of the empty comment")
	requireWindowsOwed(t, database, ItemComment, empty, false, "the window arm's write over the empty comment")
	requireListed(t, database, ItemComment, empty, false, "the empty comment the window arm windowed")
	if windows := windowIDsOf(t, database, ItemComment, empty); len(windows) != 0 {
		t.Fatalf("the empty comment holds the windows %v, want none", windows)
	}

	var emptied string
	if err := database.Pool.QueryRow(ctx, insertComment, "The paragraph the edit removes.").Scan(&emptied); err != nil {
		t.Fatalf("insert the comment the edit empties: %v", err)
	}
	indexOwedItem(t, database, ItemComment, emptied, "the insert of the comment the edit empties")
	windowItem(t, database, ItemComment, emptied, "the index of the comment the edit empties")
	if windows := windowIDsOf(t, database, ItemComment, emptied); len(windows) == 0 {
		t.Fatalf("the comment the edit empties holds no window to be left behind")
	}

	if _, err := database.Pool.Exec(ctx,
		`update comments set body = '', edited_at = now() where id = $1::uuid`, emptied); err != nil {
		t.Fatalf("empty the comment: %v", err)
	}
	requireWindowsOwed(t, database, ItemComment, emptied, true, "the edit that emptied the comment")
	indexOwedItem(t, database, ItemComment, emptied, "the edit that emptied the comment")
	requireWindowsOwed(t, database, ItemComment, emptied, true, "the index of the emptied comment")
	requireListed(t, database, ItemComment, emptied, true, "the emptied comment, whose only block the index removed")

	windowItem(t, database, ItemComment, emptied, "the index of the emptied comment")
	requireWindowsOwed(t, database, ItemComment, emptied, false, "the window arm's write over the emptied comment")
	requireListed(t, database, ItemComment, emptied, false, "the emptied comment the window arm windowed")
	if windows := windowIDsOf(t, database, ItemComment, emptied); len(windows) != 0 {
		t.Fatalf("the emptied comment holds the windows %v of the text the edit removed, want none", windows)
	}
}

func requireWindowsOwed(t *testing.T, database *store.Store, kind ItemKind, id string, owed bool, after string) {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatalf("tables of %s: %v", kind, err)
	}
	var marked bool
	if err := database.Pool.QueryRow(context.Background(),
		`select windows_owed_at is not null from `+tables.state+` where `+tables.item+` = $1::uuid`, id,
	).Scan(&marked); err != nil {
		t.Fatalf("read the window marker of %s %s: %v", kind, id, err)
	}
	if marked != owed {
		t.Fatalf("after %s, %s %s is owed windows = %v, want %v", after, kind, id, marked, owed)
	}
}

func requireListed(t *testing.T, database *store.Store, kind ItemKind, id string, listed bool, after string) {
	t.Helper()
	owed, err := ItemsOwedWindows(context.Background(), database.Pool, kind, "", 100)
	if err != nil {
		t.Fatalf("list the %ss owed windows: %v", kind, err)
	}
	if got := slices.Contains(owed, id); got != listed {
		t.Fatalf("after %s, the %ss owed windows %v list %s = %v, want %v", after, kind, owed, id, got, listed)
	}
}

func markWindowsOwed(t *testing.T, database *store.Store, kind ItemKind, id string) {
	t.Helper()
	tables, err := kind.tables()
	if err != nil {
		t.Fatalf("tables of %s: %v", kind, err)
	}
	if _, err := database.Pool.Exec(context.Background(),
		`update `+tables.state+` set windows_owed_at = coalesce(windows_owed_at, now()) where `+tables.item+` = $1::uuid`,
		id); err != nil {
		t.Fatalf("mark %s %s owed its windows: %v", kind, id, err)
	}
}

func indexOwedItem(t *testing.T, database *store.Store, kind ItemKind, id, what string) {
	t.Helper()
	indexed, err := IndexOwedItemBlocks(context.Background(), database.Pool, OwedItemBlock{Kind: kind, ID: id}, testOrigins)
	if err != nil || !indexed {
		t.Fatalf("index the %s owed a block index after %s = %v, %v; want it indexed", kind, what, indexed, err)
	}
}

func indexedComment(t *testing.T, database *store.Store) string {
	t.Helper()
	ctx := context.Background()
	fixture, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the fixture's transaction: %v", err)
	}
	createReferenceProject(t, fixture, "CORE")
	createReferenceIssue(t, fixture, "CORE-1", "CORE")
	if err := fixture.Commit(ctx); err != nil {
		t.Fatalf("commit the fixture: %v", err)
	}
	var id string
	if err := database.Pool.QueryRow(ctx, markedItems[0].insert).Scan(&id); err != nil {
		t.Fatalf("insert the comment: %v", err)
	}
	indexOwedItem(t, database, ItemComment, id, "the insert")
	return id
}

func windowItem(t *testing.T, database *store.Store, kind ItemKind, id, what string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the window arm's transaction: %v", err)
	}
	defer tx.Rollback(ctx)
	written, err := WriteItemWindows(ctx, tx, kind, id)
	if err != nil || !written {
		t.Fatalf("window the %s after %s = %v, %v; want its windows written", kind, what, written, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the window arm's transaction: %v", err)
	}
}

func windowIDsOf(t *testing.T, database *store.Store, kind ItemKind, id string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id from embeddings where kind = $1 and split_part(id, '#', 1) = $2 order by id
	`, kind.WindowKind(), kind.WindowOwnerKey(id))
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, id, err)
	}
	windows, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the windows of %s %s: %v", kind, id, err)
	}
	return windows
}

func TestTheBatchedItemIndexesAndWindowsKeepThePerItemRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := storetest.Open(t)
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	createReferenceProject(t, tx, "CORE")
	createReferenceIssue(t, tx, "CORE-1", "CORE")
	ids := []string{"5eed0000-0000-4000-8000-000000000001", "5eed0000-0000-4000-8000-000000000002"}
	at := time.Date(2025, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, kind := range []ItemKind{ItemComment, ItemMessage, ItemAsk} {
		t.Run(string(kind), func(t *testing.T) {
			tables, err := kind.tables()
			if err != nil {
				t.Fatal(err)
			}
			items := []struct {
				body, options string
				at            time.Time
			}{
				{"See dispatch://CORE-1 for the first item.\n\nIts second paragraph.", `[{"label":"REST"},{"label":"NATS"}]`, at},
				{"The second item also cites dispatch://CORE-1.\n\nA different second paragraph.", `[{"label":"PostgreSQL"},{"label":"Redis"}]`, at.Add(time.Hour)},
			}
			column, extra := "body", ""
			if kind == ItemAsk {
				column, extra = "question", `, options`
			}
			for index, id := range ids {
				item := items[index]
				values := "$1::uuid, 'CORE-1', '{\"kind\":\"user\",\"id\":\"alice\"}'::jsonb, $2, $3"
				args := []any{id, item.body, item.at}
				if kind == ItemAsk {
					values += ", $4::jsonb"
					args = append(args, item.options)
				}
				if _, err := tx.Exec(ctx, `insert into `+tables.items+`
					(id, issue_key, author, `+column+`, created_at`+extra+`) values (`+values+`)`, args...); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := tx.Exec(ctx, "savepoint per_item"); err != nil {
				t.Fatal(err)
			}
			for _, id := range ids {
				if kind == ItemAsk {
					index := readIndex(t, tx, kind, id)
					if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
						index.Queue(b)
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					var body string
					var at time.Time
					if err := tx.QueryRow(ctx, `select body, created_at from `+tables.items+` where id = $1::uuid`, id).Scan(&body, &at); err != nil {
						t.Fatal(err)
					}
					if _, err := IndexItem(ctx, tx, kind, id, body, testOrigins, at, text.ExtractAt(body, testOrigins), nil); err != nil {
						t.Fatal(err)
					}
				}
				if written, err := WriteItemWindows(ctx, tx, kind, id); err != nil || !written {
					t.Fatalf("write the windows of %s: %v, %v", id, written, err)
				}
			}
			snapshot := func() []string {
				t.Helper()
				queries := []string{
					`select row_to_json(b)::text from ` + tables.blocks + ` b`,
					`select row_to_json(r)::text from ` + tables.refs + ` r`,
					`select row_to_json(s)::text from ` + tables.state + ` s`,
					`select row_to_json(e)::text from embeddings e where kind = '` + kind.WindowKind() + `'`,
					`select row_to_json(q)::text from embedding_queue q where kind = '` + kind.WindowKind() + `'`,
					`select row_to_json(w)::text from embedding_window_states w where kind = '` + kind.WindowKind() + `'`,
				}
				if tables.revisions() {
					queries = append(queries, `select row_to_json(t)::text from `+tables.texts+` t`)
				}
				var result []string
				for _, query := range queries {
					rows, err := tx.Query(ctx, query)
					if err != nil {
						t.Fatal(err)
					}
					values, err := pgx.CollectRows(rows, pgx.RowTo[string])
					if err != nil {
						t.Fatal(err)
					}
					if len(values) == 0 {
						t.Fatalf("the comparison read no rows: %s", query)
					}
					slices.Sort(values)
					result = append(result, values...)
				}
				return result
			}
			want := snapshot()
			if _, err := tx.Exec(ctx, "rollback to savepoint per_item"); err != nil {
				t.Fatal(err)
			}
			indexings := make([]ItemIndexing, 0, len(ids))
			for _, id := range ids {
				indexings = append(indexings, readIndex(t, tx, kind, id))
			}
			if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
				return QueueNewItems(b, indexings)
			}); err != nil {
				t.Fatal(err)
			}
			if err := WriteItemsWindows(ctx, tx, kind, ids); err != nil {
				t.Fatal(err)
			}
			if got := snapshot(); !slices.Equal(got, want) {
				t.Fatalf("the batched %s indexes and windows differ from the per-item writes:\ngot %v\nwant %v", kind, got, want)
			}
			if err := WriteItemsWindows(ctx, tx, kind, append(slices.Clone(ids), "5eed0000-0000-4000-8000-000000000099")); err != nil {
				t.Fatalf("repeat the windows write with an absent item: %v", err)
			}
			if got := snapshot(); !slices.Equal(got, want) {
				t.Fatalf("repeating the %s windows changed their rows:\ngot %v\nwant %v", kind, got, want)
			}
			if tag, err := tx.Exec(ctx, `insert into embedding_queue (kind, id, text_snapshot, content_hash)
				select distinct kind, split_part(id, '#', 1) || '#gone', 'old text', 'old hash' from embedding_queue where kind = $1`,
				kind.WindowKind()); err != nil || tag.RowsAffected() != int64(len(ids)) {
				t.Fatalf("queue a window that no block has: %v, %v", tag, err)
			}
			if err := WriteItemsWindows(ctx, tx, kind, ids); err != nil {
				t.Fatal(err)
			}
			if got := snapshot(); !slices.Equal(got, want) {
				t.Fatalf("the batched %s windows left a queued window that no block has:\ngot %v\nwant %v", kind, got, want)
			}
		})
	}
	t.Run("an invalid item kind is refused", func(t *testing.T) {
		if err := WriteItemsWindows(ctx, tx, ItemKind("document"), ids); err == nil {
			t.Fatal("a document was accepted as an item kind")
		}
	})
}

func readIndex(t *testing.T, tx pgx.Tx, kind ItemKind, id string) ItemIndexing {
	t.Helper()
	ctx := t.Context()
	if kind != ItemAsk {
		var body string
		var at time.Time
		tables, err := kind.tables()
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.QueryRow(ctx, `select body, created_at from `+tables.items+` where id = $1::uuid`, id).Scan(&body, &at); err != nil {
			t.Fatal(err)
		}
		plan, err := PlanNewItemIndex(kind, body, testOrigins, text.ExtractAt(body, testOrigins))
		if err != nil {
			t.Fatal(err)
		}
		return plan.For(id, at)
	}
	read, found, err := askForParts(ctx, tx, id)
	if err != nil || !found {
		t.Fatalf("read ask %s: %v, %v", id, found, err)
	}
	index, err := ReadItemIndex(ctx, tx, kind, id)
	if err != nil {
		t.Fatal(err)
	}
	plan, err := PlanAskParts(index, NewReader(ctx, tx, prefixAuthor, "ask", id, testOrigins), read.ask, AskIndexedText(read.ask, read.held), read.writtenAt)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}
