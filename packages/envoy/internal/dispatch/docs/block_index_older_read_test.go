package docs

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	olderReadWords   = "in the words version one wrote"
	newerReadWords   = "in the words version two wrote"
	olderReadMention = "dispatch://CORE-2"
)

var olderReadCORE2 = refs.Target{Kind: "issue", ID: "CORE-2"}

// documentBlockRows is each document_blocks row of the document: its block id and its excerpt.
func documentBlockRows(t *testing.T, database *store.Store, document string) map[string]string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(),
		`select block_id, excerpt from document_blocks where artifact_id = $1`, document)
	if err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	defer rows.Close()
	held := map[string]string{}
	for rows.Next() {
		var id, excerpt string
		if err := rows.Scan(&id, &excerpt); err != nil {
			t.Fatalf("scan a block row: %v", err)
		}
		held[id] = excerpt
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the block rows: %v", err)
	}
	return held
}

func artifactBlockIDs(blocks []model.ArtifactBlock) []string {
	ids := make([]string, 0, len(blocks))
	for _, block := range blocks {
		ids = append(ids, block.ID)
	}
	slices.Sort(ids)
	return ids
}

// blockTextsOf is each document_block_texts row of the document as text, in key order: the block,
// the version and the block's text there, null where the version deleted the block.
func blockTextsOf(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select format('%s at version %s: %s', block_id, version, coalesce(quote_literal(text), 'null'))
		from document_block_texts where artifact_id = $1 order by block_id, version
	`, document)
	if err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	texts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the block texts: %v", err)
	}
	return texts
}

// derefOrNil is what v points at, or nil for a nil v, so a value prints and compares as the value.
func derefOrNil[T any](v *T) any {
	if v == nil {
		return nil
	}
	return *v
}

// answeredReads is a document store that answers each read of a document of answers as its
// readAnswer says, every other read as the store does, and counts each call a read of a document
// makes on it (DocumentStamp, LoadDocument): the calls of every read a service holding no room of
// the document makes (coldRead), so a document's count stays where it was over a pass that read
// nothing of it.
type answeredReads struct {
	VersionedStore
	answers map[string]readAnswer

	mu    sync.Mutex
	reads map[string]int
}

// readAnswer is what answeredReads answers a read of one document with: with noState, the stamp of
// a document that has no stored state; with err, err for each load; with from, the load of that
// document's stored state; with none of them, the document's own.
type readAnswer struct {
	noState bool
	err     error
	from    string
}

func (s *answeredReads) DocumentStamp(ctx context.Context, room string) (DocumentStamp, error) {
	if s.read(room).noState {
		return DocumentStamp{}, nil
	}
	return s.VersionedStore.DocumentStamp(ctx, room)
}

func (s *answeredReads) LoadDocument(ctx context.Context, room string) (LoadedDocument, error) {
	answer := s.read(room)
	switch {
	case answer.err != nil:
		return LoadedDocument{}, answer.err
	case answer.from != "":
		return s.VersionedStore.LoadDocument(ctx, answer.from)
	}
	return s.VersionedStore.LoadDocument(ctx, room)
}

// read counts one call of a read of room and answers room's answer.
func (s *answeredReads) read(room string) readAnswer {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reads[room]++
	return s.answers[room]
}

// readsOf is how many calls reads of document have made on the store.
func (s *answeredReads) readsOf(document string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads[document]
}

// windowHeld is what a window pass may touch of a document: whether the window listing lists it,
// whether its window marker stands, the rest of its document_block_versions row, its
// embedding_window_states row (nil: none) and the block state that row stamps, and each of its
// window rows whole, by id.
type windowHeld struct {
	listed, marked bool
	row            string
	stamp, stamped *string
	windows        map[string]string
}

func (h windowHeld) String() string {
	return fmt.Sprintf("listed %t, marked %t, row %s, stamp %v, window rows %v", h.listed, h.marked, h.row, derefOrNil(h.stamp), h.windows)
}

// windowHeldOf reads what a window pass may touch of document (windowHeld).
func windowHeldOf(t *testing.T, database *store.Store, document string) windowHeld {
	t.Helper()
	ctx := context.Background()
	var held windowHeld
	owed, err := refs.DocumentsOwedWindows(ctx, database.Pool, "", 1000)
	if err != nil {
		t.Fatalf("list the documents owed windows: %v", err)
	}
	held.listed = slices.Contains(owed, document)
	if err := database.Pool.QueryRow(ctx, `
		select v.windows_owed_at is not null, row(v.version, v.store_version, v.store_owed_at, v.store_owed_rule)::text,
		       (select row(w.*)::text from embedding_window_states w where w.kind = $2::text and w.owner_key = $1::uuid::text),
		       (select w.block_state from embedding_window_states w where w.kind = $2::text and w.owner_key = $1::uuid::text),
		       (select coalesce(jsonb_object_agg(e.id, row(e.*)::text), '{}') from embeddings e
		        where e.kind = $2::text and split_part(e.id, '#', 1) = $1::uuid::text)
		from document_block_versions v where v.artifact_id = $1::uuid
	`, document, refs.DocumentWindowKind).Scan(&held.marked, &held.row, &held.stamp, &held.stamped, &held.windows); err != nil {
		t.Fatalf("read the window state of %s: %v", document, err)
	}
	return held
}

// oweWindows marks document owed its windows (windows_owed_at), as a version write that moves its
// blocks and a route that removes one of its window rows mark it. name names it in a failure.
func oweWindows(t *testing.T, database *store.Store, document, name string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		update document_block_versions set windows_owed_at = coalesce(windows_owed_at, now())
		where artifact_id = $1 returning true
	`, document).Scan(new(bool)); err != nil {
		t.Fatalf("mark %s owed its windows: %v", name, err)
	}
}

// retireKeepingTyping keeps typing in document as the save of a retired document keeps it
// (TestTheSaveOfARetiredDocumentsTypingKeepsItAndWritesNoVersion): service takes text as a
// browser's edit (browserReplaceText), the document is retired (retireAsItStands), and the
// settlement then stores the edit (settleCurrentGeneration). It fails unless the document then
// holds versions versions, owes no settlement and reads typed. name names the document in each
// failure.
func retireKeepingTyping(t *testing.T, database *store.Store, service *Service, document, name, text, typed string, versions int) {
	t.Helper()
	ctx := context.Background()
	browserReplaceText(t, service, document, text, model.Actor{Kind: "user", ID: "alice"})
	retireAsItStands(t, database, document, name)
	settleCurrentGeneration(t, service, document)
	var stored, pending int
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from artifact_versions where artifact_id = $1),
		       (select count(*) from doc_settlements_pending where artifact_id = $1)
	`, document).Scan(&stored, &pending); err != nil {
		t.Fatalf("read %s's versions and pending settlement: %v", name, err)
	}
	live, _, err := service.TextWithBlocks(ctx, document)
	if err != nil || !strings.Contains(live, typed) || stored != versions || pending != 0 {
		t.Fatalf("after the retired save %s holds %d version(s) and %d pending settlement(s) and reads %q (%v); want %d version(s), none pending and the typing kept",
			name, stored, pending, live, err, versions)
	}
}

// retireAsItStands retires document as it stands, in a transaction of its own (RetireDocument):
// no edit comes before the retirement, so the document keeps no typing unless its caller made
// some. name names the document in each failure.
func retireAsItStands(t *testing.T, database *store.Store, document, name string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the retirement of %s: %v", name, err)
	}
	defer tx.Rollback(ctx)
	if _, err := RetireDocument(ctx, tx, document, model.Actor{Kind: "user", ID: "alice"}, "The test retires it."); err != nil {
		t.Fatalf("retire %s: %v", name, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the retirement of %s: %v", name, err)
	}
}

// assertStandKept fails where pass moved a retired document's document_block_versions row from
// before to after other than by a debt: a version stated other than the one it held, a stand
// (store_version) moved, or a mark (store_owed_at) it held cleared, which a pass that indexed the
// document or stated its blocks writes. A debt taken - a null version, or a mark - is no failure:
// a retired document's row may take one, which no reader of the backlog counts. name names the
// document.
func assertStandKept(t *testing.T, before, after blockRowState, pass, name string) {
	t.Helper()
	if after.version != nil && standsText(after.version) != standsText(before.version) ||
		standsText(after.stand) != standsText(before.stand) || before.marked && !after.marked {
		t.Errorf("after %s %s's document_block_versions row is %s, want %s or that row with a debt taken, its stand and the mark it held kept",
			pass, name, after, before)
	}
}

// assertFormsSettledAsGone fails unless each of passes, one for each queue of the forms duty in the
// order formsDutyPass runs them, settled as gone the rows gone counts of its queue (formsRowsGone),
// indexed no document and left none owed. what names the passes.
func assertFormsSettledAsGone(t *testing.T, passes []RefsFormsTick, gone map[string]int, what string) {
	t.Helper()
	for index, drain := range newFormsDrains() {
		table := drain.queue.Table()
		if pass := passes[index]; pass.Gone != gone[table] || pass.Documents != 0 || pass.Unindexed != 0 || pass.LiveAhead != 0 {
			t.Errorf("%s over %s was %+v, want %d row(s) settled as gone, each retired document's with no index", what, table, pass, gone[table])
		}
	}
}

// pinnedReads is what a read of each of blocks pinned to version 1 (`#<block>@v1`) answers, by
// block id, read as api's blockReferenceNode reads it (refs.BlockTextAt): the block's text, quoted,
// or the 404 that read answers instead.
func pinnedReads(t *testing.T, database *store.Store, document string, blocks map[string]string) map[string]string {
	t.Helper()
	reads := make(map[string]string, len(blocks))
	for id := range blocks {
		at, err := refs.BlockTextAt(context.Background(), database.Pool, document, id, 1)
		switch {
		case err != nil:
			t.Fatalf("read block %s of %s at version 1: %v", id, document, err)
		case !at.Exists || !at.Indexed:
			reads[id] = fmt.Sprintf("404, version 1 exists=%v and is indexed=%v", at.Exists, at.Indexed)
		case at.Text == nil:
			reads[id] = "404, no block at version 1"
		default:
			reads[id] = strconv.Quote(*at.Text)
		}
	}
	return reads
}

// rowsHolding names each row of document's index that holds text: a block's text at a version, a
// block row's excerpt, a mention's excerpt and a window.
func rowsHolding(t *testing.T, database *store.Store, document, text string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select 'block text ' || block_id || ' at version ' || version from document_block_texts
		where artifact_id = $1::uuid and strpos(text, $2) > 0
		union all
		select 'block row ' || block_id from document_blocks
		where artifact_id = $1::uuid and strpos(excerpt, $2) > 0
		union all
		select 'mention of ' || to_kind || ' ' || to_id from refs
		where from_kind = 'artifact' and from_id = $1::text and strpos(excerpt_text, $2) > 0
		union all
		select 'window ' || id from embeddings
		where kind = $3 and split_part(id, '#', 1) = $1::text and strpos(text_snapshot, $2) > 0
	`, document, text, refs.DocumentWindowKind)
	if err != nil {
		t.Fatalf("read the rows of %s holding %q: %v", document, text, err)
	}
	holding, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the rows of %s holding %q: %v", document, text, err)
	}
	return holding
}

// formsDutyPass runs one pass of each queue of the forms duty, from its start, in the order the
// duty's tick runs them (newFormsDrains), and answers each pass.
func formsDutyPass(t *testing.T, service *Service) []RefsFormsTick {
	t.Helper()
	var passes []RefsFormsTick
	for _, drain := range newFormsDrains() {
		pass, err := service.ReconcileRefsForms(context.Background(), drain.queue, refs.Owed{}, newFormsLiveAhead())
		if err != nil {
			t.Fatalf("forms drain pass over %s: %v", drain.queue.Table(), err)
		}
		passes = append(passes, pass)
	}
	return passes
}

// blockStandRow is document's row of document_block_versions as text: the version its blocks
// stand at, the version the store states, this build's mark and its rule, and the windows' mark.
func blockStandRow(t *testing.T, database *store.Store, document string) string {
	t.Helper()
	var row string
	if err := database.Pool.QueryRow(context.Background(), `
		select row(version, store_version, store_owed_at, store_owed_rule, windows_owed_at)::text
		from document_block_versions where artifact_id = $1
	`, document).Scan(&row); err != nil {
		t.Fatalf("read the block index row of %s: %v", document, err)
	}
	return row
}
