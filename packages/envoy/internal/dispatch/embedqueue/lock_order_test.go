package embedqueue

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/embed"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs/refsindex"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/lockstep"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	lockOrderDocument = "b2000000-0000-4000-8000-000000000001"
	lockOrderPost     = "# One\n\n# Two\n\n# Three"
	holdEmbedding     = `select from embeddings where kind = $1 and id = $2 for update`

	holdEmbedderWrites = `lock table embedding_queue in share row exclusive mode`

	releaseBeforeRenewal = `
		with locked as materialized (
			select e.kind, e.id
			from unnest($1::text[], $2::text[], $3::text[]) as v(kind, id, content_hash)
			join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
			order by e.kind, e.id for no key update of e
		)
		update embeddings e set next_attempt_at = now() + interval '2 minutes'
		from locked where e.kind = locked.kind and e.id = locked.id`

	releaseBeforeCommit = `
		with locked as materialized (
			select e.kind, e.id, v.embedding
			from unnest($1::text[], $2::text[], $3::text[], $4::text[]) as v(kind, id, content_hash, embedding)
			join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
			order by e.kind, e.id for no key update of e
		)
		update embeddings e
		set embedding = locked.embedding::vector, embedded_hash = e.content_hash, model = $5,
		    embedded_at = now(), attempt_count = 0, confirmed_failures = 0, next_attempt_at = now()
		from locked where e.kind = locked.kind and e.id = locked.id`

	releaseBeforeRetry = `
		with locked as materialized (
			select e.kind, e.id, v.attempts, v.confirmed_failures, v.next_attempt_at, v.dead
			from unnest($1::text[], $2::text[], $3::text[], $4::int[], $5::int[], $6::timestamptz[], $7::bool[])
			  as v(kind, id, content_hash, attempts, confirmed_failures, next_attempt_at, dead)
			join embeddings e on e.kind = v.kind and e.id = v.id and e.content_hash = v.content_hash
			order by e.kind, e.id for no key update of e
		)
		update embeddings e
		set attempt_count = locked.attempts, confirmed_failures = locked.confirmed_failures,
		    next_attempt_at = locked.next_attempt_at, dead = locked.dead,
		    dead_model = case when locked.dead then $8::text end
		from locked where e.kind = locked.kind and e.id = locked.id`
)

type rowsWriter struct {
	name string
	run  func(ctx context.Context, database *store.Store) error
}

type embedderWrite struct {
	name string
	run  func(ctx context.Context, deps Deps, rows []pendingRow) error
}

var (
	vectorsStored = embedderWrite{"the store of the vectors", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		_, _, err := commitEmbeddings(ctx, deps, rows, fakeVectors(len(rows)))
		return err
	}}

	retryScheduled = embedderWrite{"the schedule of a retry", func(ctx context.Context, deps Deps, rows []pendingRow) error {
		if _, failed := retryRows(ctx, deps, rows, true); failed {
			return errors.New("the retry was not written")
		}
		return nil
	}}

	issuesRepaired = embedderWrite{"the repair of stale issues", func(ctx context.Context, deps Deps, _ []pendingRow) error {
		_, _, err := coverIssues(ctx, deps)
		return err
	}}

	releaseBeforeRenewed = releaseBeforeWrite("the release before's renewal of its claim", releaseBeforeRenewal,
		func(Deps, int) []any { return nil })

	releaseBeforeStored = releaseBeforeWrite("the release before's commit of the vectors", releaseBeforeCommit,
		func(deps Deps, n int) []any {
			return []any{slices.Repeat([]string{embed.Literal(oneVector())}, n), deps.Embedder.Identity()}
		})

	releaseBeforeRetried = releaseBeforeWrite("the release before's schedule of a retry", releaseBeforeRetry,
		func(deps Deps, n int) []any {
			return []any{slices.Repeat([]int{1}, n), slices.Repeat([]int{0}, n), slices.Repeat([]time.Time{time.Now()}, n),
				slices.Repeat([]bool{false}, n), deps.Embedder.Identity()}
		})
)

func releaseBeforeWrite(name, statement string, more func(deps Deps, n int) []any) embedderWrite {
	return embedderWrite{name, func(ctx context.Context, deps Deps, rows []pendingRow) error {
		kinds, ids, hashes := itemKeys(rows)
		_, err := deps.Store.Pool.Exec(ctx, statement, append([]any{kinds, ids, hashes}, more(deps, len(rows))...)...)
		return err
	}}
}

func (w embedderWrite) of(deps Deps, rows []pendingRow) rowsWriter {
	return rowsWriter{w.name, func(ctx context.Context, database *store.Store) error {
		deps.Store = database
		return w.run(ctx, deps, rows)
	}}
}

func writeLockOrderDocument(blocks ...[3]string) rowsWriter {
	markdown, parsed := documentOf(blocks...)
	return rowsWriter{"the write of the document's windows", func(ctx context.Context, database *store.Store) error {
		return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
			return refsindex.WriteDocumentWindows(ctx, tx, lockOrderDocument, markdown, parsed)
		})
	}}
}

func seedChangedDocument(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter) {
	t.Helper()
	mustExec(t, database.Pool, `insert into projects (key, name, default_assignee) values ('ORDER', 'Lock order', 'alice')`)
	mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
		values ($1::uuid, 'ORDER', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, lockOrderDocument)
	mustExec(t, database.Pool, `insert into document_block_versions (artifact_id, version, windows_owed_at)
		values ($1::uuid, 1, now())`, lockOrderDocument)
	if err := writeLockOrderDocument(
		[3]string{"b1", "heading", "# The first heading"},
		[3]string{"b2", "heading", "# The second heading"},
		[3]string{"b3", "heading", "# The third heading"},
	).run(context.Background(), database); err != nil {
		t.Fatalf("write the document's windows: %v", err)
	}
	return storedLastKeyFirst(t, database, refs.DocumentWindowKind),
		writeLockOrderDocument([3]string{"b3", "heading", "# The third heading, edited"})
}

func seedDeletedComment(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter) {
	t.Helper()
	comment := seedItems(t, database.Pool, "ORDER").comment
	mustExec(t, database.Pool, `update comments set body = $2 where id = $1::uuid`, comment, lockOrderPost)
	return seedDeletedPost(t, database, refs.ItemComment, comment)
}

func seedDeletedDirectMessage(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter) {
	t.Helper()
	const message = "b2000000-0000-4000-8000-000000000002"
	mustExec(t, database.Pool, `insert into messages (id, author, body, target)
		values ($1::uuid, '{"kind":"user","id":"alice"}', $2, 'session:s1')`, message, lockOrderPost)
	return seedDeletedPost(t, database, refs.ItemMessage, message)
}

func seedDeletedPost(t *testing.T, database *store.Store, kind refs.ItemKind, id string) ([]pendingRow, rowsWriter) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), database.Pool, func(tx pgx.Tx) error {
		if _, err := refs.IndexItem(context.Background(), tx, kind, id, lockOrderPost, text.Origins{}, time.Now(), nil, nil); err != nil {
			return err
		}
		written, err := refs.WriteItemWindows(context.Background(), tx, kind, id)
		if err == nil && !written {
			err = errors.New("the post has no windows")
		}
		return err
	}); err != nil {
		t.Fatalf("write the windows of %s %s: %v", kind, id, err)
	}
	return storedLastKeyFirst(t, database, kind.WindowKind()), rowsWriter{"the deletion of the post's windows",
		func(ctx context.Context, database *store.Store) error {
			return pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
				return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
					return refs.TombstoneItem(b, kind, id)
				})
			})
		}}
}

func seedStaleIssues(t *testing.T, database *store.Store) []pendingRow {
	t.Helper()
	for _, issue := range []string{"ORDER-1", "ORDER-2", "ORDER-3"} {
		seedIssue(t, database, "ORDER", issue, "The title of "+issue)
	}
	enqueueLegacyFixtures(t, database)
	clearFixtureIssueMarks(t, database)
	withTableTriggersOff(t, database, "issues", func(q querier) {
		mustExec(t, q, `update issues set title = title || ', restored' where project_key = 'ORDER'`)
	})
	return storedLastKeyFirst(t, database, issueKind)
}

func storedLastKeyFirst(t *testing.T, database *store.Store, kind string) []pendingRow {
	t.Helper()
	if err := storetest.RunScript(context.Background(), database.Pool, `do $$
		declare moved record;
		begin
			for moved in select e.kind, e.id from embeddings e order by e.kind, e.id desc loop
				update embeddings e set next_attempt_at = e.next_attempt_at - interval '1 second'
				where e.kind = moved.kind and e.id = moved.id;
			end loop;
		end $$`); err != nil {
		t.Fatalf("store the last key first: %v", err)
	}
	found, err := database.Pool.Query(context.Background(),
		`select kind, id, text_snapshot, content_hash from embeddings where kind = $1 order by ctid`, kind)
	if err != nil {
		t.Fatalf("read the rows of kind %s: %v", kind, err)
	}
	rows, err := pgx.CollectRows(found, func(row pgx.CollectableRow) (pendingRow, error) {
		var read pendingRow
		err := row.Scan(&read.kind, &read.id, &read.text, &read.contentHash)
		return read, err
	})
	if err != nil || len(rows) != 3 {
		t.Fatalf("%d rows of kind %s, want 3: %v", len(rows), kind, err)
	}
	if !slices.IsSortedFunc(rows, func(a, b pendingRow) int { return strings.Compare(b.id, a.id) }) {
		t.Fatalf("the table holds %s, %s, %s in this order, want the last key first", rows[0].id, rows[1].id, rows[2].id)
	}
	return rows
}

func startWriter(t *testing.T, database *store.Store, writer rowsWriter) (uint32, <-chan error) {
	t.Helper()
	backend := storetest.SingleConnection(t, database)
	var pid uint32
	if err := backend.Pool.QueryRow(context.Background(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of %s: %v", writer.name, err)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered, returned := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(returned)
		answered <- writer.run(ctx, backend)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, writer.name+" to return", returned)
	})
	return pid, answered
}

func startBehind(t *testing.T, database *store.Store, holder pgx.Tx, writer rowsWriter) <-chan error {
	t.Helper()
	pid, answered := startWriter(t, database, writer)
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s did not wait for the held row: %v", writer.name, err)
	}
	return answered
}

// TestTheEmbedderAndTheWriteOfTheSameWindowsBothFinish: an embedder and the write of an owner's windows each lock several
// rows of one owner. While the middle window is held, each of the two takes what it takes first and waits. Two that take
// the slot and the rows in different orders each hold what the other needs, and Postgres ends one of them. An owner's
// lock would hide the order, because this release's embedder leaves a window whose owner is held. A message with no
// issue has no owner, so only the slot and the order of the rows keep the two apart there. The write of the document and
// the deletion of the comment run here without the lock that their callers hold. This release's embedder leaves the
// windows whose slot the other writer took first, so there it returns while the middle window is still held.
func TestTheEmbedderAndTheWriteOfTheSameWindowsBothFinish(t *testing.T) {
	t.Parallel()
	type windowsWrite struct {
		name string
		seed func(t *testing.T, database *store.Store) ([]pendingRow, rowsWriter)
	}
	owned := []windowsWrite{{"a changed document", seedChangedDocument}, {"a deleted comment", seedDeletedComment}}
	every := append(slices.Clone(owned), windowsWrite{"a deleted message with no issue", seedDeletedDirectMessage})
	for _, embedder := range []struct {
		embedderWrite
		older   bool
		windows []windowsWrite
	}{
		{vectorsStored, false, every},
		{retryScheduled, false, every},
		{releaseBeforeRenewed, true, owned},
		{releaseBeforeStored, true, owned},
		{releaseBeforeRetried, true, owned},
	} {
		for _, windows := range embedder.windows {
			for _, embedderFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s and %s, the embedder first: %t", embedder.name, windows.name, embedderFirst), func(t *testing.T) {
					t.Parallel()
					database := storetest.Open(t)
					deps := Deps{Store: database, Embedder: &fakeEmbedder{}}
					if embedder.older {
						mustExec(t, database.Pool, `insert into server_processes (instance, commit, owner_lock_protocol)
							values ($1, 'earlier', 1)`, uuid.New())
					}
					rows, write := windows.seed(t, database)
					if !embedder.older {
						activateTestQueue(t, database)
						deps, _ = takeTestQueue(t, deps)
						for i, row := range rows {
							rows[i].pendingSince = queuedRow(t, database, row.kind, row.id).pendingSince
						}
					}
					heldRow := holdEmbedding
					if !embedder.older {
						heldRow = `select from embedding_queue where kind = $1 and id = $2 for update`
					}
					held := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the middle window"}, heldRow, rows[1].kind, rows[1].id)
					first, second := embedder.of(deps, rows), write
					if !embedderFirst {
						first, second = second, first
					}
					firstAnswer := startBehind(t, database, held.Tx, first)
					var secondErr error
					if embedderFirst || embedder.older {
						secondAnswer := startBehind(t, database, held.Tx, second)
						held.Release()
						secondErr = testwait.Receive(t, second.name+" once the middle window is free", secondAnswer)
					} else {
						secondErr = second.run(testwait.Context(t), database)
						held.Release()
					}
					firstErr := testwait.Receive(t, first.name+" once the middle window is free", firstAnswer)
					if firstErr != nil || secondErr != nil {
						t.Errorf("%s ended with %v and %s with %v, want both to finish", first.name, firstErr, second.name, secondErr)
					}
				})
			}
		}
	}
}

// TestTheEmbedderLeavesARowThatChangedWhileItWaited: each write of the embedder is for the text that it read, so an item
// whose text another transaction changes while the embedder waits for it keeps all that this transaction wrote. The
// embedder does not wait for a held slot, so the other transaction also holds the queue's table lock (holdEmbedderWrites),
// which the embedder waits for after it read its items and before it tries their slots.
func TestTheEmbedderLeavesARowThatChangedWhileItWaited(t *testing.T) {
	t.Parallel()
	document := func(t *testing.T, database *store.Store) []pendingRow {
		rows, _ := seedChangedDocument(t, database)
		return rows
	}
	var (
		rewriteWindow = `select embedding_windows_enqueue($1, split_part($2, '#', 1), jsonb_build_array(jsonb_build_object(
			'suffix', split_part($2, '#', 2), 'text', 'Rewritten', 'covers', jsonb_build_array('b2'))))`
		rewriteIssue = `with changed as (
			update issues set title = 'Rewritten' where key = $2 and $1::text = 'issue' returning key,title,project_key
		)
		insert into embedding_queue as q (kind,id,text_snapshot,content_hash,project_key)
		select 'issue',key,title,` + contentHash("title") + `,project_key from changed
		on conflict (kind,id) do update set text_snapshot=excluded.text_snapshot,content_hash=excluded.content_hash`
	)
	for _, write := range []struct {
		embedderWrite
		seed    func(t *testing.T, database *store.Store) []pendingRow
		rewrite string
	}{
		{vectorsStored, document, rewriteWindow},
		{retryScheduled, document, rewriteWindow},
		{issuesRepaired, seedStaleIssues, rewriteIssue},
	} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database := storetest.Open(t)
			rows := write.seed(t, database)
			activateTestQueue(t, database)
			deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: &fakeEmbedder{}})
			for i, row := range rows {
				rows[i].pendingSince = queuedRow(t, database, row.kind, row.id).pendingSince
			}
			read := func(q store.Queryer, row pendingRow) string {
				t.Helper()
				var item string
				if err := q.QueryRow(ctx, `select jsonb_build_object(
					'stored', (select to_jsonb(e) from embeddings e where e.kind = $1 and e.id = $2),
					'queued', (select to_jsonb(q) from embedding_queue q where q.kind = $1 and q.id = $2))::text`,
					row.kind, row.id).Scan(&item); err != nil {
					t.Fatalf("read the rows of %s: %v", row.id, err)
				}
				return item
			}
			before := map[string]string{}
			for _, row := range rows {
				before[row.id] = read(database.Pool, row)
			}
			rewrite := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the rewritten item"}, write.rewrite, rows[1].kind, rows[1].id)
			rewritten := read(rewrite.Tx, rows[1])
			if rewritten == before[rows[1].id] {
				t.Fatalf("the rewrite left the rows of %s as they were: %s", rows[1].id, rewritten)
			}
			mustExec(t, rewrite.Tx, holdEmbedderWrites)
			answered := startBehind(t, database, rewrite.Tx, write.of(deps, rows))
			if err := rewrite.Tx.Commit(ctx); err != nil {
				t.Fatalf("commit the rewrite: %v", err)
			}
			if err := testwait.Receive(t, write.name+" after the rewrite", answered); err != nil {
				t.Fatalf("%s: %v", write.name, err)
			}
			if got := read(database.Pool, rows[1]); got != rewritten {
				t.Errorf("%s changed the item that was rewritten meanwhile\n from %s\n   to %s", write.name, rewritten, got)
			}
			for _, row := range []pendingRow{rows[0], rows[2]} {
				if read(database.Pool, row) == before[row.id] {
					t.Errorf("%s did not write the rows of %s, whose text stands", write.name, row.id)
				}
			}
		})
	}
}

// TestAStoreOfTwoKindsLeavesNoCopyOfTheOwnerDeletedMeanwhile: one store of the queue writes the vectors of a document and
// of a comment while another transaction deletes one of the two, without the owner's lock that Dispatch's own deletions
// hold. In either order both commit, and meaning_vectors keeps the copy of the other one alone.
func TestAStoreOfTwoKindsLeavesNoCopyOfTheOwnerDeletedMeanwhile(t *testing.T) {
	t.Parallel()
	const (
		comment = "b2000000-0000-4000-8000-000000000003"
		gateKey = "7815264099345"
		windows = `select embedding_windows_enqueue($1, $2, '[{"suffix":"b1","text":"Words","covers":["b1"]}]')`
	)
	for _, deleted := range []struct{ name, statement, id, kept string }{
		{"the document", `delete from artifacts where id = $1`, lockOrderDocument, "comment/" + comment + "#b1"},
		{"the comment", `update comments set deleted_at = now() where id = $1`, comment, lockOrderDocument + "#b1"},
	} {
		for _, storeFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s is deleted, the store first: %t", deleted.name, storeFirst), func(t *testing.T) {
				t.Parallel()
				ctx := testwait.Context(t)
				database := storetest.Open(t)
				activateTestQueue(t, database)
				deps, _ := takeTestQueue(t, Deps{Store: database, Embedder: &fakeEmbedder{}})
				seedIssue(t, database, "ORDER", "ORDER-1", "An issue with a comment")
				mustExec(t, database.Pool, `insert into artifacts (id, project_key, slug, name, kind, created_by)
					values ($1, 'ORDER', 'notes', 'Notes', 'doc', '{"kind":"user","id":"alice"}')`, lockOrderDocument)
				mustExec(t, database.Pool, `insert into comments (id, issue_key, author, body)
					values ($1, 'ORDER-1', '{"kind":"user","id":"alice"}', 'Words')`, comment)
				mustExec(t, database.Pool, windows, "document_block", lockOrderDocument)
				mustExec(t, database.Pool, windows, "comment_block", "comment/"+comment)
				rows, err := coverageItems(ctx, database.Pool, `select kind, id, content_hash from embedding_queue where kind <> 'issue' order by kind, id`)
				if err != nil || len(rows) != 2 {
					t.Fatalf("the queue holds the windows %v (%v), want one of each kind", rows, err)
				}
				both := rowsWriter{"the store of both vectors", func(ctx context.Context, backend *store.Store) error {
					held := deps
					held.Store = backend
					vector := embed.Literal(oneVector())
					stored, _, err := storeQueued(ctx, held, rows, []string{vector, vector}, false)
					if err == nil && stored != len(rows) {
						err = fmt.Errorf("it stored %d vectors, want %d", stored, len(rows))
					}
					return err
				}}
				deletion := rowsWriter{"the deletion of " + deleted.name, func(ctx context.Context, backend *store.Store) error {
					_, err := backend.Pool.Exec(ctx, deleted.statement, deleted.id)
					return err
				}}

				var storeErr, deleteErr error
				if storeFirst {
					mustExec(t, database.Pool, `create function public.hold_the_store() returns trigger language plpgsql as $$ begin
							perform pg_advisory_xact_lock(`+gateKey+`);
							return null;
						end $$;
						create trigger hold_the_store after insert on public.meaning_vectors_default
							for each row when (new.owner_id = '`+deleted.id+`') execute function public.hold_the_store()`)
					gate := lockstep.HoldRow(t, database, &lockstep.Hold{Name: "the store behind its copy of " + deleted.name},
						`select pg_advisory_xact_lock(`+gateKey+`)`)
					stored := startBehind(t, database, gate.Tx, both)
					gone := startBehind(t, database, gate.Tx, deletion)
					gate.Release()
					storeErr = testwait.Receive(t, both.name, stored)
					deleteErr = testwait.Receive(t, deletion.name, gone)
				} else {
					open := lockstep.HoldRow(t, database, &lockstep.Hold{Name: deletion.name}, deleted.statement, deleted.id)
					pid, stored := startWriter(t, database, both)
					var answered bool
					storeErr, answered = storetest.WaitForQueuedBehind(t, open.Tx, pid, stored)
					deleteErr = open.Tx.Commit(ctx)
					if !answered {
						storeErr = testwait.Receive(t, both.name, stored)
					}
				}
				if storeErr != nil || deleteErr != nil {
					t.Fatalf("%s ended with %v and %s with %v, want both to commit", both.name, storeErr, deletion.name, deleteErr)
				}
				var copies string
				if err := database.Pool.QueryRow(ctx, `select coalesce(string_agg(concat_ws(' ', v.id, v.project_key, coalesce(e.subject_project, 'none')), ', '), 'none')
					from meaning_vectors v left join embeddings e using (kind, id)`).Scan(&copies); err != nil {
					t.Fatal(err)
				}
				if want := deleted.kept + " ORDER ORDER"; copies != want {
					t.Errorf("after both commits the copies, each with its project and its window's, are %q, want %q", copies, want)
				}
			})
		}
	}
}
