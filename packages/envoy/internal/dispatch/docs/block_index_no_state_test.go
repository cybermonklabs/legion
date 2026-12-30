package docs

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	restoredSections = "# Notes\n\nA paragraph that stays.\n\n" +
		"## Tests\n\nRun one.\n\n## Tests\n\nRun two.\n\n## Tests\n\nRun three.\n\n## Tests\n\nRun four.\n\n" +
		"## Tests\n\nThe text whose vector is still waited for.\n\n## Edited\n\n"
	restoredBefore = restoredSections + ":::callout{#kept_id kind=\"note\" title=\"\"}\nThe callout as indexed.\n:::\n\n" +
		"The same words.\n\nThe same words.\n\nThe text that changes.\n"
	restoredAfter = restoredSections + ":::callout{#kept_id kind=\"note\" title=\"\"}\nThe callout as edited.\n:::\n\n" +
		"The same words.\n\nThe same words.\n\nThe same words.\n\nThe text that changed.\n"
)

type blockRow struct{ ID, Type, Sum string }

type windowRow struct {
	ID, Text        string
	Covers          []string
	Current, Queued bool
	Attempts        int
}

func blockRowsInOrder(t *testing.T, database *store.Store, artifactID string) []blockRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select block_id, type, text_sha256 from document_blocks where artifact_id = $1 order by position`, artifactID)
	if err != nil {
		t.Fatalf("read the block rows of %s: %v", artifactID, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[blockRow])
	if err != nil {
		t.Fatalf("scan the block rows of %s: %v", artifactID, err)
	}
	return found
}

func windowRowsOf(t *testing.T, database *store.Store, artifactID string) []windowRow {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id, coalesce(q.text_snapshot, e.text_snapshot), coalesce(q.covers, e.covers),
		       coalesce(e.embedding is not null and e.embedded_hash = coalesce(q.content_hash, e.content_hash), false),
		       q.kind is not null, coalesce(q.attempt_count, 0)
		from (select * from embeddings where kind = $1 and split_part(id, '#', 1) = $2) e
		full join (select * from embedding_queue where kind = $1 and split_part(id, '#', 1) = $2) q using (id)
		order by id
	`, refs.DocumentWindowKind, artifactID)
	if err != nil {
		t.Fatalf("read the windows of %s: %v", artifactID, err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[windowRow])
	if err != nil {
		t.Fatalf("scan the windows of %s: %v", artifactID, err)
	}
	return found
}

func dropLiveState(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	for _, table := range []string{"doc_updates", "doc_snapshots", "doc_checkpoints", "doc_settlements_pending"} {
		if _, err := database.Pool.Exec(context.Background(), `delete from `+table+` where artifact_id = $1`, artifactID); err != nil {
			t.Fatalf("drop the %s rows of %s: %v", table, artifactID, err)
		}
	}
}

func oweIndexAndWindows(t *testing.T, database *store.Store, artifactID string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(),
		`update document_block_versions set version = null, windows_owed_at = now() where artifact_id = $1`, artifactID); err != nil {
		t.Fatalf("mark %s owed its index and its windows: %v", artifactID, err)
	}
}

func createEmbeddedDocument(t *testing.T, database *store.Store, service *Service) string {
	t.Helper()
	document := createOwedDocument(t, database, service, "CORE-1", "", "notes", restoredBefore, "")
	settle(t, database, document)
	if tick := reconcileBlockIndex(t, service, ""); tick.Documents != 1 || tick.Windows != 1 {
		t.Fatalf("first tick = %#v, want the document indexed and windowed", tick)
	}
	for _, statement := range []string{
		`update embeddings set embedding = ` + retireVector + `, embedded_hash = content_hash, model = 'dev:words-v1', embedded_at = now()
		 where split_part(id, '#', 1) = $1 and text_snapshot not like '%still waited for%'`,
		`delete from embedding_queue where split_part(id, '#', 1) = $1 and text_snapshot not like '%still waited for%'`,
		`update embedding_queue set attempt_count = 2, next_attempt_at = now() + interval '1 hour' where split_part(id, '#', 1) = $1`,
	} {
		if _, err := database.Pool.Exec(context.Background(), statement, document); err != nil {
			t.Fatalf("store the vectors of %s: %v", document, err)
		}
	}
	return document
}

func TestADocumentWithNoLiveStateKeepsItsBlocksAndWindows(t *testing.T) {
	t.Parallel()
	for _, owed := range []struct {
		name string
		edit func(t *testing.T, database *store.Store, service *Service, document string)
	}{
		{"owed its block index", func(t *testing.T, database *store.Store, _ *Service, document string) {
			dropLiveState(t, database, document)
			if _, err := database.Pool.Exec(context.Background(), `
				insert into artifact_versions (artifact_id, number, markdown, authors)
				values ($1, 2, $2, '[{"kind":"user","id":"alice"}]')
			`, document, restoredAfter); err != nil {
				t.Fatalf("write version 2 of %s: %v", document, err)
			}
			if at := blockIndexAt(t, database, document); at != nil {
				t.Fatalf("version 2 left the block index at version %d, want it owed", *at)
			}
		}},
		{"owed only its windows", func(t *testing.T, database *store.Store, service *Service, document string) {
			if _, err := joinedReplaceText(service, document, restoredAfter, model.Actor{Kind: "user", ID: "alice"}); err != nil {
				t.Fatalf("edit the document: %v", err)
			}
			settleNow(service, document)
			closeDocumentRoom(t, service, document)
			if at := blockIndexAt(t, database, document); at == nil || *at != 2 {
				t.Fatalf("the edit left the block index at version %v, want 2", derefOrNil(at))
			}
			dropLiveState(t, database, document)
		}},
	} {
		for _, open := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, page open %t", owed.name, open), func(t *testing.T) {
				t.Parallel()
				database, writer := blockIndexService(t)
				document := createEmbeddedDocument(t, database, writer)
				owed.edit(t, database, writer, document)
				blocksBefore, windowsBefore := blockRowsInOrder(t, database, document), windowRowsOf(t, database, document)
				if len(windowsBefore) != 7 {
					t.Fatalf("the document has windows %+v, want one for each of its 7 headings", windowsBefore)
				}
				restored := blockIndexProcess(t, database, "")
				if open {
					if err := restored.warmLiveDocument(context.Background(), document); err != nil {
						t.Fatalf("open the document: %v", err)
					}
				}

				reconcileBlockIndex(t, restored, "")

				if at := blockIndexAt(t, database, document); at == nil || *at != 2 {
					t.Fatalf("the document's blocks are indexed at version %v, want 2", derefOrNil(at))
				}
				blocks := blockRowsInOrder(t, database, document)
				requireBlocksKept(t, blocksBefore, blocks)
				windows := windowRowsOf(t, database, document)
				requireWindowsKept(t, windowsBefore, windows)

				oweIndexAndWindows(t, database, document)
				reconcileBlockIndex(t, blockIndexProcess(t, database, ""), "")
				if again := blockRowsInOrder(t, database, document); !slices.Equal(again, blocks) {
					t.Errorf("a second run gave the blocks\n%+v\nwant those of the first\n%+v", again, blocks)
				}
				if again := windowRowsOf(t, database, document); !reflect.DeepEqual(again, windows) {
					t.Errorf("a second run gave the windows\n%+v\nwant those of the first\n%+v", again, windows)
				}
			})
		}
	}
}

func requireBlocksKept(t *testing.T, before, after []blockRow) {
	t.Helper()
	tree, err := pmdoc.ParseRendering(restoredAfter)
	if err != nil {
		t.Fatalf("parse version 2: %v", err)
	}
	markdown, blocks, err := documentBlocks(tree)
	if err != nil {
		t.Fatalf("render version 2: %v", err)
	}
	var want, got []blockRow
	for _, block := range blocks {
		want = append(want, blockRow{Type: block.Type, Sum: refs.BlockTextSum(markdown[block.From:block.To])})
	}
	for _, row := range after {
		got = append(got, blockRow{Type: row.Type, Sum: row.Sum})
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the index holds the blocks\n%+v\nwant every block of version 2 in its order\n%+v", got, want)
	}
	texts := func(rows []blockRow) map[blockRow][]string {
		ids := map[blockRow][]string{}
		for _, row := range rows {
			key := blockRow{Type: row.Type, Sum: row.Sum}
			ids[key] = append(ids[key], row.ID)
		}
		return ids
	}
	held := texts(after)
	for key, ids := range texts(before) {
		now, stands := held[key]
		if !stands {
			continue
		}
		if kept := slices.DeleteFunc(slices.Clone(now), func(id string) bool { return !slices.Contains(ids, id) }); !slices.Equal(kept, ids) {
			t.Errorf("the unchanged %s blocks took the ids %v, want %v kept in their order", key.Type, now, ids)
		}
	}
	if !slices.ContainsFunc(after, func(row blockRow) bool { return row.ID == "kept_id" && row.Type == "callout" }) {
		t.Errorf("the edited callout lost the id its markdown writes: %+v", after)
	}
}

func requireWindowsKept(t *testing.T, before, after []windowRow) {
	t.Helper()
	if len(after) != len(before) {
		t.Fatalf("the document has %d windows, want the %d it had:\n%+v", len(after), len(before), after)
	}
	for index, was := range before {
		now := after[index]
		if !strings.Contains(was.Text, "## Edited") {
			if !reflect.DeepEqual(now, was) {
				t.Errorf("an unchanged window is\n%+v\nwant\n%+v", now, was)
			}
			if waits := strings.Contains(was.Text, "still waited for"); now.Current == waits || now.Queued != waits {
				t.Errorf("window %s has a current vector %t and waits %t, want %t and %t", now.ID, now.Current, now.Queued, !waits, waits)
			}
			continue
		}
		if now.ID != was.ID || !now.Queued || now.Current || !strings.Contains(now.Text, "The text that changed.") ||
			!strings.Contains(now.Text, "The callout as edited.") || len(now.Covers) != 6 {
			t.Errorf("the edited window is\n%+v\nwant window %s queued with version 2's text and its 6 blocks", now, was.ID)
		}
	}
}

func TestABlockIndexPassLeavesADocumentWhoseFirstEditCommitsWhileItWaits(t *testing.T) {
	t.Parallel()
	for _, arm := range []struct {
		name string
		owe  func(t *testing.T, database *store.Store, document string)
		pass func(ctx context.Context, service *Service, document string) (bool, error)
	}{
		{"the owed arm", oweIndexAndWindows, func(ctx context.Context, service *Service, document string) (bool, error) {
			indexed, _, err := service.indexOwedDocument(ctx, owedDocument{id: document, version: 1}, nil)
			return indexed, err
		}},
		{"the window arm", func(t *testing.T, database *store.Store, document string) {
			if _, err := database.Pool.Exec(context.Background(),
				`update document_block_versions set windows_owed_at = now() where artifact_id = $1`, document); err != nil {
				t.Fatalf("mark %s owed its windows: %v", document, err)
			}
		}, func(ctx context.Context, service *Service, document string) (bool, error) {
			return service.windowDocument(ctx, document)
		}},
	} {
		t.Run(arm.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			database, writer := blockIndexService(t)
			document := createEmbeddedDocument(t, database, writer)
			dropLiveState(t, database, document)
			arm.owe(t, database, document)
			owedRow := func() (row string) {
				if err := database.Pool.QueryRow(ctx,
					`select to_jsonb(b)::text from document_block_versions b where artifact_id = $1`, document).Scan(&row); err != nil {
					t.Fatalf("read what %s is owed: %v", document, err)
				}
				return row
			}
			owedBefore := owedRow()
			blocksBefore, windowsBefore := blockRowsInOrder(t, database, document), windowRowsOf(t, database, document)
			edited, err := pmdoc.Parse(restoredBefore)
			if err != nil {
				t.Fatalf("parse the first edit: %v", err)
			}
			update, err := encodeDocumentTree(edited)
			if err != nil {
				t.Fatalf("encode the first edit: %v", err)
			}
			restored := blockIndexProcess(t, database, "")
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer holder.Rollback(ctx)
			if err := store.LockOwner(ctx, holder, store.IssueOwner("CORE-1")); err != nil {
				t.Fatalf("hold the document's owner lock: %v", err)
			}
			passed := make(chan error, 1)
			go func() {
				wrote, err := arm.pass(ctx, restored, document)
				if err == nil && wrote {
					err = errors.New("the pass wrote the document's index")
				}
				passed <- err
			}()
			if early, answered, _ := storetest.AwaitOwnerLockWaiter(t, database, arm.name, passed); answered {
				t.Fatalf("the pass answered %v while this test held the document's owner lock", early)
			}
			if _, err := holder.Exec(ctx, `
				insert into doc_updates (artifact_id, version, update, content_changed) values ($1, 1, $2, true)
			`, document, update); err != nil {
				t.Fatalf("store the first edit: %v", err)
			}
			if err := holder.Commit(ctx); err != nil {
				t.Fatalf("release the owner lock: %v", err)
			}
			if err := testwait.Receive(t, "the pass to finish once the owner lock was released", passed); err != nil {
				t.Errorf("the pass over a document whose first edit has committed: %v", err)
			}

			if blocks := blockRowsInOrder(t, database, document); !slices.Equal(blocks, blocksBefore) {
				t.Errorf("the pass wrote the blocks\n%+v\nover\n%+v", blocks, blocksBefore)
			}
			if windows := windowRowsOf(t, database, document); !reflect.DeepEqual(windows, windowsBefore) {
				t.Errorf("the pass wrote the windows\n%+v\nover\n%+v", windows, windowsBefore)
			}
			if owed := owedRow(); owed != owedBefore {
				t.Errorf("the document is owed %s, want still %s, so that the next pass reads its first edit", owed, owedBefore)
			}
		})
	}
}
