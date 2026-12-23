package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// listSpec is a document whose requirement holds a list, one item of which mentions CORE-2 and
// whose last item holds a word no other text of these rows holds.
const listSpec = ":::requirement{#r-lost}\nThe reply keeps every item of the list below.\n\n" +
	"- The first item cites dispatch://CORE-2 for its answer.\n" +
	"- The last item holds the word rollforward-late-word.\n:::\n"

// nestedListSpec is a document whose requirement holds a list with a list nested in its first
// item, whose blocks no window covers: a window holds its parent's text.
const nestedListSpec = ":::requirement{#r-nested}\nThe reply keeps the nested list below.\n\n" +
	"- An outer item.\n  - An inner item holds the word rollforward-nested-word.\n- A last outer item.\n:::\n"

// earlierBuild is a process of the release before the lists, as far as these rows need one: its
// document service reads each of documents as outside its schema, as that release reads a document
// whose typed block holds a list, so its index and window passes over such a document
// (indexOwedDocument, windowDocument) write what that release's do: the document indexed with no
// block and its mentions recorded with no excerpt (refs.QueueRecordExcerpts with
// refs.MentionExcerpts of no block), and every window of it deleted with its marker settled.
func earlierBuild(t *testing.T, database *store.Store, documents ...string) *Service {
	t.Helper()
	answers := make(map[string]readAnswer, len(documents))
	for _, document := range documents {
		answers[document] = readAnswer{err: fmt.Errorf("%w: a build before the lists reads a typed block holding a list as outside its schema", ErrDocOutsideSchema)}
	}
	deps := testServiceDeps(database)
	deps.Persistence = &answeredReads{VersionedStore: NewPgVersioned(database), answers: answers, reads: map[string]int{}}
	deps.Settle = time.Hour
	return newSeamService(t, deps)
}

// derivedState is what the store holds derived from a document: its block index row, its block
// rows and the text of each block (document_block_texts, every version's), its mention of CORE-2
// with that mention's excerpt and the version it is stamped at, and its window rows.
type derivedState struct {
	version           *int
	marked, owedWins  bool
	blocks            int
	texts             string
	mentioned         bool
	mentionAt         *int
	mentionText       *string
	windows           int
	freshness         *int
	blockIDs, covered []string
}

func (state derivedState) String() string {
	text := "none"
	if state.mentionText != nil {
		text = fmt.Sprintf("%q", *state.mentionText)
	}
	return fmt.Sprintf("block index at %s (marked %t, windows owed %t), %d blocks holding %q, mention of CORE-2 %t stamped at %s with excerpt %s, %d windows",
		standsText(state.version), state.marked, state.owedWins, state.blocks, state.texts, state.mentioned, standsText(state.mentionAt), text, state.windows)
}

func derivedOf(t *testing.T, database *store.Store, document string) derivedState {
	t.Helper()
	var state derivedState
	if err := database.Pool.QueryRow(context.Background(), `
		select v.version, v.store_owed_at is not null, v.windows_owed_at is not null,
		       (select count(*) from document_blocks b where b.artifact_id = v.artifact_id),
		       coalesce((select string_agg(t.text, ' ' order by t.block_id, t.version) from document_block_texts t where t.artifact_id = v.artifact_id), ''),
		       exists (select 1 from refs r where r.from_kind = 'artifact' and r.from_id = v.artifact_id::text and r.to_kind = 'issue' and r.to_id = 'CORE-2'),
		       (select r.excerpt_version from refs r where r.from_kind = 'artifact' and r.from_id = v.artifact_id::text and r.to_kind = 'issue' and r.to_id = 'CORE-2'),
		       (select r.excerpt_text from refs r where r.from_kind = 'artifact' and r.from_id = v.artifact_id::text and r.to_kind = 'issue' and r.to_id = 'CORE-2'),
		       (select count(*) from embeddings e where e.kind = $2 and split_part(e.id, '#', 1) = v.artifact_id::text),
		       (select f.version from reference_excerpt_freshness f where f.artifact_id = v.artifact_id),
		       coalesce((select array_agg(b.block_id order by b.block_id) from document_blocks b where b.artifact_id = v.artifact_id), '{}'),
		       coalesce((select array_agg(distinct c order by c) from embeddings e, unnest(e.covers) c
		                 where e.kind = $2 and split_part(e.id, '#', 1) = v.artifact_id::text), '{}')
		from document_block_versions v where v.artifact_id = $1
	`, document, refs.DocumentWindowKind).Scan(&state.version, &state.marked, &state.owedWins, &state.blocks, &state.texts,
		&state.mentioned, &state.mentionAt, &state.mentionText, &state.windows, &state.freshness, &state.blockIDs, &state.covered); err != nil {
		t.Fatalf("read what the store holds derived from %s: %v", document, err)
	}
	return state
}

// indexAsTheEarlierBuild has earlier index document at its version 1 and window it, as the release
// before the lists does a document it reads as outside its schema, and fails unless the document
// is left as that release leaves it: indexed at version 1 with no block row and no mark, its
// mention of CORE-2 stamped 1 with no excerpt, and no window row and no window marker.
func indexAsTheEarlierBuild(t *testing.T, database *store.Store, earlier *Service, document string) {
	t.Helper()
	if indexed, _, _, err := earlier.indexOwedDocument(context.Background(), owedDocument{id: document, version: 1}, nil); err != nil || !indexed {
		t.Fatalf("the earlier build's index of %s answered indexed=%t (%v), want it indexed", document, indexed, err)
	}
	windowAsTheEarlierBuild(t, earlier, document)
	state := derivedOf(t, database, document)
	if state.version == nil || *state.version != 1 || state.marked || state.blocks != 0 ||
		!state.mentioned || state.mentionAt == nil || *state.mentionAt != 1 || state.mentionText != nil ||
		state.windows != 0 || state.owedWins {
		t.Fatalf("the earlier build left %s at %s, want version 1 unmarked with no block, its mention stamped 1 with no excerpt and no window: this row proves nothing of what it left", document, state)
	}
}

// windowAsTheEarlierBuild has earlier's window pass write document's windows: none, for a document
// it reads as outside its schema, with its marker settled.
func windowAsTheEarlierBuild(t *testing.T, earlier *Service, document string) {
	t.Helper()
	if windowed, _, err := earlier.windowDocument(context.Background(), document); err != nil || !windowed {
		t.Fatalf("the earlier build's window pass over %s answered windowed=%t (%v), want its windows written", document, windowed, err)
	}
}

// recordAsTheEarlierBuild has the earlier build's excerpt reconciliation record document's
// mentions at version 1 with no excerpt, as it records a document it reads as outside its schema:
// owed first, as a version too large to cut owes them (refs.ClearExcerpts), then recorded
// (refs.RecordExcerpts with none).
func recordAsTheEarlierBuild(t *testing.T, database *store.Store, document string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		refs.ClearExcerpts(b, document)
		return nil
	}); err != nil {
		t.Fatalf("owe the mentions of %s: %v", document, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := refs.RecordExcerpts(ctx, database.Pool, document, 1, nil); err != nil {
		t.Fatalf("record the mentions of %s with no excerpt: %v", document, err)
	}
}

// rollForward is one block-index loop on service, as RunBlockIndexReconciliation keeps one: the
// cursors each tick leaves for the next and the memo, across its ticks. seams are the step's test
// hooks, and marked holds, in order, each document the step marked.
type rollForward struct {
	t        *testing.T
	database *store.Store
	service  *Service
	memo     *blockIndexMemo
	cursors  BlockIndexCursors
	seams    rederiveSeams
	marked   []string
}

func newRollForward(t *testing.T, database *store.Store, service *Service) *rollForward {
	return &rollForward{t: t, database: database, service: service, memo: newBlockIndexMemo()}
}

// tick runs one tick of the loop and answers it.
func (r *rollForward) tick() BlockIndexTick {
	r.t.Helper()
	seams := r.seams
	seams.marked = func(artifactID string) {
		r.marked = append(r.marked, artifactID)
		if r.seams.marked != nil {
			r.seams.marked(artifactID)
		}
	}
	tick, err := r.service.ReconcileBlockIndex(context.WithValue(context.Background(), rederiveSeamsKey{}, seams), r.cursors, r.memo)
	if err != nil {
		r.t.Fatalf("block index tick: %v", err)
	}
	r.cursors = tick.Cursor
	return tick
}

// ticksAWrapTakes is how many ticks one pass of the step's walk over the store's rows takes, one
// more than the full slices they fill: the tick that reads fewer than a full slice ends the pass.
func (r *rollForward) ticksAWrapTakes() int {
	r.t.Helper()
	var rows int
	if err := r.database.Pool.QueryRow(context.Background(), `select count(*) from document_block_versions`).Scan(&rows); err != nil {
		r.t.Fatalf("count the rows the walk reads: %v", err)
	}
	return rows/reindexScanBatch + 1
}

// wrap runs ticks until the step's walk has read the store's last row and come back to the start
// (BlockIndexCursors.Rederive empty): one reconciliation pass over the store. It answers the
// documents the step marked in it, and logs how long the wrap and its longest tick took.
func (r *rollForward) wrap() []string {
	r.t.Helper()
	from := len(r.marked)
	started, longest := time.Now(), time.Duration(0)
	for ticks := range r.ticksAWrapTakes() {
		ticked := time.Now()
		back := r.tick().Cursor.Rederive == ""
		longest = max(longest, time.Since(ticked))
		if back {
			r.t.Logf("one wrap took %d ticks in %s, its longest tick %s", ticks+1, time.Since(started), longest)
			return slices.Clone(r.marked[from:])
		}
	}
	r.t.Fatalf("the walk had not come back to the start after the ticks a pass over the store takes")
	return nil
}

// A document whose requirement holds a list, which the release before the lists indexed as holding
// no block - its mention of CORE-2 recorded with no excerpt and no window written - is marked within
// one wrap, and this build's arms write its blocks, their texts with the list's words, the mention's
// excerpt and its windows in it.
func TestTheRollForwardDerivesAgainADocumentIndexedWithNoBlock(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	indexAsTheEarlierBuild(t, database, earlierBuild(t, database, spec), spec)

	if marked := newRollForward(t, database, service).wrap(); !slices.Equal(marked, []string{spec}) {
		t.Errorf("one wrap marked %v, want %s, which holds no block row though its latest version holds a list", marked, spec)
	}
	after := derivedOf(t, database, spec)
	if after.blocks == 0 || !strings.Contains(after.texts, "rollforward-late-word") {
		t.Errorf("after one wrap %s holds %s, want its blocks with the list's last item", spec, after)
	}
	if after.mentionText == nil || !strings.Contains(*after.mentionText, "cites") {
		t.Errorf("after one wrap %s holds %s, want the mention's excerpt the list item that cites CORE-2", spec, after)
	}
	if after.windows == 0 || after.owedWins {
		t.Errorf("after one wrap %s holds %s, want its windows written", spec, after)
	}
}

// A document whose blocks this build indexed, and whose windows the release before the lists then
// deleted with their marker, reading it as holding no block, is marked within one wrap, and the
// window arm writes its windows under its blocks in it.
func TestTheRollForwardDerivesAgainTheWindowsOfADocumentWithBlocks(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	reconcileBlockIndex(t, service, "")
	if indexed := derivedOf(t, database, spec); indexed.blocks == 0 || indexed.windows == 0 {
		t.Fatalf("this build left %s at %s, want blocks and windows: this row proves nothing of a window an earlier build deleted", spec, indexed)
	}
	windowAsTheEarlierBuild(t, earlierBuild(t, database, spec), spec)
	if bare := derivedOf(t, database, spec); bare.blocks == 0 || bare.windows != 0 || bare.owedWins {
		t.Fatalf("the earlier build left %s at %s, want its blocks with no window and no window marker", spec, bare)
	}

	if marked := newRollForward(t, database, service).wrap(); !slices.Equal(marked, []string{spec}) {
		t.Errorf("one wrap marked %v, want %s, whose blocks hold text and which holds no window", marked, spec)
	}
	after := derivedOf(t, database, spec)
	if after.windows == 0 || len(after.covered) == 0 {
		t.Fatalf("after one wrap %s holds %s, want its windows written", spec, after)
	}
	for _, block := range after.covered {
		if !slices.Contains(after.blockIDs, block) {
			t.Errorf("after one wrap a window of %s covers %s, want only its blocks %v", spec, block, after.blockIDs)
		}
	}
	if texts := windowTextsOf(t, database, refs.DocumentWindowKind, spec); !slices.ContainsFunc(slices.Collect(maps.Values(texts)), func(text string) bool {
		return strings.Contains(text, "rollforward-late-word")
	}) {
		t.Errorf("after one wrap no window of %s holds the list's last item: %v", spec, texts)
	}
}

// A document whose blocks this build indexed, whose mention of CORE-2 inside the list the release
// before the lists then recorded at the latest version with no excerpt, and whose freshness stands
// at that version, is marked within one wrap, and its excerpt is recorded with the list item's
// words in it.
func TestTheRollForwardDerivesAgainTheExcerptsOfASourceWithBlocks(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	reconcileBlockIndex(t, service, "")
	if indexed := derivedOf(t, database, spec); indexed.blocks == 0 || indexed.mentionText == nil {
		t.Fatalf("this build left %s at %s, want its blocks and its mention's excerpt", spec, indexed)
	}
	recordAsTheEarlierBuild(t, database, spec)
	if recorded := derivedOf(t, database, spec); recorded.blocks == 0 || recorded.mentionAt == nil || *recorded.mentionAt != 1 ||
		recorded.mentionText != nil || recorded.freshness == nil || *recorded.freshness != 1 {
		t.Fatalf("the earlier build left %s at %s with freshness %s, want its blocks, its mention stamped 1 with no excerpt and freshness 1",
			spec, recorded, standsText(recorded.freshness))
	}

	if marked := newRollForward(t, database, service).wrap(); !slices.Equal(marked, []string{spec}) {
		t.Errorf("one wrap marked %v, want %s, whose mention inside the list holds no excerpt", marked, spec)
	}
	if after := derivedOf(t, database, spec); after.mentionText == nil || !strings.Contains(*after.mentionText, "cites") {
		t.Errorf("after one wrap %s holds %s, want the mention's excerpt the list item that cites CORE-2", spec, after)
	}
}

// A document whose requirement holds a nested list, indexed and windowed by this build, holds
// windows that leave out the nested blocks, whose text the window of their parent holds; no wrap
// marks it.
func TestTheRollForwardMarksNoWidenedDocumentWhoseWindowsStand(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", nestedListSpec, "")
	settle(t, database, spec)
	reconcileBlockIndex(t, service, "")
	indexed := derivedOf(t, database, spec)
	uncovered := slices.DeleteFunc(slices.Clone(indexed.blockIDs), func(block string) bool { return slices.Contains(indexed.covered, block) })
	if indexed.windows == 0 || len(uncovered) == 0 {
		t.Fatalf("this build left %s at %s, with windows covering %v of its blocks %v; want windows that leave some block out: this row proves nothing of a nested block",
			spec, indexed, indexed.covered, indexed.blockIDs)
	}

	loop := newRollForward(t, database, service)
	for wrap := 1; wrap <= 3; wrap++ {
		if marked := loop.wrap(); len(marked) != 0 {
			t.Errorf("wrap %d marked %v, want nothing: the windows of %s stand, leaving out its nested blocks %v", wrap, marked, spec, uncovered)
		}
	}
}

// createStatelessDocument creates document slug of CORE-1, id its uuid (empty: one the database
// draws), whose version 1 holds markdown and which holds no stored state, as a document no room
// ever wrote: whatever its version holds, the documents arm indexes it with no block and the window
// arm windows it as none (indexOwedDocument, windowDocument).
func createStatelessDocument(t *testing.T, database *store.Store, id, slug, markdown string) string {
	t.Helper()
	ctx := context.Background()
	if err := database.Pool.QueryRow(ctx, `
		insert into artifacts (id, issue_key, project_key, slug, name, kind, is_primary, created_by)
		values (coalesce(nullif($1, '')::uuid, gen_random_uuid()), 'CORE-1', 'CORE', $2, $2 || '.md', 'doc', false, '{"kind":"user","id":"alice"}')
		returning id::text
	`, id, slug).Scan(&id); err != nil {
		t.Fatalf("create document %s: %v", slug, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, id, markdown); err != nil {
		t.Fatalf("write version 1 of %s: %v", slug, err)
	}
	return id
}

// A document the documents arm indexes with no block though its latest version holds text, and one
// whose block rows hold text while this build reads its stored state as outside its schema, so the
// window arm writes it no window, are each marked once in two wraps: the arm that serves each mark
// reports that it left the document with nothing more to derive at that version. Once another loop
// of this build has indexed a new version of each, each is marked once again in two wraps.
func TestTheRollForwardMarksADocumentWithNothingToDeriveOncePerVersion(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	blockless := createStatelessDocument(t, database, "", "blockless", "A paragraph no stored state holds.\n")
	unreadable := createOwedDocument(t, database, service, "CORE-1", "", "unreadable", "A paragraph this build reads as outside its schema.\n", "")
	settle(t, database, unreadable)
	reconcileBlockIndex(t, service, "")
	if state := derivedOf(t, database, blockless); state.version == nil || *state.version != 1 || state.blocks != 0 {
		t.Fatalf("this build left %s at %s, want version 1 indexed with no block: this row proves nothing of a document indexed with no block", blockless, state)
	}
	closeDocumentRoom(t, service, unreadable)
	if err := OutsideSchemaCorruptionsForTest[0].Corrupt(ctx, database, unreadable); err != nil {
		t.Fatalf("store %s outside the schema: %v", unreadable, err)
	}
	if windowed, _, err := service.windowDocument(ctx, unreadable); err != nil || !windowed {
		t.Fatalf("the window pass over %s answered windowed=%t (%v), want its windows written as none", unreadable, windowed, err)
	}
	if state := derivedOf(t, database, unreadable); state.version == nil || *state.version != 1 || state.blocks == 0 || state.windows != 0 || state.owedWins {
		t.Fatalf("%s stands at %s, want version 1 with its blocks and no window: this row proves nothing of a document the window arm windows as none", unreadable, state)
	}

	loop := newRollForward(t, database, service)
	twice := func(when string) {
		t.Helper()
		first, second := loop.wrap(), loop.wrap()
		slices.Sort(first)
		if want := []string{blockless, unreadable}; !slices.Equal(first, sortedStrings(want)) || len(second) != 0 {
			t.Errorf("%s two wraps marked %v, then %v; want each of %s (no block) and %s (no window) marked once, in the first", when, first, second, blockless, unreadable)
		}
	}
	twice("at version 1")

	nextVersionRow(t, database, blockless, "A second paragraph no stored state holds.\n")
	nextVersionRow(t, database, unreadable, "A second paragraph this build reads as outside its schema.\n")
	reconcileBlockIndex(t, service, "")
	for _, document := range []string{blockless, unreadable} {
		if at := blockIndexAt(t, database, document); at == nil || *at != 2 {
			t.Fatalf("another loop left %s indexed at %s, want version 2", document, standsText(at))
		}
	}
	twice("at version 2")
}

// A document whose requirement holds a list, which the release before the lists indexed as holding
// no block, is marked by the step; before this build's documents arm reaches it, a pass of that
// release, of the same marking rule, indexes it as none again and clears the mark. The next wrap
// marks it again, and this build's index serves its blocks and its mention's excerpt.
func TestTheRollForwardFindsAgainAMarkARuleOnePassCleared(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	earlier := earlierBuild(t, database, spec)
	indexAsTheEarlierBuild(t, database, earlier, spec)

	loop := newRollForward(t, database, service)
	cleared := false
	loop.seams.marked = func(artifactID string) {
		if artifactID != spec || cleared {
			return
		}
		cleared = true
		if indexed, _, _, err := earlier.indexOwedDocument(ctx, owedDocument{id: spec, version: 1}, nil); err != nil || !indexed {
			t.Errorf("the earlier build's pass over the marked %s answered indexed=%t (%v), want it indexed", spec, indexed, err)
		}
		if _, _, err := earlier.windowDocument(ctx, spec); err != nil {
			t.Errorf("the earlier build's window pass over %s: %v", spec, err)
		}
	}
	if marked := loop.wrap(); !slices.Equal(marked, []string{spec}) {
		t.Fatalf("the first wrap marked %v, want %s", marked, spec)
	}
	if state := derivedOf(t, database, spec); !cleared || state.marked || state.version == nil || *state.version != 1 || state.blocks != 0 {
		t.Fatalf("after the first wrap %s stands at %s, want the earlier pass's index of it as none, its mark cleared: this row proves nothing of a cleared mark", spec, state)
	}

	marked := loop.wrap()
	after := derivedOf(t, database, spec)
	if after.blocks == 0 || !strings.Contains(after.texts, "rollforward-late-word") {
		t.Errorf("after the next wrap %s holds %s, want its blocks with the list's last item", spec, after)
	}
	if after.mentionText == nil || !strings.Contains(*after.mentionText, "cites") {
		t.Errorf("after the next wrap %s holds %s, want the mention's excerpt the list item that cites CORE-2", spec, after)
	}
	if !slices.Equal(marked, []string{spec}) {
		t.Errorf("the next wrap marked %v, want %s again", marked, spec)
	}
}

// A document whose requirement holds a list, which the release before the lists indexed as holding
// no block, is marked by the step; before this build's index, that release's reconciliation records
// its mentions at the latest version with no excerpt, so this build's index of that version leaves
// them (refs.RecordExcerpts' rule 4). The next wrap marks the document again and its excerpt is
// recorded with the list item's words.
func TestTheRollForwardMarksAgainAnExcerptAnotherBuildStampedEmpty(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	ctx := context.Background()
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	indexAsTheEarlierBuild(t, database, earlierBuild(t, database, spec), spec)

	loop := newRollForward(t, database, service)
	stamped := false
	loop.seams.marked = func(artifactID string) {
		if artifactID != spec || stamped {
			return
		}
		stamped = true
		if _, err := refs.RecordExcerpts(ctx, database.Pool, spec, 1, nil); err != nil {
			t.Errorf("record the mentions of %s with no excerpt, as the earlier build's reconciliation does: %v", spec, err)
		}
	}
	if marked := loop.wrap(); !slices.Equal(marked, []string{spec}) {
		t.Fatalf("the first wrap marked %v, want %s", marked, spec)
	}
	if state := derivedOf(t, database, spec); !stamped || state.blocks == 0 || state.mentionAt == nil || *state.mentionAt != 1 || state.mentionText != nil {
		t.Fatalf("after the first wrap %s stands at %s, want its blocks with its mention stamped 1 with no excerpt: this row proves nothing of an excerpt another build stamped empty", spec, state)
	}

	loop.wrap()
	if after := derivedOf(t, database, spec); after.mentionText == nil || !strings.Contains(*after.mentionText, "cites") {
		t.Errorf("after the next wrap %s holds %s, want the mention's excerpt the list item that cites CORE-2", spec, after)
	}
}

// A document whose mention inside the list the release before the lists recorded with no excerpt
// is retired after the step's walk read it and before its mark: the mark's transaction reads the
// retirement again under the owner's lock and writes nothing, so the document's mention rows keep
// their excerpts and its block index row holds no mark.
func TestTheRollForwardMarksNothingForADocumentRetiredBeforeTheMark(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	spec := createOwedDocument(t, database, service, "CORE-1", "", "spec", listSpec, "")
	settle(t, database, spec)
	reconcileBlockIndex(t, service, "")
	recordAsTheEarlierBuild(t, database, spec)
	before, beforeRow := excerptRowsText(readStoredRefs(t, database, spec)), blockRowOf(t, database, spec)
	if !strings.Contains(before, "stamped version 1") {
		t.Fatalf("the mentions of %s are %s, want them stamped at version 1: this row proves nothing of a clear", spec, before)
	}

	loop := newRollForward(t, database, service)
	loop.seams.beforeLock = func(artifactID string) {
		if artifactID == spec {
			retireCommitted(t, database, spec)
		}
	}
	if tick := loop.tick(); tick.Rederived != 0 || len(loop.marked) != 0 {
		t.Errorf("the tick marked %v (Rederived %d), want nothing: %s was retired before its mark", loop.marked, tick.Rederived, spec)
	}
	if after := excerptRowsText(readStoredRefs(t, database, spec)); after != before {
		t.Errorf("the mentions of %s are %s after the tick, want them as they were, %s", spec, after, before)
	}
	if row := blockRowOf(t, database, spec); row.String() != beforeRow.String() {
		t.Errorf("the block index row of %s is %s after the tick, want it as it was, %s", spec, row, beforeRow)
	}
}

// A document whose latest version is blank, as an issue's spec.md is when the issue is created with
// none, and a retired document the release before the lists indexed as holding no block though its
// latest version holds a list, are never marked.
func TestTheRollForwardLeavesBlankAndRetiredDocumentsUnmarked(t *testing.T) {
	t.Parallel()
	database, service := blockIndexService(t)
	blank := createOwedDocument(t, database, service, "CORE-1", "", "spec", "", "")
	retired := createOwedDocument(t, database, service, "CORE-1", "", "retired", listSpec, "")
	for _, document := range []string{blank, retired} {
		settle(t, database, document)
	}
	indexAsTheEarlierBuild(t, database, earlierBuild(t, database, retired), retired)
	retireCommitted(t, database, retired)
	reconcileBlockIndex(t, service, "")
	if state := derivedOf(t, database, blank); state.version == nil || *state.version != 1 || state.blocks != 0 {
		t.Fatalf("this build left %s at %s, want version 1 indexed with no block", blank, state)
	}

	loop := newRollForward(t, database, service)
	for wrap := 1; wrap <= 2; wrap++ {
		for _, document := range loop.wrap() {
			switch document {
			case blank:
				t.Errorf("wrap %d marked %s, whose latest version is blank", wrap, blank)
			case retired:
				t.Errorf("wrap %d marked %s, which is retired", wrap, retired)
			default:
				t.Errorf("wrap %d marked %s, which no row made", wrap, document)
			}
		}
	}
}

// With the walk's slice set to two rows, three documents the memo holds at their latest version,
// each indexed with no block, stand ahead of a document whose list the release before the lists
// indexed as no block. One tick's walk reads no more than two rows of document_block_versions, and
// the list document is marked within one wrap.
//
//nolint:paralleltest // it sets reindexScanBatch, a package variable every tick of the package reads.
func TestTheRollForwardReadsABoundedSliceOfTheStorePerTick(t *testing.T) {
	defer func(batch int) { reindexScanBatch = batch }(reindexScanBatch)
	reindexScanBatch = 2
	database, service := blockIndexService(t)
	ctx := context.Background()
	held := make([]string, 3)
	for index := range held {
		held[index] = createStatelessDocument(t, database, fmt.Sprintf("00000000-0000-4000-8000-%012d", index+1),
			fmt.Sprintf("held-%d", index), fmt.Sprintf("Paragraph %d, which no stored state holds.\n", index))
	}
	reconcileBlockIndex(t, service, "")
	loop := newRollForward(t, database, service)
	if marked := loop.wrap(); !slices.Equal(sortedStrings(marked), held) {
		t.Fatalf("the first wrap marked %v, want each of %v, which the arms that serve those marks leave in the memo", marked, held)
	}

	list := createOwedDocument(t, database, service, "CORE-1", "ffffffff-ffff-4fff-bfff-ffffffffffff", "list", listSpec, "")
	settle(t, database, list)
	indexAsTheEarlierBuild(t, database, earlierBuild(t, database, list), list)

	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, rederiveScanStatement, []string{"set local enable_seqscan = off"},
		rederiveWalkStart, service.markingRule, reindexScanBatch)
	read := 0.0
	for _, scan := range explaintest.ScanReads(t, plan) {
		if scan.Relation == "document_block_versions" {
			read += scan.RowsRead
		}
	}
	if read > float64(reindexScanBatch) {
		t.Errorf("one tick's walk read %.0f rows of document_block_versions, want at most the slice of %d:\n%s", read, reindexScanBatch, plan)
	}

	from := len(loop.marked)
	for range loop.ticksAWrapTakes() {
		if loop.tick().Cursor.Rederive == "" {
			break
		}
	}
	if marked := loop.marked[from:]; !slices.Equal(marked, []string{list}) {
		t.Errorf("the ticks of one wrap marked %v, want %s alone, behind the %d documents the memo holds", marked, list, len(held))
	}
}

// A tick whose step marks two documents answers Rederived 2, and writes rederived=2 on its
// block-index line; a tick whose step marks none answers 0.
func TestTheRollForwardCountsItsMarksOnTheTick(t *testing.T) {
	t.Parallel()
	database, seeder := blockIndexService(t)
	ctx := context.Background()
	logs := &storetest.LockedLog{}
	deps := testServiceDeps(database)
	deps.Settle, deps.Logger = time.Hour, slog.New(slog.NewJSONHandler(logs, nil))
	service := newSeamService(t, deps)
	documents := []string{
		createOwedDocument(t, database, seeder, "CORE-1", "", "first", listSpec, ""),
		createOwedDocument(t, database, seeder, "CORE-1", "", "second", listSpec, ""),
	}
	for _, document := range documents {
		settle(t, database, document)
	}
	memo := newBlockIndexMemo()
	var cursors BlockIndexCursors
	tick := func() BlockIndexTick {
		t.Helper()
		ticked, err := service.ReconcileBlockIndex(ctx, cursors, memo)
		if err != nil {
			t.Fatalf("block index tick: %v", err)
		}
		cursors = ticked.Cursor
		return ticked
	}
	if first := tick(); first.Documents != 2 || first.Windows != 2 {
		t.Fatalf("the first tick = %#v, want both documents indexed and windowed", first)
	}
	earlier := earlierBuild(t, database, documents...)
	unwindow := func() {
		t.Helper()
		for _, document := range documents {
			windowAsTheEarlierBuild(t, earlier, document)
		}
	}

	unwindow()
	if marking := tick(); marking.Rederived != 2 {
		t.Errorf("a tick that marks both documents answered Rederived %d, want 2", marking.Rederived)
	}
	unwindow()
	var logged BlockIndexTick
	_, cursors = service.blockIndexTick(ctx, cursors, memo, &logged)
	if logged.Rederived != 2 {
		t.Errorf("the tick the loop logged answered Rederived %d, want 2", logged.Rederived)
	}
	var line map[string]any
	for _, written := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		var fields map[string]any
		if err := json.Unmarshal([]byte(written), &fields); err == nil && fields["msg"] == "dispatch: block index" {
			line = fields
		}
	}
	if rederived, found := line["rederived"]; !found || rederived != float64(2) {
		t.Errorf("the block-index line of a tick that marks both documents is %v, want rederived=2 on it", line)
	}
	if none := tick(); none.Rederived != 0 {
		t.Errorf("a tick that marks nothing answered Rederived %d, want 0", none.Rederived)
	}
}

// excerptRowsText is the mention rows of a document as a text that tells each row's target,
// stamp, block and excerpt apart, in target order.
func excerptRowsText(rows map[refs.Target]storedRefRow) string {
	lines := make([]string, 0, len(rows))
	for target, row := range rows {
		block, text := "none", "none"
		if row.ExcerptBlockID != nil {
			block = *row.ExcerptBlockID
		}
		if row.ExcerptText != nil {
			text = fmt.Sprintf("%q", *row.ExcerptText)
		}
		lines = append(lines, fmt.Sprintf("%s %s stamped %s in block %s with excerpt %s", target.Kind, target.ID, standsText(row.ExcerptVersion), block, text))
	}
	slices.Sort(lines)
	return strings.Join(lines, "; ")
}

func sortedStrings(values []string) []string {
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	return sorted
}
