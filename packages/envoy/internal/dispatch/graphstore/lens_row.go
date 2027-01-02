package graphstore

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const AttributeArtifactID = "artifact_id"

func placesLens(kind, fromKind string) bool {
	return kind == TuplePartOf && fromKind == KindLens
}

func readInWritePhase(kind, fromKind, toKind, toID string) bool {
	return toKind != KindValue && (pointerRuleOf(kind, fromKind) != nil ||
		placesUnderAuthorOnly(kind, toKind, toID) || placesLens(kind, fromKind))
}

var ErrNoDocumentRow = errors.New("no document row stands where the write places a lens")

type NoDocumentRowError struct{ Lens, ToKind, ToID string }

func (e *NoDocumentRowError) Error() string {
	return fmt.Sprintf("the lens %s is placed on the %s %s, at whose address no document row stands", e.Lens, AddressKind(e.ToKind, e.ToID), e.ToID)
}

func (e *NoDocumentRowError) Unwrap() error { return ErrNoDocumentRow }

func queueLensArtifactIDs(b *store.WriteBatch, tuples []Tuple) {
	last := map[string]int{}
	for index := range tuples {
		if tuple := &tuples[index]; tuple.Asserted && tuple.ToKind != KindValue && placesLens(tuple.Name(), tuple.FromKind) {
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
		           (select document.id::text from artifacts document where document.ref_key = ` + store.SearchValue(`split_part(placed.to_id, '#', 1)`) + `)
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
		select ` + storedTupleColumns + ` from ` + storedTuples(`select '`+KindLens+`' as from_kind, changed.lens as from_id, '`+AttributeArtifactID+`' as kind, '`+KindValue+`' as to_kind,
			       coalesce(changed.standing_row, changed.held_row) as to_id, changed.at, changed.who, changed.source_event,
			       null::bigint as legacy_source_seq, changed.standing_row is not null as asserted
			from changed`, projectOfNode) + `
		order by from_id` + repeatKey + `
	)
	select placements.lens, placements.to_kind, placements.to_id from placements
	where placements.on_document and placements.standing_row is null
	order by placements.lens`
