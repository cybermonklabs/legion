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

type drainAnswer struct {
	indexed bool
	err     error
}

func commentRows(t *testing.T, database *store.Store, what, query, comment string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, comment)
	if err != nil {
		t.Fatalf("read the %s: %v", what, err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the %s: %v", what, err)
	}
	return read
}

func TestADrainOfACommentWaitsForItsOwnerLock(t *testing.T) {
	t.Parallel()
	for _, drainer := range []struct {
		name                   string
		storedBody, editedBody string
		fixture                func(t *testing.T, tx pgx.Tx, comment string, commentAt time.Time) time.Time
		drain                  func(ctx context.Context, database *store.Store, comment string, enqueuedAt time.Time) drainAnswer
		wantIndexed            bool
		wantMentions, wantRefs []string
	}{
		{
			name:       "the owed item blocks reconciliation",
			storedBody: "First paragraph.\n\nSecond cites dispatch://CORE-2.",
			editedBody: "First paragraph.",
			drain: func(ctx context.Context, database *store.Store, comment string, _ time.Time) drainAnswer {
				indexed, err := IndexOwedItemBlocks(ctx, database.Pool.Begin, OwedItemBlock{Kind: ItemComment, ID: comment}, testOrigins)
				return drainAnswer{indexed: indexed, err: err}
			},
		},
		{
			name:       "the grammar re-index",
			storedBody: "First paragraph.\n\nSecond cites dispatch://CORE-3.",
			editedBody: "First paragraph cites dispatch://CORE-2.",
			fixture: func(t *testing.T, tx pgx.Tx, comment string, commentAt time.Time) time.Time {
				t.Helper()
				ctx := context.Background()
				if _, err := tx.Exec(ctx, `
					insert into issues (key, project_key, number, title, created_by, rank)
					values ('CORE-3', 'CORE', 3, 'Cited', '{"kind":"user","id":"alice"}', 'W')
				`); err != nil {
					t.Fatalf("create CORE-3: %v", err)
				}
				if _, err := tx.Exec(ctx, `
					insert into text_links (from_kind, from_id, block_id, kind, to_kind, to_id, created_at)
					values ('comment', $1::uuid, '', 'mentions', 'issue', 'CORE-3', $2)
				`, comment, commentAt); err != nil {
					t.Fatalf("write the reference the older build indexed: %v", err)
				}
				var enqueuedAt time.Time
				if err := tx.QueryRow(ctx, `
					insert into block_grammar_owed (kind, id) values ('comment', $1::uuid) returning enqueued_at
				`, comment).Scan(&enqueuedAt); err != nil {
					t.Fatalf("owe the comment an index with the block grammar: %v", err)
				}
				return enqueuedAt
			},
			drain: func(ctx context.Context, database *store.Store, comment string, enqueuedAt time.Time) drainAnswer {
				indexed, err := ReindexOwed(ctx, database.Pool.Begin, Owed{
					Queue: BlockGrammarOwed, Kind: "comment", ID: comment, EnqueuedAt: enqueuedAt,
				}, testOrigins)
				return drainAnswer{indexed: indexed, err: err}
			},
			wantIndexed:  true,
			wantMentions: []string{"b1 issue CORE-2"},
			wantRefs:     []string{"issue CORE-2"},
		},
	} {
		t.Run(drainer.name, func(t *testing.T) {
			database := storetest.Open(t)
			ctx := context.Background()
			commentAt := time.Date(2026, 5, 1, 2, 3, 4, 0, time.UTC)
			editedAt := time.Date(2026, 5, 2, 3, 4, 5, 0, time.UTC)

			fixtures, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the fixtures: %v", err)
			}
			defer fixtures.Rollback(ctx)
			createReferenceProject(t, fixtures, "CORE")
			createReferenceIssue(t, fixtures, "CORE-1", "CORE")
			if _, err := fixtures.Exec(ctx, `
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('CORE-2', 'CORE', 2, 'Cited', '{"kind":"user","id":"alice"}', 'V')
			`); err != nil {
				t.Fatalf("create CORE-2: %v", err)
			}
			var comment string
			if err := fixtures.QueryRow(ctx, `
				insert into comments (issue_key, author, body, created_at)
				values ('CORE-1', '{"kind":"user","id":"alice"}', $1, $2)
				returning id::text
			`, drainer.storedBody, commentAt).Scan(&comment); err != nil {
				t.Fatalf("write the comment: %v", err)
			}
			var enqueuedAt time.Time
			if drainer.fixture != nil {
				enqueuedAt = drainer.fixture(t, fixtures, comment, commentAt)
			}
			if err := fixtures.Commit(ctx); err != nil {
				t.Fatalf("commit the fixtures: %v", err)
			}

			editor, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the edit: %v", err)
			}
			defer editor.Rollback(ctx)
			if err := store.LockOwner(ctx, editor, store.IssueOwner("CORE-1")); err != nil {
				t.Fatalf("take the issue's owner lock for the edit: %v", err)
			}
			index, err := ReadItemIndex(ctx, editor, ItemComment, comment)
			if err != nil {
				t.Fatalf("read the comment's block index: %v", err)
			}
			located := text.ExtractAt(drainer.editedBody, testOrigins)
			indexing, err := PlanItemIndex(index.Edited(), ItemComment, comment, drainer.editedBody, testOrigins, editedAt, located, nil)
			if err != nil {
				t.Fatalf("plan the edited comment's blocks: %v", err)
			}
			replacement, err := PlanReplace(ctx, editor, string(ItemComment), comment, text.Refs(located), nil)
			if err != nil {
				t.Fatalf("plan the edited comment's references: %v", err)
			}

			drain := storetest.NewRunningStatements(ownerLockCall)
			drainStore := storetest.TracedStore(t, database, drain)
			drained := make(chan drainAnswer, 1)
			go func() {
				drained <- drainer.drain(ctx, drainStore, comment, enqueuedAt)
			}()
			drainPID, answer, early := storetest.WaitForRunningQueuedBehind(t, editor, drain, drained)
			if early {
				t.Fatalf("the drain answered (indexed %v, error %v) without waiting for the comment's owner lock, which the edit holds through its read phase",
					answer.indexed, answer.err)
			}
			holdingXid, err := storetest.HoldsTransactionID(ctx, database, drainPID)
			if err != nil {
				t.Fatal(err)
			}
			if holdingXid {
				t.Fatalf("the drain's backend %d holds a transaction id while it waits on the owner lock, want none: the drain reads and plans before its first write", drainPID)
			}
			var revision int
			var owedAt *time.Time
			if err := database.Pool.QueryRow(ctx, `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt); err != nil {
				t.Fatalf("read the comment's block state: %v", err)
			}
			if revision != 0 || owedAt == nil {
				t.Fatalf("the comment's block state while the edit holds the owner lock = revision %d, owed at %v; want revision 0 and still owed: the drain writes nothing until the edit commits",
					revision, owedAt)
			}

			if err := store.RunWrite(ctx, editor, func(b *store.WriteBatch) error {
				b.Queue("edit the comment", `update comments set body = $2, edited_at = $3 where id = $1::uuid`, comment, drainer.editedBody, editedAt)
				indexing.Queue(b)
				replacement.Queue(b)
				return nil
			}); err != nil {
				t.Fatalf("write the edit: %v", err)
			}
			if err := editor.Commit(ctx); err != nil {
				t.Fatalf("commit the edit: %v", err)
			}

			answer = testwait.Receive(t, "the drain to finish after the edit released the owner lock", drained)
			if answer.err != nil {
				t.Fatalf("the drain failed: %v", answer.err)
			}
			if answer.indexed != drainer.wantIndexed {
				t.Fatalf("the drain answered indexed %v after the edit, want %v: it reads the comment the edit indexed, never the body the edit wrote over",
					answer.indexed, drainer.wantIndexed)
			}

			if err := database.Pool.QueryRow(ctx, `
				select revision, owed_at from comment_block_state where comment_id = $1::uuid
			`, comment).Scan(&revision, &owedAt); err != nil {
				t.Fatalf("read the comment's block state: %v", err)
			}
			if revision != 1 || owedAt != nil {
				t.Fatalf("the comment's block state = revision %d, owed at %v; want revision 1 and not owed", revision, owedAt)
			}
			blocks := commentRows(t, database, "comment's blocks", `
				select block_id || coalesce(' at ' || position, ' removed') || ' revision ' || changed_revision || ' ' || excerpt
				from comment_blocks where comment_id = $1::uuid order by block_id
			`, comment)
			if want := []string{"b1 at 0 revision 1 " + drainer.editedBody}; !slices.Equal(blocks, want) {
				t.Errorf("the comment's blocks = %v, want %v", blocks, want)
			}
			texts := commentRows(t, database, "comment's block texts", `
				select block_id || ' revision ' || revision || ' ' || coalesce(text, '(removed)')
				from comment_block_texts where comment_id = $1::uuid order by revision, block_id
			`, comment)
			if want := []string{"b1 revision 1 " + drainer.editedBody}; !slices.Equal(texts, want) {
				t.Errorf("the comment's block texts = %v, want %v: one revision written once", texts, want)
			}
			links := commentRows(t, database, "comment's block mentions", `
				select block_id || ' ' || to_kind || ' ' || to_id
				from text_links where from_kind = 'comment' and from_id = $1::uuid and block_id <> '' order by block_id, to_id
			`, comment)
			if !slices.Equal(links, drainer.wantMentions) {
				t.Errorf("the comment's block mentions = %v, want %v: what the edited body cites, from the block holding it", links, drainer.wantMentions)
			}
			held := commentRows(t, database, "comment's references", `
				select distinct to_kind || ' ' || to_id from text_links where from_kind = 'comment' and from_id = $1::uuid order by 1
			`, comment)
			if !slices.Equal(held, drainer.wantRefs) {
				t.Errorf("the comment's references = %v, want %v: the dropped paragraph's mention is gone", held, drainer.wantRefs)
			}
			var stillOwed int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from block_grammar_owed where kind = 'comment' and id = $1::uuid
			`, comment).Scan(&stillOwed); err != nil {
				t.Fatalf("read what the comment is owed: %v", err)
			}
			if stillOwed != 0 {
				t.Errorf("the comment is owed %d indexes with the block grammar, want none: a row the pass listed keeps its enqueued_at through the edit, so the drain settles it, and the body the edit writes holds no block reference, so the owing trigger lists no new one", stillOwed)
			}
		})
	}
}

// TestADrainOfADirectPostWaitsForItsRow: a direct post has no owner, so its row lock
// (LockCommentOwners) is what keeps two drains of it apart. The forms drain settles
// refs_forms_owed before it writes the post's block state, and the block-index drains write the
// block state before they settle refs_forms_owed, so two of them that ran at once on the same post
// would take the two rows in opposite orders and deadlock. A forms drain started while a writer
// holds the post's row waits for it, and indexes the post once it is released.
func TestADrainOfADirectPostWaitsForItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var post string
	if err := database.Pool.QueryRow(ctx, `
		insert into comments (author, body, direct_session_id)
		values ('{"kind":"user","id":"alice"}', 'A direct post.', 'ses_drain')
		returning id::text
	`).Scan(&post); err != nil {
		t.Fatalf("write the direct post: %v", err)
	}
	var enqueuedAt time.Time
	if err := database.Pool.QueryRow(ctx, `
		with owed as (
			insert into refs_forms_owed (kind, id) values ('comment', $1::uuid)
			on conflict (kind, id) do nothing returning enqueued_at
		)
		select enqueued_at from owed
		union all
		select enqueued_at from refs_forms_owed where kind = 'comment' and id = $1::uuid
		limit 1
	`, post).Scan(&enqueuedAt); err != nil {
		t.Fatalf("owe the direct post a forms pass: %v", err)
	}

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if err := LockCommentOwners(ctx, holder, []string{post}); err != nil {
		t.Fatalf("take the direct post's row: %v", err)
	}
	drained := make(chan drainAnswer, 1)
	go func() {
		indexed, err := ReindexOwed(ctx, database.Pool.Begin, Owed{Queue: RefsFormsOwed, Kind: "comment", ID: post, EnqueuedAt: enqueuedAt}, testOrigins)
		drained <- drainAnswer{indexed: indexed, err: err}
	}()
	type seen struct {
		answer  drainAnswer
		early   bool
		waiting int
	}
	got := testwait.Until(t, "the forms drain to queue behind the direct post's row, or to answer", func() (seen, bool) {
		select {
		case answer := <-drained:
			return seen{answer: answer, early: true}, true
		default:
		}
		waiting, err := storetest.LockWaiters(ctx, holder)
		if err != nil {
			t.Fatal(err)
		}
		return seen{waiting: waiting}, waiting > 0
	})
	if got.early {
		t.Fatalf("the forms drain answered (indexed %v, error %v) while a writer held the direct post's row: it takes no lock of the post, so a block-index drain of it can run at the same time",
			got.answer.indexed, got.answer.err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("release the direct post's row: %v", err)
	}
	answer := testwait.Receive(t, "the forms drain to finish once the row is released", drained)
	if answer.err != nil || !answer.indexed {
		t.Fatalf("the forms drain answered indexed %v, error %v, want the post indexed", answer.indexed, answer.err)
	}
}

const ownerLockCall = "public.owner_lock("
