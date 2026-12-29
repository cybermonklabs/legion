package docs

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

const wholeCauseNoVersionState = "no version state"
const totalsWholeSite = "measureTotals"
const wholeCauseOtherRenderer = "other renderer"

type versionState struct {
	stateVector []byte
	deleteSet   []byte
	transformed []int
}

func versionStateOf(doc *crdt.Doc) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(doc.StateVector()), deleteSet: crdt.EncodeIDSet(crdt.DeleteSetFromDoc(doc))}
}

func versionStateIn(txn *crdt.Transaction) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(txn.StateVector()), deleteSet: crdt.EncodeIDSet(txn.DeleteSet())}
}

func versionStateInView(view *crdt.ApplyView) *versionState {
	return &versionState{stateVector: crdt.EncodeStateVector(view.StateVector()), deleteSet: crdt.EncodeIDSet(view.DeleteSet())}
}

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

func (state *versionState) withOrdinals(transformed []int) *versionState {
	if state == nil {
		return nil
	}
	next := *state
	next.transformed = transformed
	return &next
}

type versionStateRow struct {
	state             *versionState
	sum, schemaDigest string
	ends, spreads     []byte
	flags             int16
}

func versionStateRowOf(markdown string, layout *pmdoc.Layout, state *versionState) *versionStateRow {
	if state == nil {
		return nil
	}
	blocks, held := layout.VersionBlocks(markdown)
	if !held || layout.Schema().Digest() == "" {
		return nil
	}
	ends, spreads, flags := blocks.Encode()
	return &versionStateRow{state: state, sum: markdownSum(markdown), schemaDigest: layout.Schema().Digest(), ends: ends, spreads: spreads, flags: flags}
}

const versionStateInsert = `
	insert into document_version_states (artifact_id,version,renderer_version,markdown_sha256,schema_digest,state_vector,delete_set,block_ends,spread_blocks,transformed_blocks,render_flags)
	values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)` + versionStateUpsert

const versionStateInsertAfterTotals = `
	insert into document_version_states (artifact_id,version,renderer_version,markdown_sha256,schema_digest,state_vector,delete_set,block_ends,spread_blocks,transformed_blocks,render_flags)
	values ($1,$6,$5,$8,$9,$10,$11,$12,$13,$14,$15)` + versionStateUpsert

const versionStateUpsert = `
	on conflict (artifact_id) do update set
	version=excluded.version,renderer_version=excluded.renderer_version,markdown_sha256=excluded.markdown_sha256,schema_digest=excluded.schema_digest,
	state_vector=excluded.state_vector,delete_set=excluded.delete_set,block_ends=excluded.block_ends,spread_blocks=excluded.spread_blocks,
	transformed_blocks=excluded.transformed_blocks,render_flags=excluded.render_flags,written_at=excluded.written_at
	where document_version_states.version < excluded.version`

func (row *versionStateRow) appendArgs(args []any, id string, number int) []any {
	return row.appendArgsAfterTotals(append(args, id, number, pmdoc.RendererVersion))
}

func (row *versionStateRow) appendArgsAfterTotals(args []any) []any {
	return append(args, row.sum, row.schemaDigest, row.state.stateVector, row.state.deleteSet, row.ends, row.spreads, pmdoc.EncodeOrdinals(row.state.transformed), row.flags)
}

type latestVersionState struct {
	number       int
	state        *storedVersionState
	totals       *pmdoc.DocumentTotals
	schemaDigest string
}

type storedVersionState struct {
	rendererVersion            int
	schemaDigest               string
	stateVector, deleteSet     []byte
	ends, spreads, transformed []byte
	flags                      int16
}

type loadTotals struct {
	own                                    *pmdoc.DocumentTotals
	latest                                 latestVersionState
	held, indexed, mismatched, ownMismatch bool
}

func readLoadTotals(ctx context.Context, q store.Queryer, id, markdown string, schema pmdoc.Schema) (loadTotals, error) {
	var own, totals []byte
	var number, renderer *int
	var flags *int16
	var digest *string
	var state storedVersionState
	var indexed, mismatched, ownMismatch bool
	err := q.QueryRow(ctx, `
		with own as materialized (
			select totals from document_version_totals where artifact_id=$1 and markdown_sha256=$4 and schema_version=$2 and renderer_version=$3 and schema_digest=$5 and totals->>'stored_version'='1'
		), latest as materialized (
			select v.artifact_id,v.number,`+versions.TextSHA256Of("v")+` as markdown_sha256
			from artifact_versions v where v.artifact_id=$1 and `+versions.IsDocument("v")+` and not exists(select from own) order by v.number desc limit 1
		)
		select own.totals,v.number,s.renderer_version,s.schema_digest,s.state_vector,s.delete_set,s.block_ends,s.spread_blocks,s.transformed_blocks,s.render_flags,t.totals,
		case when own.totals is null then exists(select from document_block_versions b where b.artifact_id=$1 and b.version is not null) else false end,
		case when own.totals is null then exists(select from document_version_totals other where other.artifact_id=$1 and other.markdown_sha256=v.markdown_sha256 and other.renderer_version=$3 and (other.schema_digest<>$5 or other.totals->>'stored_version' is distinct from '1')) else false end,
		case when own.totals is null then exists(select from document_version_totals other where other.artifact_id=$1 and other.markdown_sha256=$4 and other.renderer_version=$3 and (other.schema_digest<>$5 or other.totals->>'stored_version' is distinct from '1')) else false end
		from (select) one left join own on true left join latest v on true
		left join document_version_states s on s.artifact_id=v.artifact_id and s.version=v.number and s.markdown_sha256=v.markdown_sha256
		left join document_version_totals t on t.artifact_id=v.artifact_id and t.markdown_sha256=v.markdown_sha256 and t.schema_version=$2 and t.renderer_version=$3 and t.schema_digest=$5 and t.totals->>'stored_version'='1'`,
		id, schema.Version(), pmdoc.RendererVersion, markdownSum(markdown), schema.Digest()).Scan(&own, &number, &renderer, &digest, &state.stateVector, &state.deleteSet, &state.ends, &state.spreads, &state.transformed, &flags, &totals, &indexed, &mismatched, &ownMismatch)
	if err != nil {
		return loadTotals{}, fmt.Errorf("read document %s's totals and latest state: %w", id, err)
	}
	read := loadTotals{indexed: indexed, mismatched: mismatched, ownMismatch: ownMismatch}
	if own != nil {
		var decoded pmdoc.DocumentTotals
		if err := json.Unmarshal(own, &decoded); err != nil {
			return loadTotals{}, fmt.Errorf("decode document %s's totals: %w", id, err)
		}
		if !decoded.Valid() {
			return loadTotals{}, fmt.Errorf("document %s has invalid complete totals", id)
		}
		read.own = &decoded
		return read, nil
	}
	if number == nil {
		return read, nil
	}
	read.held, read.latest.number = true, *number
	if renderer != nil && flags != nil && digest != nil {
		state.rendererVersion, state.flags, state.schemaDigest = *renderer, *flags, *digest
		read.latest.state = &state
	}
	if totals != nil {
		var decoded pmdoc.DocumentTotals
		if err := json.Unmarshal(totals, &decoded); err != nil {
			return loadTotals{}, fmt.Errorf("decode document %s's latest totals: %w", id, err)
		}
		if !decoded.Valid() {
			return loadTotals{}, fmt.Errorf("document %s has invalid complete latest totals", id)
		}
		read.latest.totals, read.latest.schemaDigest = &decoded, schema.Digest()
	}
	return read, nil
}

func totalsAheadOf(ctx context.Context, q store.Queryer, id string, doc *crdt.Doc, tree *pmdoc.Node, rendering *layoutRendering, latest latestVersionState) (*layoutRendering, error) {
	declined := func(cause string) (*layoutRendering, error) {
		next := *rendering
		next.totalsCause, next.indexHeld = cause, true
		return &next, nil
	}
	switch {
	case latest.totals == nil || latest.schemaDigest != rendering.schema.Digest():
		return rendering, nil
	case latest.state == nil || latest.state.schemaDigest != rendering.schema.Digest():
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
	read, err := versions.TextCuts(ctx, q, id, latest.number, cuts)
	if err != nil {
		return rendering, fmt.Errorf("read document %s's changed version blocks: %w", id, err)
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
	}, change.blocks, *latest.totals, change.runs, func(ordinal int) (string, bool) { own, found := old[ordinal]; return own, found })
	if cause != "" {
		return declined(cause)
	}
	next := *rendering
	next.layout = layout
	return &next, nil
}

type versionChange struct {
	runs                      []pmdoc.BlockRun
	removed                   []int
	blocks                    pmdoc.VersionBlocks
	versionBlocks, loadBlocks int
}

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
	if err != nil || len(transformed) > 0 && transformed[len(transformed)-1] >= blocks.Blocks() {
		return versionChange{}, false
	}
	for client, clock := range stateVector {
		if doc.StateVector().Clock(client) < clock {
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
			if changed.HasID(run.id) || next < len(transformed) && transformed[next] == change.versionBlocks {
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

type childRun struct {
	id      crdt.ID
	length  uint64
	deleted bool
}

func eachChildRun(fragment *crdt.YXmlFragment, visit func(childRun) bool) {
	fragment.EachChildItem(func(id crdt.ID, length uint64, deleted bool) bool {
		return visit(childRun{id: id, length: length, deleted: deleted})
	})
}

func changedChildren(fragment *crdt.YXmlFragment, ids *crdt.IDSet) *crdt.IDSet {
	children, _ := fragment.ChildrenHolding(ids)
	return children
}

type versionLiveness struct {
	stateVector crdt.StateVector
	deleteSet   *crdt.IDSet
	ranges      map[crdt.ClientID][]crdt.IDRange
}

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
