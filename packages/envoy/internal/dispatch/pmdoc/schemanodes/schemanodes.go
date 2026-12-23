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

const (
	KindSupertag     = "supertag"
	KindAttribute    = "attribute"
	TupleAttributeOf = "attribute_of"
	Channel          = "dispatch_block_schema"
)

func StoreName(typeName, name string) string {
	switch {
	case !graphstore.IsBaseAttribute(name):
		return name
	case name == "state" && pmdoc.TypeWaitsOnPerson(typeName):
		return graphstore.TupleAnswerState
	default:
		return typeName + "_" + name
	}
}

type SupertagAttributes struct {
	BlockType      bool                   `json:"block_type"`
	Content        pmdoc.BlockContentRule `json:"content"`
	Render         string                 `json:"render"`
	Version        int                    `json:"version"`
	WaitsOnPerson  bool                   `json:"waits_on_person"`
	Position       int                    `json:"position"`
	Since          int                    `json:"since"`
	CreatableSince int                    `json:"creatable_since"`
	Parents        []string               `json:"parents"`
	// ContentVersions is the wider content rules a block of the type may hold, each with the
	// version from which a build reads one and the version from which a build may create one, null
	// while none may (pmdoc.BlockTypeSchema.ContentVersions). An entry without creatable_since is
	// refused by its decoder, never read as creatable. A node that carries none holds only what its
	// content rule admits.
	ContentVersions map[string]pmdoc.BlockContentVersions `json:"content_versions,omitempty"`
}

func (SupertagAttributes) HasSupertag(name string) bool { return name == KindSupertag }

type AttributeAttributes struct {
	Name                       string `json:"name"`
	StoreName                  string `json:"store_name"`
	Position                   int    `json:"position"`
	pmdoc.BlockAttributeSchema `json:",embed"`
}

func (AttributeAttributes) HasSupertag(name string) bool { return name == KindAttribute }

func Read(ctx context.Context, db Beginner) (pmdoc.BlockSchema, error) {
	tx, err := db.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return pmdoc.BlockSchema{}, fmt.Errorf("begin the block schema read: %w", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var version int
	batch := &pgx.Batch{}
	queueSchemaVersion(batch, &version)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return pmdoc.BlockSchema{}, err
	}
	return read(ctx, tx, version, schemaReadOptions(version))
}

func queueSchemaVersion(batch *pgx.Batch, version *int) {
	batch.Queue(`
		select max((attributes->>'version')::int)
		from graph_nodes
		where kind = $1 and state <> $2 and coalesce((attributes->>'block_type')::boolean, false)
	`, KindSupertag, graphstore.StateGone).QueryRow(func(row pgx.Row) error {
		var highest *int
		if err := row.Scan(&highest); err != nil {
			return fmt.Errorf("read the block schema version: %w", err)
		}
		if highest != nil {
			*version = *highest
		}
		return nil
	})
}

func schemaReadOptions(version int) []graphstore.AttributeReadOption {
	if version > pmdoc.BuiltSchemaVersion() {
		return []graphstore.AttributeReadOption{graphstore.AllowUnknownAttributes}
	}
	return nil
}

type Beginner interface {
	BeginTx(context.Context, pgx.TxOptions) (pgx.Tx, error)
}

var afterAttributeNodesRead func()

func read(ctx context.Context, q store.Queryer, version int, options []graphstore.AttributeReadOption) (pmdoc.BlockSchema, error) {
	attributes, err := readAttributeNodes(ctx, q, options)
	if err != nil {
		return pmdoc.BlockSchema{}, err
	}
	if afterAttributeNodesRead != nil {
		afterAttributeNodesRead()
	}
	supertags, err := graphstore.NodesOfKind[SupertagAttributes](ctx, q, KindSupertag, options...)
	if err != nil {
		return pmdoc.BlockSchema{}, err
	}
	type placed struct {
		position int
		typ      pmdoc.BlockTypeSchema
	}
	var types []placed
	value := pmdoc.BlockSchema{Version: version}
	for _, node := range supertags {
		if node.State == graphstore.StateGone {
			continue
		}
		carried := node.Attributes.(SupertagAttributes)
		if !carried.BlockType {
			continue
		}
		declared, err := typeAttributes(ctx, q, node.ID, attributes)
		if err != nil {
			return pmdoc.BlockSchema{}, err
		}
		types = append(types, placed{position: carried.Position, typ: pmdoc.BlockTypeSchema{
			Name:            node.ID,
			Content:         carried.Content,
			Render:          carried.Render,
			WaitsOnPerson:   carried.WaitsOnPerson,
			Attributes:      declared,
			Parents:         carried.Parents,
			Since:           carried.Since,
			CreatableSince:  carried.CreatableSince,
			ContentVersions: carried.ContentVersions,
		}})
	}
	if len(types) == 0 {
		return pmdoc.BlockSchema{}, fmt.Errorf("the store holds no block type: no %s node declares one", KindSupertag)
	}
	sort.SliceStable(types, func(left, right int) bool {
		if types[left].position != types[right].position {
			return types[left].position < types[right].position
		}
		return types[left].typ.Name < types[right].typ.Name
	})
	value.Types = make([]pmdoc.BlockTypeSchema, len(types))
	for index, held := range types {
		value.Types[index] = held.typ
	}
	return value, nil
}

func readAttributeNodes(ctx context.Context, q store.Queryer, options []graphstore.AttributeReadOption) (map[string]AttributeAttributes, error) {
	nodes, err := graphstore.NodesOfKind[AttributeAttributes](ctx, q, KindAttribute, options...)
	if err != nil {
		return nil, err
	}
	return heldAttributes(nodes), nil
}

func heldAttributes(nodes []graphstore.Node) map[string]AttributeAttributes {
	held := make(map[string]AttributeAttributes, len(nodes))
	for _, node := range nodes {
		if node.State == graphstore.StateGone {
			continue
		}
		held[node.ID] = node.Attributes.(AttributeAttributes)
	}
	return held
}

func typeAttributes(ctx context.Context, q store.Queryer, name string, held map[string]AttributeAttributes) (pmdoc.BlockAttributes, error) {
	tuples, err := graphstore.CurrentIn(ctx, q, KindSupertag, name, []string{TupleAttributeOf})
	if err != nil {
		return nil, err
	}
	var tied []string
	for _, tuple := range tuples {
		if tuple.FromKind == KindAttribute {
			tied = append(tied, tuple.FromID)
		}
	}
	ordered := orderedAttributes(tied, held)
	declared := make(pmdoc.BlockAttributes, len(ordered))
	for index, attribute := range ordered {
		declared[index] = pmdoc.BlockAttribute{Name: attribute.Name, BlockAttributeSchema: attribute.BlockAttributeSchema}
	}
	return declared, nil
}

func orderedAttributes(ids []string, held map[string]AttributeAttributes) []AttributeAttributes {
	ordered := make([]AttributeAttributes, 0, len(ids))
	for _, id := range ids {
		if attribute, present := held[id]; present {
			ordered = append(ordered, attribute)
		}
	}
	sort.SliceStable(ordered, func(left, right int) bool {
		if ordered[left].Position != ordered[right].Position {
			return ordered[left].Position < ordered[right].Position
		}
		return ordered[left].Name < ordered[right].Name
	})
	return ordered
}
