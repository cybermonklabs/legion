package graphstore

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttributeArtifactID is the row a lens on a document, or on a block of one, records: the
// artifacts.id of the row the artifacts table holds at the document's address as the write that
// places the lens there runs - not the row the document's node was written for - a value of the
// lens (migration 20261123174710 declares it on lens, beside verdict), since a row's id is the
// address of no node. A document's address, `<issue key>/<slug>`, is a name a later document
// takes again, and a row's id is never reused, so a lens whose recorded row no longer stands at
// its document's address stands on a document that is no more (refs.StaleSQL). The store's write
// of a lens's part_of states it (queueLensArtifactIDs), whichever writer places the lens, the
// invoke and a move alike, and retracts it where a write moves the lens off a document.
const AttributeArtifactID = "artifact_id"

func placesLens(kind, fromKind string) bool {
	return kind == TuplePartOf && fromKind == KindLens
}

func readInWritePhase(kind, fromKind, toKind, toID string) bool {
	return toKind != KindValue && (pointerRuleOf(kind, fromKind) != nil ||
		placesUnderAuthorOnly(kind, toKind, toID) || placesLens(kind, fromKind))
}

// ErrNoDocumentRow is a write that places a lens on a document, or on a block of one, at whose
// address the artifacts table holds no row as the write runs: the document is gone, a removal took
// its row while the write queued behind it, so the write would record no row and the lens would
// stand on nothing. It is a sentinel so a route can answer it as a write on a gone node, 409
// NODE_GONE; what a write is refused with is a NoDocumentRowError, which wraps it and names the
// lens and the node.
var ErrNoDocumentRow = errors.New("no document row stands where the write places a lens")

// NoDocumentRowError is ErrNoDocumentRow for one lens: its id and the node, as the part_of names it
// by kind and id, the write places it on.
type NoDocumentRowError struct{ Lens, ToKind, ToID string }

func (e *NoDocumentRowError) Error() string {
	return fmt.Sprintf("the lens %s is placed on the %s %s, at whose address no document row stands", e.Lens, AddressKind(e.ToKind, e.ToID), e.ToID)
}

func (e *NoDocumentRowError) Unwrap() error { return ErrNoDocumentRow }

func queueLensArtifactIDs(b *store.WriteBatch, tuples []Tuple) {
	last := map[string]int{}
	for index := range tuples {
		if tuple := &tuples[index]; tuple.Asserted && tuple.ToKind != KindValue && placesLens(tuple.Kind, tuple.FromKind) {
			last[tuple.FromID] = index
		}
	}
	if len(last) == 0 {
		return
	}
	placements := make([]Tuple, 0, len(last))
	for _, lens := range slices.Sorted(maps.Keys(last)) {
		placements = append(placements, tuples[last[lens]])
	}
	b.QueueBuilt("record the artifact_id of each lens the write places", lensArtifactIDsStatement, func() ([]any, error) {
		return tupleParams(placements)
	}).Query(func(rows pgx.Rows) error {
		if !rows.Next() {
			return nil
		}
		refused := &NoDocumentRowError{}
		if err := rows.Scan(&refused.Lens, &refused.ToKind, &refused.ToID); err != nil {
			return err
		}
		return refused
	})
}

var lensArtifactIDsStatement = `
	with placed as (
		select placement.from_id as lens, placement.to_kind, placement.to_id, placement.at, placement.who,
		       ` + causeOf("placement.source_event") + ` as source_event,
		       (placement.to_kind = '` + KindArtifact + `'
		        or placement.to_kind = '` + blockKind + `'
		           and not ` + FindingIDSQL("placement.to_id") + `
		           and split_part(placement.to_id, '/', 1) not in ('` + KindAsk + `', '` + KindComment + `', '` + KindMessage + `')) as on_document
		from unnest(` + tupleArrays(1) + `) as placement (` + tupleWriteColumns + `)
	),
	placements as (
		select placed.lens, placed.to_kind, placed.to_id, placed.at, placed.who, placed.source_event, placed.on_document,
		       held.attributes->>'` + AttributeArtifactID + `' as held_row,
		       case when placed.on_document then
		           (select document.id::text from artifacts document where document.ref_key = split_part(placed.to_id, '#', 1))
		       end as standing_row
		from placed
		join graph_nodes held on held.kind = '` + KindLens + `' and held.id = placed.lens
	),
	changed as (
		select * from placements
		where placements.standing_row is distinct from placements.held_row
		  and not (placements.on_document and placements.standing_row is null)
	),
	moved as (
		update graph_nodes held
		set attributes = case when changed.standing_row is null then held.attributes - '` + AttributeArtifactID + `'
			else held.attributes || jsonb_build_object('` + AttributeArtifactID + `', changed.standing_row) end
		from changed
		where held.kind = '` + KindLens + `' and held.id = changed.lens
	),
	appended as (
		insert into graph_tuples (` + tupleWriteColumns + `)
		select '` + KindLens + `', changed.lens, '` + AttributeArtifactID + `', '` + KindValue + `',
		       coalesce(changed.standing_row, changed.held_row), changed.at, changed.who, changed.source_event,
		       null, changed.standing_row is not null
		from changed
		order by changed.lens
		on conflict do nothing
	)
	select placements.lens, placements.to_kind, placements.to_id from placements
	where placements.on_document and placements.standing_row is null
	order by placements.lens`
