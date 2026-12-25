package schemanodes

import (
	"context"
	"fmt"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type StoreType struct {
	Name       string
	Attributes []StoreAttribute
}

type StoreAttribute struct {
	Name string
	Kind pmdoc.BlockAttributeKind
}

func StoreTypesIn(ctx context.Context, tx pgx.Tx) ([]StoreType, error) {
	var version int
	var attributeNodes, supertags []graphstore.Node
	var ties map[string][]string
	options := func() []graphstore.AttributeReadOption { return schemaReadOptions(version) }
	batch := &store.Batch{}
	queueSchemaVersion(batch, &version)
	graphstore.QueueNodesOfKind[AttributeAttributes](batch, KindAttribute, &attributeNodes, options)
	graphstore.QueueNodesOfKind[SupertagAttributes](batch, KindSupertag, &supertags, options)
	queueAttributeTies(batch, &ties)
	if err := batch.Send(ctx, tx).Close(); err != nil {
		return nil, err
	}
	attributes := heldAttributes(attributeNodes)
	var types []StoreType
	for _, node := range supertags {
		if node.State == graphstore.StateGone {
			continue
		}
		carried := node.Attributes.(SupertagAttributes)
		if carried.BlockType {
			continue
		}
		held := orderedAttributes(ties[node.ID], attributes)
		typ := StoreType{Name: node.ID, Attributes: make([]StoreAttribute, len(held))}
		for index, attribute := range held {
			typ.Attributes[index] = StoreAttribute{Name: attribute.Name, Kind: attribute.Kind}
		}
		types = append(types, typ)
	}
	sort.Slice(types, func(left, right int) bool { return types[left].Name < types[right].Name })
	return types, nil
}

func queueAttributeTies(batch *store.Batch, ties *map[string][]string) {
	batch.Queue(`
		select newest.to_id, newest.from_id from (
			`+graphstore.CurrentTupleRead(`t.to_id, t.from_kind, t.from_id`, `t.to_id, t.from_id, t.asserted`,
		`t.to_kind = $1 and t.kind = $2 and t.from_kind = $3 and t.to_kind <> '`+graphstore.KindValue+`'`)+`
		) newest
		where newest.asserted`, KindSupertag, TupleAttributeOf, KindAttribute).Query(func(rows pgx.Rows) error {
		read := map[string][]string{}
		for rows.Next() {
			var supertag, attribute string
			if err := rows.Scan(&supertag, &attribute); err != nil {
				return fmt.Errorf("read the attributes tied to each type: %w", err)
			}
			read[supertag] = append(read[supertag], attribute)
		}
		if err := rows.Err(); err != nil {
			return fmt.Errorf("read the attributes tied to each type: %w", err)
		}
		*ties = read
		return nil
	})
}
