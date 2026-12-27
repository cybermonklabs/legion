package docs

// What an agent edit's index writes: on two
// documents seeded alike, one whose versions its own writes indexed and one whose versions the
// whole pass indexed (indexRenderedVersion with a whole render, which is what the block-index
// reconciliation runs), the rows of refs, the mention excerpts, document_blocks,
// document_block_texts, block_refs and the tuples the pass states are equal.
//
// These rows check parity of the stored index. TestAgentEditsTouchOnlyTheirBlocks separately
// checks the same fixtures' recorder work, so a comparison checkout without instrumentation
// can still run the answer tests.
//
// The two documents are compared by their rows alone: their ids differ, so each document's own
// uuid and ref_key are written as `<document>` before the comparison, and each timestamp as its
// rank among that document's own distinct times, so a row that carries one row's own created_at
// is compared as what it is - the same time as that other row - and not as a wall clock the two
// documents cannot share.

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// An agent edit's index writes what the whole index writes: each row seeds two documents alike,
// edits both, and compares every row and tuple the index left.
func TestAnEditsIndexWritesWhatTheWholeIndexWrites(t *testing.T) {
	t.Parallel()
	for _, row := range editIndexRows() {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// An unchanged paragraph whose `#id` and issue key named nothing when it was written holds both
// mentions once both exist, in the index an edit's own versions write as in the whole pass's.
// Version 1's paragraph writes `#q-rollout` and CORE-120 while neither names anything; CORE-120 is
// created between the versions; version 2 makes q-rollout an ask and changes nothing else; its
// settlement opens the ask's row, the one writer of the row `#q-rollout` resolves through
// (refs.documentQuestions); version 3 changes another block alone. The paragraph is unchanged at
// versions 2 and 3, so a pass that read again only the blocks a version changed and those holding
// a stored link would never read it: the derived pass reads it because it writes a reference, and
// holds both its mention of the ask and of the issue, as the whole pass does. Each copy has a
// database of its own, since an ask whose block id another document's ask already holds is
// settled as that ask's copy.
func TestAnUntouchedParagraphHoldsTheAskAndTheIssueItNamesOnceBothExist(t *testing.T) {
	t.Parallel()
	const markdown = "Alpha paragraph stands first.\n\nSee #q-rollout and CORE-120.\n\n:::callout{#q-rollout kind=\"note\" title=\"\"}\nWhich rollout?\n:::\n"
	var pairs, edges [2][]string
	for copy, whole := range []bool{false, true} {
		f := newEditIndexFixture(t)
		artifactID := f.document(t, markdown)
		editIndexCreateIssue(t, f, "CORE-120")
		f.indexing(t, artifactID, whole, []model.EditOp{{Op: "retype", Block: "q-rollout", Type: "ask"}})
		f.settling(t, artifactID, whole, func() { settleCurrentGeneration(t, f.service, artifactID) })
		f.indexing(t, artifactID, whole, []model.EditOp{{Op: "replace", Find: "Alpha paragraph stands first.", With: "Alpha paragraph stands first again."}})
		editIndexRequireMentions(t, f, artifactID, "See #q-rollout and CORE-120.", "ask", "issue CORE-120")
		pairs[copy], edges[copy] = editIndexPairsAndEdges(t, f.database, artifactID)
	}
	// The whole copy's reconciliation indexes version 2 again once its settlement opens the ask,
	// where the edited copy's next version does, so the two copies state the same pairs at
	// another version and time: they are compared by what each pair and edge names.
	if !slices.Equal(pairs[0], pairs[1]) {
		t.Errorf("the edited copy's block_refs pairs are %v; the whole pass's are %v", pairs[0], pairs[1])
	}
	if !slices.Equal(edges[0], edges[1]) {
		t.Errorf("the edited copy's document edges are %v; the whole pass's are %v", edges[0], edges[1])
	}
}

// editIndexPairsAndEdges is the block_refs pairs of artifactID, each its block, kind and target,
// and the document's own edges, each its target, in order, an ask named by its kind alone since
// each copy minted its own.
func editIndexPairsAndEdges(t *testing.T, database *store.Store, artifactID string) (pairs, edges []string) {
	t.Helper()
	target := func(kind, id string) string {
		if kind == "ask" {
			return kind
		}
		return kind + " " + id
	}
	for _, row := range pointerRowsOf(t, database, artifactID) {
		pairs = append(pairs, row.BlockID+" "+row.Kind+" "+target(row.ToKind, row.ToID))
	}
	rows, err := database.Pool.Query(context.Background(),
		`select to_kind, to_id from refs where from_kind = 'artifact' and from_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document's edges: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind, id string
		if err := rows.Scan(&kind, &id); err != nil {
			t.Fatalf("read the document's edges: %v", err)
		}
		edges = append(edges, target(kind, id))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the document's edges: %v", err)
	}
	slices.Sort(pairs)
	slices.Sort(edges)
	return pairs, edges
}

// editIndexRow is one comparison: the document both copies hold, what happens to each before the
// edit, and the edit itself, built from the document the service holds so it names that copy's
// own block ids.
type editIndexRow struct {
	name     string
	markdown string
	setup    func(t *testing.T, f *editIndexFixture)
	before   func(t *testing.T, f *editIndexFixture, artifactID string)
	ops      func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp
	cold     bool
	after    func(t *testing.T, f *editIndexFixture, artifactID string)
	custom   func(t *testing.T, f *editIndexFixture, artifactID string)
	unread   string
}

// editIndexFixture is the one database and service two copies of a row's document live on.
type editIndexFixture struct {
	database *store.Store
	service  *Service
	// documents numbers the copies, so each takes a slug of its own.
	documents      int
	wholeSnapshots bool
	snapshots      int
}

// run seeds the row's two copies, puts each through the row's steps and compares what their
// indexes hold.
func (row editIndexRow) run(t *testing.T) {
	t.Helper()
	f := newEditIndexFixture(t)
	if row.setup != nil {
		row.setup(t, f)
	}
	byTheWrite := f.document(t, row.markdown)
	byTheWholePass := f.document(t, row.markdown)
	var written editIndexSnapshot
	for _, copy := range []struct {
		artifactID string
		whole      bool
	}{{byTheWrite, false}, {byTheWholePass, true}} {
		if row.before != nil {
			row.before(t, f, copy.artifactID)
		}
		if row.cold {
			closeDocumentRoom(t, f.service, copy.artifactID)
		}
		var ops []model.EditOp
		if row.ops != nil {
			ops = row.ops(t, f, copy.artifactID)
		}
		if row.custom != nil {
			before, _ := editIndexLatestVersion(t, f, copy.artifactID)
			bound := f.service.blockIndexBound
			wholeSnapshots, previousSnapshots := f.wholeSnapshots, f.snapshots
			snapshots := 0
			f.wholeSnapshots, f.snapshots = copy.whole, 0
			func() {
				defer func() {
					f.service.blockIndexBound = bound
					snapshots = f.snapshots
					f.wholeSnapshots, f.snapshots = wholeSnapshots, previousSnapshots
				}()
				if copy.whole {
					f.service.blockIndexBound = 0
				}
				row.custom(t, f, copy.artifactID)
			}()
			after, _ := editIndexLatestVersion(t, f, copy.artifactID)
			if snapshots > 0 || after != before+1 {
				if snapshots != 2 || after != before+2 {
					t.Fatalf("the custom transaction wrote %d snapshots through version %d, want two through %d", snapshots, after, before+2)
				}
				for version := before + 1; version <= after; version++ {
					if !f.indexState(t, copy.artifactID, version).indexed {
						t.Errorf("the custom transaction omitted indexed version %d of %s", version, copy.artifactID)
					}
				}
				f.requireIndexed(t, copy.artifactID, after)
				first, err := versions.Text(context.Background(), f.database.Pool, copy.artifactID, before)
				if err != nil {
					t.Fatal(err)
				}
				final, err := versions.Text(context.Background(), f.database.Pool, copy.artifactID, after)
				if err != nil {
					t.Fatal(err)
				}
				if final.Text != first.Text {
					t.Errorf("the custom transaction's reversing edits left %q, want %q", final.Text, first.Text)
				}
			}
		} else {
			f.indexing(t, copy.artifactID, copy.whole, ops)
			if !copy.whole && row.unread != "" {
				if work, held := readBlockWork(t, f.service); held {
					if work.Read[row.unread] != 0 {
						t.Errorf("the edited copy read its untouched holder %s: %+v", row.unread, work.Read)
					}
				}
			}
		}
		if row.after != nil {
			row.after(t, f, copy.artifactID)
		}
		if !copy.whole {
			written = editIndexRead(t, f.database, byTheWrite)
		}
	}
	editIndexSnapshotsSame(t, written, editIndexRead(t, f.database, byTheWholePass))
	editIndexSame(t, f.database, byTheWrite, byTheWholePass)
}

// newEditIndexFixture is the database, the project and the issues a row's documents live on, with
// a service that settles nothing on a timer: a settlement writing a version between an edit and
// the reading of its rows would index a version the other copy has not.
func newEditIndexFixture(t *testing.T) *editIndexFixture {
	t.Helper()
	database := storetest.Open(t)
	seedEditIndexProject(t, database)
	return editIndexFixtureOn(t, database)
}

// seedEditIndexProject writes the project and the two issues a fixture's documents live on.
func seedEditIndexProject(t *testing.T, database *store.Store) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('CORE', 'Core', 'alice');
		insert into issues (key, project_key, number, title, created_by, rank) values
			('CORE-1', 'CORE', 1, 'One', '{"kind":"user","id":"alice"}', 'U'),
			('CORE-2', 'CORE', 2, 'Two', '{"kind":"user","id":"alice"}', 'V');
	`); err != nil {
		t.Fatalf("seed project CORE: %v", err)
	}
}

// editIndexFixtureOn is the fixture over database, which already holds the project and issues
// seedEditIndexProject writes.
func editIndexFixtureOn(t *testing.T, database *store.Store) *editIndexFixture {
	t.Helper()
	service := newTestServiceOn(t, database)
	service.settle = stagedAhead
	return &editIndexFixture{database: database, service: service}
}

// document seeds one copy of markdown and writes and indexes its version 1, which both copies
// take from the whole pass so they start from one index. Its blocks take ids of their own,
// minted the same way for both copies, so the two indexes name one set of blocks.
func (f *editIndexFixture) document(t *testing.T, markdown string) string {
	t.Helper()
	f.documents++
	minted := 0
	tree, err := pmdoc.ParseWithBlockIDs(markdown, func() string {
		minted++
		return fmt.Sprintf("b-%08d", minted)
	})
	if err != nil {
		t.Fatalf("parse the row's document: %v", err)
	}
	update, err := encodeDocumentTree(tree)
	if err != nil {
		t.Fatalf("encode the row's document: %v", err)
	}
	// The document's row and its node are written as this build's create writes them, through
	// QueueNewArtifact, the store function CreateDocument calls: a row with no node is a row
	// another build wrote, whose node the block-index reconciliation's object pass writes, with its
	// base attributes, on the tick that owes that pass (writeObjectNodesAnotherBuildWrote). That
	// tick is the service's first with a proven horizon, so it would state the node of whichever
	// copy stood nodeless then and of no copy made after it, and the two copies' tuples would
	// differ by when each was made. The fixture records no creation event, so what the node write
	// stated is appended at none (graphstore.NoEvent).
	ctx := context.Background()
	issue, project := "CORE-1", "CORE"
	var artifactID string
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		artifact, node, err := QueueNewArtifact(ctx, ledgerFrom(ctx), NewArtifact{
			IssueKey: &issue, Project: &project, RefPrefix: issue,
			Slug: fmt.Sprintf("index-%d", f.documents), Name: "index.md", Kind: "doc",
			CreatedBy: model.Actor{Kind: "user", ID: "alice"},
		})
		if err != nil {
			return err
		}
		artifactID = artifact.ID
		return causeInWritePhase(ctx, tx, node, graphstore.NoEvent)
	}); err != nil {
		t.Fatalf("create the row's document: %v", err)
	}
	if _, err := NewPgVersioned(f.database).AppendUpdate(ctx, artifactID, update); err != nil {
		t.Fatalf("store the row's document: %v", err)
	}
	// Version 1 is written as a build with no block index writes it (createOwedDocument), which
	// leaves the document owed one, and the reconciliation indexes it whole: both copies start
	// from the same index, and what a row compares is what their version 2 wrote.
	stored, err := documentMarkdown(tree)
	if err != nil {
		t.Fatalf("render the row's document: %v", err)
	}
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')
	`, artifactID, stored); err != nil {
		t.Fatalf("write version 1 of the row's document: %v", err)
	}
	// Allocation fixtures share this seed's document-only maintenance schedule.
	f.reconcileIndexes(t, false)
	return artifactID
}

func (f *editIndexFixture) indexing(t *testing.T, artifactID string, whole bool, ops []model.EditOp) {
	t.Helper()
	before, _ := editIndexLatestVersion(t, f, artifactID)
	wrote := false
	bound := f.service.blockIndexBound
	defer func() { f.service.blockIndexBound = bound }()
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		outcome, err := f.service.ApplyOps(ctx, artifactID, ops, editCostActor, nil)
		if err != nil || !outcome.Changed {
			return err
		}
		if whole {
			tx, _ := txFromContext(ctx)
			if err := oweDocumentIndex(ctx, tx, artifactID, refs.BlockIndexMarkingRule); err != nil {
				return err
			}
			f.service.blockIndexBound = 0
		}
		version, err := f.service.SnapshotVersion(ctx, artifactID, editCostActor)
		if err != nil {
			return err
		}
		wrote = version.Wrote
		return f.publishIndexVersion(ctx, artifactID, editCostActor, version)
	}); err != nil {
		t.Fatalf("the edit of %s: %v", artifactID, err)
	}
	after, _ := editIndexLatestVersion(t, f, artifactID)
	want := before
	if wrote {
		want++
	}
	if after != want {
		t.Fatalf("the edit of %s left version %d, want %d", artifactID, after, want)
	}
	if !whole || !wrote {
		return
	}
	state := f.indexState(t, artifactID, after)
	switch any(f.service.indexRenderedVersion).(type) {
	case func(context.Context, pgx.Tx, string, int, time.Time, string, []pmdoc.BlockOffset, *pmdoc.Node, *askBlockSources, *int64) (model.ReferenceChanges, graphstore.Uncaused, error):
		if !state.owed || state.indexed {
			t.Fatalf("the reference write of %s version %d indexed inline: owed %t, indexed %t", artifactID, after, state.owed, state.indexed)
		}
	case func(context.Context, pgx.Tx, string, int, time.Time, string, []model.ArtifactBlock, *pmdoc.Node, *askBlockSources, *int64) (model.ReferenceChanges, graphstore.Uncaused, error):
		// This comparison build's inline index is already whole and cannot defer a snapshot.
		f.requireIndexed(t, artifactID, after)
		return
	default:
		t.Fatalf("the tree's indexRenderedVersion is a %T, which the reference does not know", f.service.indexRenderedVersion)
	}
	if !f.indexState(t, artifactID, after).owed {
		t.Fatalf("the reference copy of %s version %d owes no index before reconciliation", artifactID, after)
	}
	if documents := f.reconcileIndexes(t, true); documents == 0 {
		t.Fatalf("the reference copy of %s version %d reconciled no document", artifactID, after)
	}
	f.requireIndexed(t, artifactID, after)
}

func (f *editIndexFixture) settling(t *testing.T, artifactID string, whole bool, settle func()) {
	t.Helper()
	if !whole {
		settle()
		return
	}
	before, _ := editIndexLatestVersion(t, f, artifactID)
	bound := f.service.blockIndexBound
	func() {
		f.service.blockIndexBound = 0
		defer func() { f.service.blockIndexBound = bound }()
		settle()
	}()
	after, _ := editIndexLatestVersion(t, f, artifactID)
	if after < before || after > before+1 {
		t.Fatalf("the settlement of %s left version %d after %d", artifactID, after, before)
	}
	if after != before && !f.indexState(t, artifactID, after).owed {
		t.Fatalf("the reference settlement of %s version %d left no index owed", artifactID, after)
	}
	documents := f.reconcileIndexes(t, true)
	if after != before && documents == 0 {
		t.Fatalf("the reference settlement of %s version %d reconciled no document", artifactID, after)
	}
	f.requireIndexed(t, artifactID, after)
}

func (f *editIndexFixture) reconcileIndexes(t *testing.T, drainTexts bool) int {
	t.Helper()
	documents := 0
	var tick BlockIndexTick
	for range 4 {
		tick = reconcileBlockIndex(t, f.service, "")
		documents += tick.Documents
		if tick.Documents == 0 && (!drainTexts || tick.Texts == 0 && tick.OwedDocuments == 0 && tick.OwedTexts == 0) {
			return documents
		}
	}
	if tick.OwedDocuments != 0 || drainTexts && tick.OwedTexts != 0 {
		t.Fatalf("the block index still owes work after four ticks: %+v", tick)
	}
	return documents
}

func (f *editIndexFixture) publishIndexVersion(ctx context.Context, artifactID string, actor model.Actor, version VersionResult) error {
	if !version.Wrote {
		return nil
	}
	issue := "CORE-1"
	return ledgerFrom(ctx).Queue(func(b *store.WriteBatch) error {
		if err := f.service.events.QueueAppend(b, model.Event{
			IssueKey: &issue, Type: "artifact.version", Actor: actor,
			Payload: ArtifactVersionEventPayload(artifactID, "index.md", version.Version, nil, version.Changes),
		}, func(model.Event) {}); err != nil {
			return err
		}
		refs.QueueStamp(b, "artifact", artifactID)
		graphstore.QueueCaused(b, version.Blocks, graphstore.LatestEvent)
		return nil
	})
}

type editIndexState struct {
	version *int
	owed    bool
	indexed bool
}

func (f *editIndexFixture) indexState(t *testing.T, artifactID string, version int) editIndexState {
	t.Helper()
	var state editIndexState
	if err := f.database.Pool.QueryRow(context.Background(), `
		select b.version, b.version is null or b.store_owed_at is not null,
		       exists (select 1 from document_indexed_versions v where v.artifact_id = b.artifact_id and v.version = $2)
		from document_block_versions b where b.artifact_id = $1
	`, artifactID, version).Scan(&state.version, &state.owed, &state.indexed); err != nil {
		t.Fatalf("read the index state of %s version %d: %v", artifactID, version, err)
	}
	return state
}

func (f *editIndexFixture) requireIndexed(t *testing.T, artifactID string, version int) {
	t.Helper()
	state := f.indexState(t, artifactID, version)
	if state.version == nil || *state.version != version || state.owed || !state.indexed {
		t.Fatalf("the index of %s version %d stands at %v, owed %t, indexed %t", artifactID, version, state.version, state.owed, state.indexed)
	}
}

// editIndexBlockID is the id of the first top-level block of the document whose rendering holds
// phrase.
func editIndexBlockID(t *testing.T, service *Service, artifactID, phrase string) string {
	t.Helper()
	markdown, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	at := strings.Index(markdown, phrase)
	if at < 0 {
		t.Fatalf("no block of %s holds %q: %q", artifactID, phrase, markdown)
	}
	holder := ""
	width := 0
	for _, block := range blocks {
		if block.From <= at && at < block.To && (holder == "" || block.To-block.From < width) {
			holder, width = block.ID, block.To-block.From
		}
	}
	if holder == "" {
		t.Fatalf("no block of %s holds %q: %q %#v", artifactID, phrase, markdown, blocks)
	}
	return holder
}

// editIndexTopLevelIDs is the id of each top-level block of the document the service holds, in
// document order: the blocks of the render no other block holds. A test that reads the ids from
// a parse of the document's markdown would read ids that parse minted, not the document's.
func editIndexTopLevelIDs(t *testing.T, service *Service, artifactID string) []string {
	t.Helper()
	_, blocks, err := service.TextWithBlocks(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	var ids []string
	for _, block := range blocks {
		held := false
		for _, other := range blocks {
			if other.ID != block.ID && other.From <= block.From && block.To <= other.To {
				held = true
				break
			}
		}
		if !held {
			ids = append(ids, block.ID)
		}
	}
	return ids
}

// editIndexSnapshot is everything an index pass of one document leaves: the document's own
// references with their excerpts, its blocks, its block texts, its blocks' links, the versions it
// indexed, and the tuples it stated. Every id of the document is written as `<document>` and
// every time as its rank among the snapshot's own times, so two documents indexed alike hold the
// same snapshot.
type editIndexSnapshot struct {
	Refs      []string
	Blocks    []string
	Texts     []string
	BlockRefs []string
	Indexed   []string
	Tuples    []string
}

// editIndexSame fails unless the two documents' indexes hold the same rows and tuples, naming the
// first part that differs and the first row of it.
func editIndexSame(t *testing.T, database *store.Store, byTheWrite, byTheWholePass string) {
	t.Helper()
	editIndexSnapshotsSame(t, editIndexRead(t, database, byTheWrite), editIndexRead(t, database, byTheWholePass))
}

// editIndexSnapshotsSame is editIndexSame of two indexes already read.
func editIndexSnapshotsSame(t *testing.T, write, whole editIndexSnapshot) {
	t.Helper()
	for _, part := range []struct {
		name         string
		write, whole []string
	}{
		{"refs", write.Refs, whole.Refs},
		{"document_blocks", write.Blocks, whole.Blocks},
		{"document_block_texts", write.Texts, whole.Texts},
		{"block_refs", write.BlockRefs, whole.BlockRefs},
		{"document_indexed_versions", write.Indexed, whole.Indexed},
		{"the stated tuples", write.Tuples, whole.Tuples},
	} {
		if slices.Equal(part.write, part.whole) {
			continue
		}
		for at := range max(len(part.write), len(part.whole)) {
			got, want := editIndexAt(part.write, at), editIndexAt(part.whole, at)
			if got == want {
				continue
			}
			t.Fatalf("%s row %d of the edited document reads\n  %s\nand the whole index's reads\n  %s\n(%d rows against %d)",
				part.name, at+1, got, want, len(part.write), len(part.whole))
		}
	}
}

// editIndexAt is the row at index, or a word for a document holding no row there.
func editIndexAt(rows []string, at int) string {
	if at >= len(rows) {
		return "(no row)"
	}
	return rows[at]
}

func editIndexRead(t *testing.T, database *store.Store, artifactID string) editIndexSnapshot {
	t.Helper()
	ctx := context.Background()
	var refKey string
	if err := database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref key of %s: %v", artifactID, err)
	}
	names := &editIndexNames{artifactID: artifactID, refKey: refKey, times: map[time.Time]int{}, asks: map[string]string{}}
	// The ask settlement opens for a question block has an id of its own in each copy, so a row
	// names it by its block.
	asks, err := database.Pool.Query(ctx, `select id::text, block_id from asks where block_artifact_id = $1 and block_id is not null`, artifactID)
	if err != nil {
		t.Fatalf("read the block asks of %s: %v", artifactID, err)
	}
	for asks.Next() {
		var id, block string
		if err := asks.Scan(&id, &block); err != nil {
			t.Fatalf("read the block asks of %s: %v", artifactID, err)
		}
		names.asks[id] = "<ask of " + block + ">"
	}
	if err := asks.Err(); err != nil {
		t.Fatalf("read the block asks of %s: %v", artifactID, err)
	}
	snapshot := editIndexSnapshot{}
	snapshot.Refs = editIndexRows1(t, database, names, `
		select to_kind, to_id, coalesce(excerpt_block_id, ''), coalesce(excerpt_text, ''),
			coalesce(excerpt_version::text, ''), created_at
		from refs where from_kind = 'artifact' and from_id = $1
		order by to_kind, to_id
	`, artifactID)
	snapshot.Blocks = editIndexRows1(t, database, names, `
		select block_id, node_id, type, text_sha256, excerpt, changed_version::text, changed_at,
			coalesce(parent_block_id, '(top)'), coalesce(position::text, '(none)')
		from document_blocks where artifact_id = $1 order by block_id
	`, artifactID)
	snapshot.Texts = editIndexRows1(t, database, names, `
		select block_id, version::text, coalesce(text, '(deleted)')
		from document_block_texts where artifact_id = $1 order by block_id, version
	`, artifactID)
	snapshot.BlockRefs = editIndexRows1(t, database, names, `
		select block_id, from_node, to_kind, to_id, kind, created_version::text, created_at
		from block_refs where artifact_id = $1 order by block_id, to_kind, to_id, kind
	`, artifactID)
	snapshot.Indexed = editIndexRows1(t, database, names, `
		select version::text from document_indexed_versions where artifact_id = $1 order by version
	`, artifactID)
	snapshot.Tuples = editIndexRows1(t, database, names, `
		select t.from_kind, t.from_id, t.kind, t.to_kind, t.to_id, t.asserted::text
		from graph_tuples t
		where t.from_id = $1 or t.from_id like $1 || '#%' or t.to_id = $1 or t.to_id like $1 || '#%'
		order by t.seq
	`, refKey)
	return snapshot
}

// editIndexNames writes a document's own identity out of a row: its uuid and its ref key become
// `<document>`, each block ask's id `<ask of BLOCK>`, and each time its rank among the document's
// own distinct times.
type editIndexNames struct {
	artifactID string
	refKey     string
	asks       map[string]string
	times      map[time.Time]int
}

// value is one column as the comparison reads it.
func (n *editIndexNames) value(value any) string {
	switch typed := value.(type) {
	case time.Time:
		rank, named := n.times[typed]
		if !named {
			rank = len(n.times) + 1
			n.times[typed] = rank
		}
		return fmt.Sprintf("time#%d", rank)
	case string:
		out := strings.ReplaceAll(typed, n.artifactID, "<document>")
		for id, name := range n.asks {
			out = strings.ReplaceAll(out, id, name)
		}
		return strings.ReplaceAll(out, n.refKey, "<document>")
	default:
		return fmt.Sprintf("%v", typed)
	}
}

// editIndexRows1 reads one query's rows as compared strings.
func editIndexRows1(t *testing.T, database *store.Store, names *editIndexNames, query string, args ...any) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), query, args...)
	if err != nil {
		t.Fatalf("read the index rows: %v", err)
	}
	defer rows.Close()
	var read []string
	for rows.Next() {
		values, err := rows.Values()
		if err != nil {
			t.Fatalf("scan an index row: %v", err)
		}
		parts := make([]string, 0, len(values))
		for _, value := range values {
			parts = append(parts, names.value(value))
		}
		read = append(read, strings.Join(parts, " | "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the index rows: %v", err)
	}
	return read
}

// editIndexBrowserEdit is one browser commit into the document's room: the change a row makes
// behind the index's back before the agent's edit.
func editIndexBrowserEdit(t *testing.T, f *editIndexFixture, artifactID string, edit func(tree *pmdoc.Node) *pmdoc.Node) {
	t.Helper()
	editLiveTree(t, f.service, artifactID, edit)
}

// editIndexReplace is the one-operation edit most rows take: a replace inside one block.
func editIndexReplace(find, with string) func(*testing.T, *editIndexFixture, string) []model.EditOp {
	return func(*testing.T, *editIndexFixture, string) []model.EditOp {
		return []model.EditOp{{Op: "replace", Find: find, With: with}}
	}
}

// editIndexRows lists the index comparisons, extended by editIndexMoreRows in edit_cost_more_test.go.
func editIndexRows() []editIndexRow {
	const mentions = "Alpha paragraph holds the words the edit rewrites.\n\n" +
		"Bravo paragraph cites dispatch://CORE-2 and stands beside it.\n"
	rows := []editIndexRow{
		{
			name:     "a reference in an untouched block whose byte range shifted",
			markdown: mentions,
			ops:      editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds rather more of"),
		},
		{
			name: "untouched typed blocks keep serves and needs pointers",
			setup: func(t *testing.T, f *editIndexFixture) {
				f.document(t, ":::requirement{#goal}\nThe requirement.\n:::\n\n:::plan_task{#base}\nThe prerequisite.\n:::\n")
			},
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n" +
				":::plan_task{#task serves=\"dispatch://CORE-1/artifact/index-1#b-goal\" needs=\"dispatch://CORE-1/artifact/index-1#b-base\"}\nThe untouched task.\n:::\n\n" +
				":::check{#check serves=\"dispatch://CORE-1/artifact/index-1#b-goal\" surface=\"cli\" run=\"check\"}\nThe untouched check.\n:::\n",
			before: editIndexRequireUntouchedPointers,
			ops:    editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds rather more words"),
			after:  editIndexRequireUntouchedPointers,
		},
		{
			name: "untouched nested decisions asks and trailing readings keep typed facts",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n" +
				":::::callout{#holder kind=\"note\" title=\"\"}\n" +
				"::::decision{#d1 uncertainty=\"low\" uncertainty_reason=\"The check passed.\" replaced=\"true\"}\nShip on Friday.\n\n" +
				":::reading{#r1}\nFriday morning.\n:::\n\n" +
				":::reading{#r2}\nUse Friday.\n:::\n::::\n\n" +
				"::::ask{#q1 urgency=\"low\"}\nWhich day?\n\n- Friday\n- Monday\n::::\n:::::\n",
			before: editIndexTieNestedDecision,
			ops:    editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
			after:  editIndexRequireNestedFacts,
			unread: "holder",
		},
		{
			// A changed list item inside a top-level block, beside an untouched paragraph.
			name:     "a list item changed inside its block",
			markdown: "- one item\n- two items\n\nA paragraph citing dispatch://CORE-2 stands beside the list.\n",
			ops:      editIndexReplace("two items", "two changed items"),
		},
		{
			name:     "a paragraph edited beside an untouched list",
			markdown: "A paragraph the edit rewrites.\n\n- one item\n- two items citing dispatch://CORE-2\n",
			ops:      editIndexReplace("the edit rewrites", "the edit has rewritten"),
		},
		{
			name:     "a task item checked",
			markdown: "- [ ] write the plan\n- [ ] review it\n\nA paragraph stands beside the tasks.\n",
			ops:      editIndexReplace("- [ ] write the plan", "- [x] write the plan"),
		},
		{
			// An existing container becomes an ask whose id an untouched paragraph's `#q7`
			// names. Retyping keeps its child's seeded id identical in both index copies.
			name:     "an ask block added that an untouched paragraph names",
			markdown: "Alpha paragraph the ask follows.\n\n:::callout{#q7 kind=\"note\" title=\"\"}\nWhich day?\n:::\n\nA paragraph asking about #q7 stands untouched.\n",
			ops: func(*testing.T, *editIndexFixture, string) []model.EditOp {
				return []model.EditOp{{Op: "retype", Block: "q7", Type: "ask"}}
			},
		},
		{
			// The same ask block removed: the untouched paragraph's link is retracted.
			name:     "an ask block removed that an untouched paragraph names",
			markdown: "Alpha paragraph the ask follows.\n\n:::ask{#q7}\nWhich day?\n\n- Friday\n- Monday\n:::\n\nA paragraph asking about #q7 stands untouched.\n",
			ops: func(*testing.T, *editIndexFixture, string) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: "q7"}}
			},
		},
		{
			// Version 1's paragraph writes `#q-rollout` and CORE-120 while neither names anything,
			// CORE-120 is created between the versions, and the edit makes q-rollout an ask and
			// changes nothing else (retyped from a callout, as the rows above do: a whole insert
			// would mint the ask's children ids of their own in each copy, which the comparison
			// cannot pair). CORE-120 resolves only at the new version, and neither the paragraph's
			// text nor a link the index holds says so: the derived pass reads the paragraph again
			// because it writes a reference at all, and holds the mention the whole pass holds.
			// `#q-rollout` names an ask only once the settlement opens its row, after this version
			// (TestAnUntouchedParagraphHoldsTheAskAndTheIssueItNamesOnceBothExist), so neither pass
			// resolves it here.
			name:     "an untouched paragraph whose mentions resolve only at the new version",
			markdown: "Alpha paragraph stands first.\n\nSee #q-rollout and CORE-120.\n\n:::callout{#q-rollout kind=\"note\" title=\"\"}\nWhich rollout?\n:::\n",
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexCreateIssue(t, f, "CORE-120")
			},
			ops: func(*testing.T, *editIndexFixture, string) []model.EditOp {
				return []model.EditOp{{Op: "retype", Block: "q-rollout", Type: "ask"}}
			},
			after: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexRequireMentions(t, f, artifactID, "See #q-rollout and CORE-120.", "issue CORE-120")
			},
		},
		{
			name:     "a nested block deleted",
			markdown: ":::callout{#note kind=\"note\" title=\"\"}\nThe first paragraph of the callout.\n\nThe second, which the edit deletes.\n:::\n\nA paragraph citing dispatch://CORE-2.\n",
			ops: func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp {
				return []model.EditOp{{Op: "delete", Block: editIndexBlockID(t, f.service, artifactID, "The second, which the edit deletes.")}}
			},
		},
		{
			// Two blocks A and B that mention one target, where the edit removes A's mention: the
			// excerpt names B, as the whole pass's does.
			name:     "one of two mentions of a target removed",
			markdown: "Alpha paragraph cites dispatch://CORE-2 first.\n\nBravo paragraph cites dispatch://CORE-2 too.\n",
			ops:      editIndexReplace("Alpha paragraph cites dispatch://CORE-2 first.", "Alpha paragraph cites nothing now."),
		},
		{
			// The reverse: the edit adds a mention of that target to a block before B, and the
			// excerpt moves to the new block.
			name:     "a mention added to a block before the one holding it",
			markdown: "Alpha paragraph cites nothing yet.\n\nBravo paragraph cites dispatch://CORE-2.\n",
			ops:      editIndexReplace("Alpha paragraph cites nothing yet.", "Alpha paragraph cites dispatch://CORE-2 now."),
		},
		{
			// A browser change to a block's text before the edit, which the index has not seen.
			name:     "a browser commit before the edit",
			markdown: mentions,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children[0].Text = "Bravo paragraph cites dispatch://CORE-2 and the browser rewrote it."
					return tree
				})
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// An indexed id a browser commit changed with no change of text before the edit:
			// the browser names the new id, so both copies name one block.
			name:     "a block whose id a browser commit changed before the edit",
			markdown: mentions,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].SetID("renamed-by-the-browser")
					return tree
				})
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A cold edit, with no room of the document resident.
			name:     "a cold edit",
			markdown: mentions,
			cold:     true,
			ops:      editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A cold edit on a document holding the ids a, A, b and B.
			name: "a cold edit on a document whose ids differ only in case",
			markdown: ":::callout{#a kind=\"note\" title=\"\"}\nThe a callout.\n:::\n\n" +
				":::callout{#A kind=\"note\" title=\"\"}\nThe A callout.\n:::\n\n" +
				":::callout{#b kind=\"note\" title=\"\"}\nThe b callout citing dispatch://CORE-2.\n:::\n\n" +
				":::callout{#B kind=\"note\" title=\"\"}\nThe B callout.\n:::\n",
			cold: true,
			ops:  editIndexReplace("The a callout.", "The a callout, rewritten."),
		},
		{
			// A block moved from one container to another with no block's text changed.
			name: "a block moved between containers",
			markdown: ":::callout{#left kind=\"note\" title=\"\"}\nThe moving paragraph.\n\nThe paragraph the left callout keeps.\n:::\n\n" +
				":::callout{#right kind=\"note\" title=\"\"}\nThe paragraph that stays.\n:::\n",
			ops: func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp {
				return []model.EditOp{{
					Op:    "move",
					Block: editIndexBlockID(t, f.service, artifactID, "The moving paragraph."),
					After: "The paragraph that stays.",
				}}
			},
		},
		{
			// A nested block moved out to the top level, its text unchanged.
			name:     "a nested block moved out to the top level",
			markdown: ":::callout{#note kind=\"note\" title=\"\"}\nThe moving paragraph.\n\nThe paragraph the callout keeps.\n:::\n\nA paragraph at the top level.\n",
			ops: func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp {
				return []model.EditOp{{
					Op:    "move",
					Block: editIndexBlockID(t, f.service, artifactID, "The moving paragraph."),
					After: "end",
				}}
			},
		},
		{
			// A top-level block moved into a container, its text unchanged.
			name:     "a top-level block moved into a container",
			markdown: ":::callout{#note kind=\"note\" title=\"\"}\nThe paragraph that stays.\n:::\n\nThe moving paragraph.\n\nA paragraph stays at the top level.\n",
			ops: func(t *testing.T, f *editIndexFixture, artifactID string) []model.EditOp {
				return []model.EditOp{{
					Op:    "move",
					Block: editIndexBlockID(t, f.service, artifactID, "The moving paragraph."),
					After: "The paragraph that stays.",
				}}
			},
		},
		{
			name:     "a version another process wrote before the edit",
			markdown: mentions,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
					tree.Children[1].Children[0].Text = "Bravo paragraph cites dispatch://CORE-2 after another process wrote it."
					return tree
				})
				if err := joinedWrite(f.service, func(ctx context.Context) error {
					version, err := f.service.SnapshotVersion(ctx, artifactID, editCostBrowser)
					if err != nil {
						return err
					}
					return f.publishIndexVersion(ctx, artifactID, editCostBrowser, version)
				}); err != nil {
					t.Fatalf("write the other process's version of %s: %v", artifactID, err)
				}
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// An index standing behind the previous version: the stand row is put back to the
			// version before the edit's, as a pass that lost its fence leaves it.
			name:     "an index standing behind the previous version",
			markdown: mentions,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				if _, err := f.database.Pool.Exec(context.Background(), `
					update document_block_versions set version = null where artifact_id = $1
				`, artifactID); err != nil {
					t.Fatalf("leave the index of %s owed: %v", artifactID, err)
				}
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A stored row that names no node in an untouched block: the node address is cleared
			// behind the index's back, as a row an older build wrote carries none.
			name:     "a stored row naming no node",
			markdown: mentions,
			before: func(t *testing.T, f *editIndexFixture, artifactID string) {
				if _, err := f.database.Pool.Exec(context.Background(), `
					update document_blocks set node_id = '' where artifact_id = $1 and block_id = 'b-00000002'
				`, artifactID); err != nil {
					t.Fatalf("clear the node of a block of %s: %v", artifactID, err)
				}
			},
			ops: editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A block whose id exceeds text.MaxBlockIDBytes beside a neighbouring edit:
			// the block is neither read nor rendered, and the rows equal the whole pass's.
			name:     "a block whose id is too long for the store's key",
			markdown: "Alpha paragraph holds the words the edit rewrites.\n\n" + editIndexLongIDBlock(),
			ops:      editIndexReplace("Alpha paragraph holds", "Alpha paragraph now holds"),
		},
		{
			// A document whose latest version still owes its block index to a pass after the
			// commit: the version before the edit passes the
			// write's bound, which leaves the document owed, and the edit after it hands its own
			// blocks to the pass that already owes the document's. Once that pass has run, the
			// block index is a whole index of the edited version, which is what both copies
			// hold. Its control is an edit that writes the index of its touched blocks alone and
			// clears the mark: its copy's rows are then its own writes', not the whole pass's,
			// and the comparison fails.
			name:     "an edit of a document whose latest version owes its index",
			markdown: mentions,
			custom:   editIndexOwedIndexEdit,
		},
		{
			// The same document owing its index, with the write's bound admitting it:
			// the edit's own request indexes its version whole, since the stored rows of such a
			// document are a version's no pass has filled the index for. Its copy's rows are
			// its own request's, and they are the whole pass's.
			name:     "an edit of a document owing its index within the write's bound",
			markdown: mentions,
			custom:   editIndexOwedWithinBoundEdit,
		},
	}
	return append(rows, editIndexMoreRows()...)
}

func (f *editIndexFixture) snapshotIndexVersion(ctx context.Context, artifactID string, actor model.Actor) (VersionResult, error) {
	bound := f.service.blockIndexBound
	defer func() { f.service.blockIndexBound = bound }()
	if f.wholeSnapshots {
		// A latest-only reconciliation would erase the first version's index history.
		live := joinedLiveWrite(ctx, artifactID)
		tree := live.tree
		live.tree = nil
		defer func() { live.tree = tree }()
		f.service.blockIndexBound = len(live.offsets)
		tx, _ := txFromContext(ctx)
		if err := oweDocumentIndex(ctx, tx, artifactID, refs.BlockIndexMarkingRule); err != nil {
			return VersionResult{}, err
		}
	}
	result, err := f.service.SnapshotVersion(ctx, artifactID, actor)
	if err != nil {
		return VersionResult{}, err
	}
	if !result.Wrote {
		return VersionResult{}, errors.New("the custom transaction's changed operation wrote no version")
	}
	f.snapshots++
	if err := f.publishIndexVersion(ctx, artifactID, actor, result); err != nil {
		return VersionResult{}, err
	}
	return result, nil
}

func editIndexNestedSourceAsk(t *testing.T, f *editIndexFixture) string {
	t.Helper()
	var id string
	err := f.database.Pool.QueryRow(context.Background(), `
		select id::text from asks where block_id = 'q-index-source'
	`).Scan(&id)
	if err == nil {
		return id
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the nested decision's source ask: %v", err)
	}
	source := f.document(t, ":::callout{#q-index-source kind=\"note\" title=\"\"}\nWhich release day is the source?\n\n- Friday\n- Monday\n:::\n")
	f.indexing(t, source, false, []model.EditOp{{Op: "retype", Block: "q-index-source", Type: "ask"}})
	settleCurrentGeneration(t, f.service, source)
	return blockAskOn(t, f.service, source, "q-index-source").ID
}

func editIndexTieNestedDecision(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	source := editIndexNestedSourceAsk(t, f)
	editIndexBrowserEdit(t, f, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		blockByID(tree, "d1").Attrs.Block[refs.TupleFromAsk] = "dispatch://CORE-1/ask/" + source
		return tree
	})
	bound := f.service.blockIndexBound
	f.service.blockIndexBound = 0
	defer func() { f.service.blockIndexBound = bound }()
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		tx, _ := txFromContext(ctx)
		if err := oweDocumentIndex(ctx, tx, artifactID, refs.BlockIndexMarkingRule); err != nil {
			return err
		}
		version, err := f.service.SnapshotVersion(ctx, artifactID, editCostBrowser)
		if err != nil {
			return err
		}
		if !version.Wrote {
			return errors.New("the nested decision's source tie wrote no version")
		}
		return f.publishIndexVersion(ctx, artifactID, editCostBrowser, version)
	}); err != nil {
		t.Fatalf("version the nested decision's source tie: %v", err)
	}
	f.reconcileIndexes(t, true)
	editIndexRequireNestedFacts(t, f, artifactID)
}

func editIndexRequireNestedFacts(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	ctx := context.Background()
	var source string
	if err := f.database.Pool.QueryRow(ctx, `select id::text from asks where block_id = 'q-index-source'`).Scan(&source); err != nil {
		t.Fatalf("read the nested decision's source ask: %v", err)
	}
	var refKey string
	if err := f.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatal(err)
	}
	var ties []string
	for _, row := range pointerRowsOf(t, f.database, artifactID) {
		if row.Kind == refs.TupleFromAsk {
			ties = append(ties, row.BlockID+" "+row.ToKind+" "+row.ToID)
		}
	}
	if want := []string{"d1 ask " + source}; !slices.Equal(ties, want) {
		t.Errorf("the nested decision's retained from_ask rows = %v, want %v", ties, want)
	}
	current, err := graphstore.CurrentOut(ctx, f.database.Pool, refs.BlockNodeKind, refKey+"#d1", []string{refs.TupleFromAsk})
	if err != nil {
		t.Fatal(err)
	}
	if len(current) != 1 || !current[0].Asserted || current[0].ToKind != graphstore.KindAsk || current[0].ToID != source {
		t.Errorf("the nested decision's retained from_ask tuples = %+v, want its source ask %s", current, source)
	}
	for _, value := range []struct{ kind, want string }{
		{refs.ValueUncertainty, "low"},
		{refs.ValueUncertaintyReason, "The check passed."},
		{refs.ValueReplaced, "true"},
	} {
		got, held, err := graphstore.CurrentValue(ctx, f.database.Pool, refs.BlockNodeKind, refKey+"#d1", value.kind)
		if err != nil {
			t.Fatal(err)
		}
		if !held || got != value.want {
			t.Errorf("the nested decision's %s = %q, held %t, want %q", value.kind, got, held, value.want)
		}
	}
	for _, typed := range []struct{ id, tag string }{{"d1", "decision"}, {"r1", "reading"}, {"r2", "reading"}} {
		node, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, f.database.Pool, refs.BlockNodeKind, refKey+"#"+typed.id)
		if err != nil {
			t.Fatal(err)
		}
		if !held || node.State != graphstore.StateLive || node.Supertag != typed.tag {
			t.Errorf("the nested %s node = %+v, held %t, want live %s", typed.id, node, held, typed.tag)
		}
	}
	var asks int
	if err := f.database.Pool.QueryRow(ctx, `select count(*) from asks where block_artifact_id = $1 and block_id = 'q1'`, artifactID).Scan(&asks); err != nil {
		t.Fatal(err)
	}
	if asks != 0 {
		t.Errorf("the untouched nested q1 has %d ask rows before settlement, want none", asks)
	}
}

func editIndexRequireUntouchedPointers(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	var found []string
	for _, row := range pointerRowsOf(t, f.database, artifactID) {
		if row.Kind != "mentions" {
			found = append(found, row.BlockID+" "+row.Kind+" "+row.ToID)
		}
	}
	slices.Sort(found)
	want := []string{
		"check serves CORE-1/index-1#goal",
		"task needs CORE-1/index-1#base",
		"task serves CORE-1/index-1#goal",
	}
	if !slices.Equal(found, want) {
		t.Fatalf("untouched typed-block pointers = %v, want %v", found, want)
	}
}

// editIndexCreateIssue creates issue key in project CORE, once for every copy of a row.
func editIndexCreateIssue(t *testing.T, f *editIndexFixture, key string) {
	t.Helper()
	number := strings.TrimPrefix(key, "CORE-")
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, 'CORE', $2::int, 'Created between the versions', '{"kind":"user","id":"alice"}', 'W'||$2)
		on conflict (key) do nothing`, key, number); err != nil {
		t.Fatalf("create issue %s: %v", key, err)
	}
}

// editIndexRequireMentions fails unless the block_refs mention rows of the top-level block holding
// phrase name exactly want, each `<to kind>` for an ask (whose id the copy minted) and
// `<to kind> <to id>` otherwise, and unless the document's own edges hold each of those targets.
func editIndexRequireMentions(t *testing.T, f *editIndexFixture, artifactID, phrase string, want ...string) {
	t.Helper()
	block := editIndexBlockID(t, f.service, artifactID, phrase)
	var found []string
	targets := map[string]bool{}
	for _, row := range pointerRowsOf(t, f.database, artifactID) {
		if row.BlockID != block || row.Kind != "mentions" {
			continue
		}
		targets[row.ToKind+" "+row.ToID] = true
		if row.ToKind == "ask" {
			found = append(found, row.ToKind)
		} else {
			found = append(found, row.ToKind+" "+row.ToID)
		}
	}
	slices.Sort(found)
	if !slices.Equal(found, want) {
		t.Errorf("document %s: the mentions of the block holding %q = %v, want %v", artifactID, phrase, found, want)
	}
	rows, err := f.database.Pool.Query(context.Background(),
		`select to_kind || ' ' || to_id from refs where from_kind = 'artifact' and from_id = $1`, artifactID)
	if err != nil {
		t.Fatalf("read the document's edges: %v", err)
	}
	edges, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the document's edges: %v", err)
	}
	t.Logf("document %s: the block holding %q mentions %v; the document's edges are %v", artifactID, phrase, found, edges)
	for target := range targets {
		if !slices.Contains(edges, target) {
			t.Errorf("the document's edges %v hold no %s", edges, target)
		}
	}
}

func TestAnOwedIndexIsPaidInsideTheEditsTransaction(t *testing.T) {
	t.Parallel()
	testOwedIndexEdit(t, false)
}

func TestAnOwedIndexAboveTheWriteBoundIsReconciled(t *testing.T) {
	t.Parallel()
	testOwedIndexEdit(t, true)
}

func testOwedIndexEdit(t *testing.T, deferred bool) {
	t.Helper()
	ctx := context.Background()
	f := newEditIndexFixture(t)
	const markdown = "Alpha paragraph holds the words the edit rewrites.\n\n" +
		"Bravo paragraph cites dispatch://CORE-2 and stands beside it.\n\n" +
		"Charlie paragraph closes the document.\n"
	edited := f.document(t, markdown)
	whole := f.document(t, markdown)
	// Existing re-index debt, not the null-version trigger fired by this edit.
	// An unversioned change in an untouched block makes a touched-only payment
	// observably different from the whole index.
	for _, id := range []string{edited, whole} {
		editIndexBrowserEdit(t, f, id, func(tree *pmdoc.Node) *pmdoc.Node {
			tree.Children[2].Children[0].Text = "Charlie paragraph now closes the document."
			return tree
		})
		if err := oweDocumentIndex(ctx, f.database.Pool, id, refs.BlockIndexMarkingRule); err != nil {
			t.Fatal(err)
		}
	}
	if deferred {
		f.service.blockIndexBound = 1
	}
	_, blocks, err := f.service.TextWithBlocks(ctx, edited)
	if err != nil {
		t.Fatal(err)
	}
	if deferred && len(blocks) <= f.service.blockIndexBound {
		t.Fatal("the deferred fixture does not exceed the write's block bound")
	}
	if _, err := editCostApply(f.service, edited, []model.EditOp{
		{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if work, held := readBlockWork(t, f.service); held {
		count := 0
		for _, row := range work.Whole {
			if row.Cause == "owed index" {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("the edit recorded %d owed-index whole-path entries, want one: %+v", count, work.Whole)
		}
	}
	owedOf := func(artifactID string) bool {
		t.Helper()
		var owed bool
		if err := f.database.Pool.QueryRow(ctx, `
			select version is null or store_owed_at is not null
			from document_block_versions where artifact_id = $1
		`, artifactID).Scan(&owed); err != nil {
			t.Fatal(err)
		}
		return owed
	}
	if owed := owedOf(edited); owed != deferred {
		t.Fatalf("before any settlement or reconciliation: owed = %t, want %t", owed, deferred)
	}
	// Capture the in-transaction answer before any reconciliation can repair it.
	beforePass := editIndexRead(t, f.database, edited)
	// The in-transaction answer is held to the whole index the pass makes of the same edit of the
	// same document; the pass's answer to the index that edit pays in its own request, which the
	// pass never reads, so a fault of the pass cannot make both.
	f.service.blockIndexBound = 0
	if deferred {
		f.service.blockIndexBound = len(blocks)
	}
	if _, err := editCostApply(f.service, whole, []model.EditOp{
		{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
	}, nil); err != nil {
		t.Fatal(err)
	}
	var paid editIndexSnapshot
	if deferred {
		paid = editIndexRead(t, f.database, whole)
		if owedOf(whole) {
			t.Fatal("the edit of the whole index's document left its index owed, so the reconciliation, and not that edit, would index it")
		}
	}
	f.reconcileIndexes(t, true)
	for _, artifactID := range []string{edited, whole} {
		version, _ := editIndexLatestVersion(t, f, artifactID)
		f.requireIndexed(t, artifactID, version)
	}
	if deferred {
		editIndexSnapshotsSame(t, editIndexRead(t, f.database, edited), paid)
	} else if want := editIndexRead(t, f.database, whole); !reflect.DeepEqual(beforePass, want) {
		t.Fatalf("before reconciliation the paid index differs from a whole index:\npaid: %#v\nwhole: %#v", beforePass, want)
	}
}

// A version written past the write's block bound leaves its blocks to the reconciliation
// (indexDeferredVersion), and still states in its own transaction that the decision it removed and
// the reading inside that decision are gone, while the decision and reading it kept stay live. An
// agent edit's own version never defers its blocks (its versionWrite sets no deferBlockIndex), so
// the edit here is versioned by its settlement, whose version write does.
func TestASettledVersionPastTheBoundStatesOnlyItsRemovedDecisionAndReadingGone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newEditIndexFixture(t)
	artifactID := f.document(t, "Alpha paragraph holds the words the edit rewrites.\n\n"+
		"::::decision{#d1 uncertainty=\"low\" uncertainty_reason=\"The check passed.\" replaced=\"true\"}\nShip on Friday.\n\n"+
		":::reading{#r1}\nFriday morning.\n:::\n::::\n\n"+
		"::::decision{#d2 uncertainty=\"low\" uncertainty_reason=\"The review passed.\" replaced=\"false\"}\nShip from Lisbon.\n\n"+
		":::reading{#r2}\nLisbon first.\n:::\n::::\n\n"+
		"Bravo paragraph closes the document.\n")
	var refKey string
	if err := f.database.Pool.QueryRow(ctx, `select ref_key from artifacts where id = $1`, artifactID).Scan(&refKey); err != nil {
		t.Fatalf("read the ref key of %s: %v", artifactID, err)
	}
	_, blocks, err := f.service.TextWithBlocks(ctx, artifactID)
	if err != nil {
		t.Fatalf("read %s: %v", artifactID, err)
	}
	typed := map[string][]string{}
	for _, block := range blocks {
		if block.Type == "decision" || block.Type == "reading" {
			typed[block.Type] = append(typed[block.Type], block.ID)
		}
	}
	if len(typed["decision"]) != 2 || len(typed["reading"]) != 2 {
		t.Fatalf("the document holds decisions %v and readings %v, want two of each", typed["decision"], typed["reading"])
	}
	removed := map[string]string{"decision": typed["decision"][0], "reading": typed["reading"][0]}
	kept := map[string]string{"decision": typed["decision"][1], "reading": typed["reading"][1]}
	for _, ids := range []map[string]string{removed, kept} {
		for _, kind := range []string{"decision", "reading"} {
			if state := nodeState(t, f.database, refKey+"#"+ids[kind]); state != graphstore.StateLive {
				t.Fatalf("before the edit the %s %q stands %q, want %q", kind, ids[kind], state, graphstore.StateLive)
			}
		}
	}
	f.service.blockIndexBound = 0
	if err := joinedWrite(f.service, func(ctx context.Context) error {
		_, err := f.service.ApplyOps(ctx, artifactID, []model.EditOp{{Op: "delete", Block: removed["decision"]}}, editCostActor, nil)
		return err
	}); err != nil {
		t.Fatalf("delete the decision of %s: %v", artifactID, err)
	}
	before, _ := editIndexLatestVersion(t, f, artifactID)
	settleCurrentGeneration(t, f.service, artifactID)
	if after, _ := editIndexLatestVersion(t, f, artifactID); after != before+1 {
		t.Fatalf("the settlement left the latest version at %d, want its own version %d", after, before+1)
	}
	var owed bool
	if err := f.database.Pool.QueryRow(ctx, `
		select version is null or store_owed_at is not null
		from document_block_versions where artifact_id = $1
	`, artifactID).Scan(&owed); err != nil {
		t.Fatal(err)
	}
	if !owed {
		t.Fatal("the settled version left no block index owed: it indexed its blocks rather than leaving them past the bound")
	}
	for _, kind := range []string{"decision", "reading"} {
		if state := nodeState(t, f.database, refKey+"#"+removed[kind]); state != graphstore.StateGone {
			t.Errorf("before any reconciliation the removed %s %q stands %q, want %q", kind, removed[kind], state, graphstore.StateGone)
		}
		if state := nodeState(t, f.database, refKey+"#"+kept[kind]); state != graphstore.StateLive {
			t.Errorf("before any reconciliation the kept %s %q stands %q, want %q", kind, kept[kind], state, graphstore.StateLive)
		}
	}
}

func editIndexOwedIndexEdit(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	if err := oweDocumentIndex(context.Background(), f.database.Pool, artifactID, refs.BlockIndexMarkingRule); err != nil {
		t.Fatalf("leave the index of %s owed: %v", artifactID, err)
	}
	f.indexing(t, artifactID, false, []model.EditOp{
		{Op: "replace", Find: "Bravo paragraph cites", With: "Bravo paragraph now cites"},
	})
	if work, held := readBlockWork(t, f.service); held {
		owed := false
		for _, whole := range work.Whole {
			if whole.Cause == "owed index" {
				owed = true
			}
		}
		if !owed {
			t.Errorf("the edit of %s counted the whole work %+v, want a row with the cause %q", artifactID, work.Whole, "owed index")
		}
	}
	f.reconcileIndexes(t, true)
	version, _ := editIndexLatestVersion(t, f, artifactID)
	f.requireIndexed(t, artifactID, version)
}

func editIndexOwedWithinBoundEdit(t *testing.T, f *editIndexFixture, artifactID string) {
	t.Helper()
	ctx := context.Background()
	if err := oweDocumentIndex(ctx, f.database.Pool, artifactID, refs.BlockIndexMarkingRule); err != nil {
		t.Fatalf("leave the index of %s owed: %v", artifactID, err)
	}
	bound := f.service.blockIndexBound
	f.indexing(t, artifactID, false, []model.EditOp{
		{Op: "replace", Find: "Bravo paragraph cites", With: "Bravo paragraph now cites"},
	})
	if work, held := readBlockWork(t, f.service); held {
		owed := false
		for _, whole := range work.Whole {
			if whole.Cause == "owed index" {
				owed = true
			}
		}
		if !owed {
			t.Errorf("the edit of %s counted the whole work %+v, want a row with the cause %q", artifactID, work.Whole, "owed index")
		}
	}
	if bound > 0 {
		version, _ := editIndexLatestVersion(t, f, artifactID)
		var indexed bool
		if err := f.database.Pool.QueryRow(ctx, `
			select exists (select 1 from document_indexed_versions where artifact_id = $1 and version = $2)
		`, artifactID, version).Scan(&indexed); err != nil {
			t.Fatalf("read the indexed versions of %s: %v", artifactID, err)
		}
		if !indexed {
			t.Errorf("the edit of %s left version %d unindexed, want the request that wrote it to index a document owing its index within the write's bound of %d blocks",
				artifactID, version, bound)
		}
	}
	f.reconcileIndexes(t, true)
	version, _ := editIndexLatestVersion(t, f, artifactID)
	f.requireIndexed(t, artifactID, version)
}

// editIndexLatestVersion is the document's latest version and the time it was written at. It
// stands in this file, which both builds compile, because the rows here read it and the race
// build leaves out the file that measures allocation (index_alloc_test.go's `!race` tag).
func editIndexLatestVersion(t testing.TB, f *editIndexFixture, artifactID string) (int, time.Time) {
	t.Helper()
	var number int
	var at time.Time
	if err := f.database.Pool.QueryRow(context.Background(), `
		select number, created_at from artifact_versions where artifact_id = $1 order by number desc limit 1
	`, artifactID).Scan(&number, &at); err != nil {
		t.Fatalf("read the latest version of %s: %v", artifactID, err)
	}
	return number, at
}

func blockOffsetsOf(blocks []model.ArtifactBlock) []pmdoc.BlockOffset {
	offsets := make([]pmdoc.BlockOffset, len(blocks))
	for index, block := range blocks {
		offsets[index] = pmdoc.BlockOffset{ID: block.ID, Type: block.Type, From: block.From, To: block.To, Attributes: block.Attributes}
	}
	return offsets
}

// editIndexLongIDBlock is a typed block whose id exceeds text.MaxBlockIDBytes.
func editIndexLongIDBlock() string {
	return fmt.Sprintf(":::callout{#%s kind=\"note\" title=\"\"}\nThe long-id callout.\n:::\n", strings.Repeat("l", 3000))
}
