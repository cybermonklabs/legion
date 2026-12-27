package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

// What a document's latest version records of the Yjs state its text was rendered from
// (document_version_states, one row for each document), and the totals a room loaded ahead of that
// version takes from it. A room loaded from stored state that holds changes no version holds - a
// person's browser edits stored and never settled, then the room unloaded and loaded again -
// renders a markdown no version stored the totals of. The latest version's row names its state
// vector and delete set:
// the items inserted since the vector and the deletes outside the set name the top-level blocks
// changed since (crdt.YXmlFragment.ChildrenHolding), one walk of the fragment's children places
// each in the version and in the load (crdt.YXmlFragment.EachChildItem), and the version's
// totals less the records of the version blocks the change replaced, measured from the bytes the
// version stored for each (versions.TextCuts), plus the records of the load's blocks in their place
// are the load's totals (pmdoc.Layout.WithTotalsSince). No other block is read, rendered or
// measured, so the agent edit after the load stays in proportion to its change.
//
// The row's other half is what the version's render recorded of its blocks (pmdoc.VersionBlocks)
// and the ordinals of the blocks whose stored text a writer's transform made other than the
// rendering of the state, which the load counts as changed. A latest version the document's row
// does not record - one written before the table existed - leaves a load ahead of it no totals:
// the agent edit that follows measures every block, counted with the cause "no version state",
// until a version with a row is written.

// wholeCauseNoVersionState marks the measure of every block an agent edit makes where its room
// loaded ahead of a latest version that records no state (document_version_states), or a state that
// does not describe the load: one its state does not dominate, or whose blocks the load's walk does
// not count.
const wholeCauseNoVersionState = "no version state"

// totalsWholeSite is the site the agent edit counts its measure of every block at, where the room
// it reads holds no totals for a cause other than an owed block index (layoutRendering.indexHeld).
const totalsWholeSite = "measureTotals"

// versionState is what a version write records of the Yjs state the version's text was rendered
// from: its state vector (crdt.EncodeStateVector) and delete set (crdt.EncodeIDSet), and the
// ordinals of the top-level blocks whose stored text the writer made other than the rendering of
// that state's block (storableVersionTree's strip), ascending.
type versionState struct {
	stateVector []byte
	deleteSet   []byte
	transformed []int
}

// versionStateOf is the versionState of doc, a document no one else writes - one a version write
// decoded or built for itself - read outside any transaction of it.
func versionStateOf(doc *crdt.Doc) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(doc.StateVector()), deleteSet: crdt.EncodeIDSet(crdt.DeleteSetFromDoc(doc))}
}

// versionStateIn is the versionState of the state txn has left, read under the lock it holds.
func versionStateIn(txn *crdt.Transaction) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(txn.StateVector()), deleteSet: crdt.EncodeIDSet(txn.DeleteSet())}
}

// versionStateInView is the versionState of the document view reads, read under the lock its
// Apply holds.
func versionStateInView(view *crdt.ApplyView) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(view.StateVector()), deleteSet: crdt.EncodeIDSet(view.DeleteSet())}
}

// withTransformed is state with the ordinals of the top-level blocks of before, the tree the state
// holds, that stored, the tree the version renders, holds as other nodes: a transform takes a fresh
// node for each block it changes and keeps every other (storableVersionTree). A transform that
// left another number of blocks leaves no state to record, since no ordinal of the stored text
// names a block of the state's.
func (state *versionState) withTransformed(before, stored *pmdoc.Node) *versionState {
	if state == nil || before == stored {
		return state
	}
	if before == nil || stored == nil || len(before.Children) != len(stored.Children) {
		return nil
	}
	var transformed []int
	for index, block := range stored.Children {
		if block != before.Children[index] {
			transformed = append(transformed, index)
		}
	}
	return state.withOrdinals(transformed)
}

// withOrdinals is state with transformed, ascending, as the ordinals of the blocks the writer
// transformed.
func (state *versionState) withOrdinals(transformed []int) *versionState {
	if state == nil {
		return nil
	}
	out := *state
	out.transformed = transformed
	return &out
}

// writeVersionState is the versionState of the state write's transaction stands at: read inside a
// speculation on the document its operations run on, with its updates as priors and no change of
// its own, as readWriteState reads its tree, so it is that state and no later commit of the room.
func (s *Service) writeVersionState(ctx context.Context, write *liveWrite) (*versionState, error) {
	doc, err := s.operationDocument(ctx, write)
	if err != nil {
		return nil, err
	}
	var state *versionState
	if _, _, _, err := s.speculateWrite(ctx, write, doc, func(txn *crdt.Transaction) error {
		state = versionStateIn(txn)
		return nil
	}); err != nil {
		return nil, err
	}
	return state, nil
}

// storeVersionState stores, with version number of artifactID, the state row of its text markdown
// (versionStateRowOf), where it has one, as the document's one row (versionStateUpsert).
func storeVersionState(ctx context.Context, tx pgx.Tx, artifactID string, number int, markdown string, layout *pmdoc.Layout, state *versionState) error {
	return storeVersionRows(ctx, tx, artifactID, number, nil, versionStateRowOf(markdown, layout, state))
}

// versionStateRow is the document_version_states row a version's write stores as its document's
// one row: the versionState its write took of the state its text was rendered from, and what the
// layout of that rendering recorded of its blocks (pmdoc.VersionBlocks.Encode).
type versionStateRow struct {
	state         *versionState
	ends, spreads []byte
	flags         int16
}

// versionStateRowOf is the state row of a version whose text, markdown, was rendered from the
// state the write took (state), layout being the layout of that rendering. A write that took no
// state, or holds no layout of markdown, has no row (nil): a load ahead of the version then finds
// none.
func versionStateRowOf(markdown string, layout *pmdoc.Layout, state *versionState) *versionStateRow {
	if state == nil {
		return nil
	}
	blocks, held := layout.VersionBlocks(markdown)
	if !held {
		return nil
	}
	ends, spreads, flags := blocks.Encode()
	return &versionStateRow{state: state, ends: ends, spreads: spreads, flags: flags}
}

// versionStateInsert stores a versionStateRow as its document's one row (versionStateUpsert), its
// parameters as versionStateRow.appendArgs orders them.
const versionStateInsert = `
		insert into document_version_states (artifact_id, version, renderer_version, state_vector, delete_set, block_ends, spread_blocks, transformed_blocks, render_flags)
		values ($1, $2, $3, $4, $5, $6, $7, $8, $9)` + versionStateUpsert

// versionStateInsertAfterTotals is versionStateInsert as versionRowsInsert sends it after the
// totals' insert, whose parameters come first (versionTotalsRow.appendArgs): the document, the
// version and the renderer version are that insert's $1, $6 and $5, and the row's own parameters
// follow as versionStateRow.appendArgsAfterTotals orders them.
const versionStateInsertAfterTotals = `
		insert into document_version_states (artifact_id, version, renderer_version, state_vector, delete_set, block_ends, spread_blocks, transformed_blocks, render_flags)
		values ($1, $6, $5, $8, $9, $10, $11, $12, $13)` + versionStateUpsert

// versionStateUpsert ends each insert of a versionStateRow: the row its document holds already
// takes the inserted version's where it records an earlier version, and is left as it is where it
// records that version or a later one, so an earlier version's write never replaces a later
// version's state.
const versionStateUpsert = `
		on conflict (artifact_id) do update
		   set version = excluded.version, renderer_version = excluded.renderer_version, state_vector = excluded.state_vector,
		       delete_set = excluded.delete_set, block_ends = excluded.block_ends, spread_blocks = excluded.spread_blocks,
		       transformed_blocks = excluded.transformed_blocks, render_flags = excluded.render_flags, written_at = excluded.written_at
		 where document_version_states.version < excluded.version`

// appendArgs appends to args the parameters of versionStateInsert for row, stored with version
// number of artifactID.
func (row *versionStateRow) appendArgs(args []any, artifactID string, number int) []any {
	return row.appendArgsAfterTotals(append(args, artifactID, number, pmdoc.RendererVersion))
}

// appendArgsAfterTotals appends to args the parameters of versionStateInsertAfterTotals that
// follow the totals'.
func (row *versionStateRow) appendArgsAfterTotals(args []any) []any {
	return append(args, row.state.stateVector, row.state.deleteSet, row.ends, row.spreads, pmdoc.EncodeOrdinals(row.state.transformed), row.flags)
}

// latestVersionState is document artifactID's latest version as a load ahead of it reads it: its
// number, the row its write stored of its state (nil where it stored none), and the totals this
// build stored of its text (nil where none).
type latestVersionState struct {
	number int
	state  *storedVersionState
	totals *pmdoc.DocumentTotals
	schema pmdoc.SchemaContext
}

// storedVersionState is a document_version_states row.
type storedVersionState struct {
	rendererVersion int
	stateVector     []byte
	deleteSet       []byte
	ends, spreads   []byte
	transformed     []byte
	flags           int16
}

// loadTotals is what a load reads of the totals of its rendering (readLoadTotals): the totals a
// version of this build stored of that very rendering, nil where none did; and, where none did, the
// document's latest version as a load ahead of it reads it, held false where it has no version.
type loadTotals struct {
	own         *pmdoc.DocumentTotals
	latest      latestVersionState
	held        bool
	indexed     bool
	mismatched  bool
	ownMismatch bool
}

// readLoadTotals reads, in one statement, what a load of artifactID whose rendering is markdown
// takes its totals from (loadTotals): the totals stored of that rendering, as readStoredTotals
// reads them, and only where there are none the latest version, its state row and the totals
// stored of its text, since a load whose rendering's totals are stored reads nothing of a version.
func readLoadTotals(ctx context.Context, q store.Queryer, artifactID, markdown string, schema pmdoc.SchemaContext) (loadTotals, error) {
	var own, totals []byte
	var number, renderer *int
	var flags *int16
	var state storedVersionState
	identity := schema.Identity()
	var indexed, mismatched, ownMismatch bool
	// own's NOT EXISTS is a one-time filter of the latest version's read, so where the rendering's
	// totals are stored no version is read and no text is summed.
	err := q.QueryRow(ctx, `
		with own as materialized (
		        select totals from document_version_totals
		         where artifact_id = $1 and markdown_sha256 = $4 and schema_version = $2 and renderer_version = $3 and schema_context = $5
		), latest as materialized (
		        select v.artifact_id, v.number, `+versions.TextSHA256Of("v")+` as markdown_sha256
		          from artifact_versions v
		         where v.artifact_id = $1 and not exists (select from own)
		         order by v.number desc
		         limit 1
		)
		select own.totals, v.number, s.renderer_version, s.state_vector, s.delete_set,
		       s.block_ends, s.spread_blocks, s.transformed_blocks, s.render_flags, t.totals,
		       case when own.totals is null then exists (
		           select from document_block_versions b where b.artifact_id = $1 and b.version is not null
		       ) else false end,
		       case when own.totals is null then exists (
		           select from document_version_totals other
		            where other.artifact_id = $1 and other.markdown_sha256 = v.markdown_sha256
		              and other.renderer_version = $3 and (other.schema_version <> $2 or other.schema_context <> $5)
		       ) else false end,
		       case when own.totals is null then exists (
		           select from document_version_totals other
		            where other.artifact_id = $1 and other.markdown_sha256 = $4
		              and other.renderer_version = $3 and (other.schema_version <> $2 or other.schema_context <> $5)
		       ) else false end
		  from (select) one
		  left join own on true
		  left join latest v on true
		  left join document_version_states s on s.artifact_id = v.artifact_id and s.version = v.number
		  left join document_version_totals t on t.artifact_id = v.artifact_id and t.markdown_sha256 = v.markdown_sha256
		   and t.schema_version = $2 and t.renderer_version = $3 and t.schema_context = $5`,
		artifactID, schema.Version(), pmdoc.RendererVersion, markdownSum(markdown), identity[:]).Scan(&own, &number, &renderer,
		&state.stateVector, &state.deleteSet, &state.ends, &state.spreads, &state.transformed, &flags, &totals, &indexed, &mismatched, &ownMismatch)
	if err != nil {
		return loadTotals{}, fmt.Errorf("read the stored totals of document %s's rendering and its latest version: %w", artifactID, versions.WrapReadError(err))
	}
	read := loadTotals{indexed: indexed, mismatched: mismatched, ownMismatch: ownMismatch}
	if own != nil {
		var decoded pmdoc.DocumentTotals
		if err := json.Unmarshal(own, &decoded); err != nil {
			return loadTotals{}, fmt.Errorf("decode the stored totals of document %s's rendering: %w", artifactID, err)
		}
		read.own = &decoded
		return read, nil
	}
	if number == nil {
		return read, nil
	}
	read.held, read.latest.number = true, *number
	if renderer != nil && flags != nil {
		state.rendererVersion, state.flags = *renderer, *flags
		read.latest.state = &state
	}
	if totals != nil {
		var decoded pmdoc.DocumentTotals
		if err := json.Unmarshal(totals, &decoded); err != nil {
			return loadTotals{}, fmt.Errorf("decode the stored totals of document %s's latest version: %w", artifactID, err)
		}
		read.latest.totals = &decoded
		read.latest.schema = schema
	}
	return read, nil
}

// totalsAheadOf is rendering, a load's rendering of doc, whose tree is tree, holding the totals of
// its blocks taken from those of latest, the document's latest version, by the delta of the blocks
// changed since that version (pmdoc.Layout.WithTotalsSince), where no version stored the totals of
// rendering itself (readLoadTotals). A latest version whose own totals are not stored leaves
// rendering as it is: its block index is owed, and the agent edit that measures every block counts
// that measure as the owed index (measureOwedIndexTotals). Where the totals cannot be taken it
// answers rendering holding the cause that edit counts its measure with: wholeCauseNoVersionState
// where the version recorded no state or one that does not describe doc, wholeCauseOtherRenderer
// where another renderer wrote the row, and the cause a room's splice declines for where the delta
// is not exact.
//
// doc is read with no lock of its own taken (crdt.YXmlFragment.ChildrenHolding, EachChildItem):
// the caller holds it where nothing else writes it, a room's document before its load publishes
// it or a cold write's private document.
func totalsAheadOf(ctx context.Context, q store.Queryer, artifactID string, doc *crdt.Doc, tree *pmdoc.Node, rendering *layoutRendering, latest latestVersionState) (*layoutRendering, error) {
	declined := func(cause string) (*layoutRendering, error) {
		out := *rendering
		out.totalsCause, out.indexHeld = cause, true
		return &out, nil
	}
	switch {
	case latest.totals == nil || !latest.schema.EqualEffective(rendering.schema):
		return rendering, nil
	case latest.state == nil:
		return declined(wholeCauseNoVersionState)
	case latest.state.rendererVersion != pmdoc.RendererVersion:
		return declined(wholeCauseOtherRenderer)
	}
	change, ok := changeSinceVersion(doc, latest.state)
	if !ok || change.versionBlocks != change.blocks.Blocks() || change.loadBlocks != len(tree.Children) {
		return declined(wholeCauseNoVersionState)
	}
	cuts := make([]versions.Cut, len(change.removed))
	for at, ordinal := range change.removed {
		from, length := change.blocks.Cut(ordinal)
		cuts[at] = versions.Cut{From: from, Length: length}
	}
	read, err := versions.TextCuts(ctx, q, artifactID, latest.number, cuts)
	if err != nil {
		return rendering, fmt.Errorf("read the changed blocks of document %s's version %d: %w", artifactID, latest.number, err)
	}
	if len(read) != len(cuts) {
		return declined(wholeCauseNoVersionState)
	}
	old := make(map[int]string, len(read))
	for at, ordinal := range change.removed {
		old[ordinal] = string(read[at])
	}
	layout, cause := rendering.layout.WithTotalsSince(rendering.markdown, func(index int) (*pmdoc.Node, error) {
		if index < 0 || index >= len(tree.Children) {
			return nil, pmdoc.ErrSchema
		}
		return tree.Children[index], nil
	}, change.blocks, *latest.totals, change.runs, func(ordinal int) (string, bool) {
		own, found := old[ordinal]
		return own, found
	})
	if cause != "" {
		return declined(cause)
	}
	next := *rendering
	next.layout = layout
	return &next, nil
}

// versionChange is the change from a version's state to a document's: the runs from the version's
// top-level blocks to the document's (pmdoc.BlockRun), the ordinals of the version blocks the runs
// change or delete, ascending, the version's blocks as its row recorded them, and how many blocks
// the walk found live in the version and in the document.
type versionChange struct {
	runs                      []pmdoc.BlockRun
	removed                   []int
	blocks                    pmdoc.VersionBlocks
	versionBlocks, loadBlocks int
}

// changeSinceVersion is the change from the state row records to doc's, and false where the row
// does not decode or doc's state does not hold the version's. A top-level block changed since the
// version is one that holds an item inserted since the version's state vector or deleted since its
// delete set; IDs that lead to no block of the fragment - an item of another root, or one collected
// with a parent deleted at or before the version - change no block's rendering and are left out. A
// block of the version whose stored text its writer transformed is changed too.
func changeSinceVersion(doc *crdt.Doc, row *storedVersionState) (versionChange, bool) {
	stateVector, err := crdt.DecodeStateVectorV1(row.stateVector)
	if err != nil {
		return versionChange{}, false
	}
	deleteSet, err := crdt.DecodeIDSet(row.deleteSet)
	if err != nil {
		return versionChange{}, false
	}
	blocks, err := pmdoc.DecodeVersionBlocks(row.ends, row.spreads, row.flags)
	if err != nil {
		return versionChange{}, false
	}
	transformed, err := pmdoc.DecodeOrdinals(row.transformed)
	if err != nil {
		return versionChange{}, false
	}
	now := doc.StateVector()
	for client, clock := range stateVector {
		if now.Clock(client) < clock {
			return versionChange{}, false
		}
	}
	since, err := crdt.ContentIDsFromUpdateV1(crdt.EncodeStateAsUpdateV1(doc, stateVector))
	if err != nil {
		return versionChange{}, false
	}
	fragment := doc.GetXmlFragment(fragmentName)
	changed := changedChildren(fragment, crdt.MergeIDSets(since.Inserts, crdt.ExcludeIDSet(crdt.DeleteSetFromDoc(doc), deleteSet)))
	change := versionChange{blocks: blocks}
	live := versionLiveness{stateVector: stateVector, deleteSet: deleteSet, ranges: map[crdt.ClientID][]crdt.IDRange{}}
	next, ok := 0, true
	eachChildRun(fragment, func(run childRun) bool {
		before := live.count(run)
		if change.versionBlocks+int(before) > blocks.Blocks() {
			ok = false
			return false
		}
		if run.deleted {
			// Each child of a deleted run that was live in the version is a version block the
			// change deleted.
			for range before {
				change.removed = append(change.removed, change.versionBlocks)
				change.versionBlocks++
				change.runs = pmdoc.AppendBlockRun(change.runs, pmdoc.BlockDeleted, 1)
			}
			return true
		}
		if run.length != 1 {
			ok = false
			return false
		}
		edit := pmdoc.BlockInserted
		if before == 1 {
			edit = pmdoc.BlockKept
			for next < len(transformed) && transformed[next] < change.versionBlocks {
				next++
			}
			if changed.HasID(run.id) || (next < len(transformed) && transformed[next] == change.versionBlocks) {
				edit = pmdoc.BlockChanged
				change.removed = append(change.removed, change.versionBlocks)
			}
			change.versionBlocks++
		}
		change.loadBlocks++
		change.runs = pmdoc.AppendBlockRun(change.runs, edit, 1)
		return true
	})
	return change, ok
}

// childRun is one item of a fragment's child list: the ID of its first clock, the clocks it spans,
// one child each, and whether it is deleted. A live child is one clock; a deleted run can be any
// number, merged into one item by collection or by a peer's encoding.
type childRun struct {
	id      crdt.ID
	length  uint64
	deleted bool
}

// eachChildRun calls fn for each item of fragment's child list in order, deleted ones included
// (crdt.YXmlFragment.EachChildItem), until fn returns false: the one place the walk reads ygo's
// child items, one call for each item whatever the clocks it spans.
func eachChildRun(fragment *crdt.YXmlFragment, fn func(childRun) bool) {
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		return fn(childRun{id: id, length: length, deleted: deleted})
	})
}

// changedChildren is the clocks of fragment's children that hold an item ids covers
// (crdt.YXmlFragment.ChildrenHolding); IDs that lead to no child are left out.
func changedChildren(fragment *crdt.YXmlFragment, ids *crdt.IDSet) *crdt.IDSet {
	children, _ := fragment.ChildrenHolding(ids)
	return children
}

// versionLiveness answers how many clocks of a run were live in a version: below its state
// vector's clock and outside its delete set, by range arithmetic over the delete set's ranges of
// the run's client, read once for each client.
type versionLiveness struct {
	stateVector crdt.StateVector
	deleteSet   *crdt.IDSet
	ranges      map[crdt.ClientID][]crdt.IDRange
}

// count is |run's clocks ∩ [0, the version's clock of its client) \ the version's delete set|.
func (v versionLiveness) count(run childRun) uint64 {
	start := run.id.Clock
	end := min(start+run.length, v.stateVector.Clock(run.id.Client))
	if end <= start {
		return 0
	}
	ranges, read := v.ranges[run.id.Client]
	if !read {
		ranges = v.deleteSet.Ranges(run.id.Client)
		v.ranges[run.id.Client] = ranges
	}
	live := end - start
	at := sort.Search(len(ranges), func(i int) bool { return ranges[i].Clock+ranges[i].Len > start })
	for ; at < len(ranges) && ranges[at].Clock < end; at++ {
		live -= min(ranges[at].Clock+ranges[at].Len, end) - max(ranges[at].Clock, start)
	}
	return live
}
