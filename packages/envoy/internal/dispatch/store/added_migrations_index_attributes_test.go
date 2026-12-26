package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type templateIndexAttributes struct {
	Version int             `json:"version"`
	Indexes []templateIndex `json:"indexes"`
}

type templateIndex struct {
	Schema      string                   `json:"schema"`
	Index       string                   `json:"index"`
	Kind        string                   `json:"kind"`
	Partition   bool                     `json:"partition"`
	TableSchema string                   `json:"table_schema"`
	Table       string                   `json:"table"`
	Definition  string                   `json:"definition"`
	Parents     []templateIndexParent    `json:"parents"`
	Attributes  []templateIndexAttribute `json:"attributes"`
}

type templateIndexParent struct {
	Schema   string `json:"schema"`
	Index    string `json:"index"`
	Sequence int    `json:"sequence"`
}

type templateIndexAttribute struct {
	Number    int16  `json:"number"`
	Name      string `json:"name"`
	Type      string `json:"type"`
	Collation string `json:"collation"`
	Inherited int16  `json:"inherited"`
	Local     bool   `json:"local"`
}

func readTemplateIndexAttributes(ctx context.Context, q pgmigrate.Querier) (*templateIndexAttributes, error) {
	rows, err := q.Query(ctx, `select n.nspname::text, c.relname::text, c.relkind::text, c.relispartition,
		tn.nspname::text, t.relname::text, pg_get_indexdef(c.oid),
		coalesce((select jsonb_agg(jsonb_build_object('schema', pn.nspname, 'index', p.relname, 'sequence', h.inhseqno)
			order by h.inhseqno, pn.nspname, p.relname)
			from pg_inherits h join pg_class p on p.oid = h.inhparent join pg_namespace pn on pn.oid = p.relnamespace
			where h.inhrelid = c.oid), '[]'::jsonb),
		(select jsonb_agg(jsonb_build_object('number', a.attnum, 'name', a.attname,
			'type', format_type(a.atttypid, a.atttypmod),
			'collation', coalesce(a.attcollation::regcollation::text, ''),
			'inherited', a.attinhcount, 'local', a.attislocal) order by a.attnum)
			from pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped)
		from pg_index i join pg_class c on c.oid = i.indexrelid join pg_namespace n on n.oid = c.relnamespace
		join pg_class t on t.oid = i.indrelid join pg_namespace tn on tn.oid = t.relnamespace
		where n.nspname <> 'pg_catalog' and n.nspname <> 'information_schema'
		and n.nspname !~ '^pg_toast' and n.nspname !~ '^pg_temp_'
		order by n.nspname collate "C", c.relname collate "C"`)
	if err != nil {
		return nil, fmt.Errorf("read index attribute metadata: %w", err)
	}
	metadata := &templateIndexAttributes{Version: 1, Indexes: []templateIndex{}}
	var index templateIndex
	var parents, attributes []byte
	_, err = pgx.ForEachRow(rows, []any{&index.Schema, &index.Index, &index.Kind, &index.Partition,
		&index.TableSchema, &index.Table, &index.Definition, &parents, &attributes}, func() error {
		if err := json.Unmarshal(parents, &index.Parents); err != nil {
			return err
		}
		if err := json.Unmarshal(attributes, &index.Attributes); err != nil {
			return err
		}
		metadata.Indexes = append(metadata.Indexes, index)
		index = templateIndex{}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read index attribute metadata: %w", err)
	}
	return metadata, nil
}

func checkTemplateIndexAttributes(want, got *templateIndexAttributes, names bool) error {
	if want == nil || want.Version != 1 || want.Indexes == nil {
		return fmt.Errorf("index attribute metadata is missing or has an unsupported version")
	}
	if len(want.Indexes) != len(got.Indexes) {
		return fmt.Errorf("index attribute metadata lists %d indexes; restored catalog has %d", len(want.Indexes), len(got.Indexes))
	}
	for i, index := range want.Indexes {
		restored := got.Indexes[i]
		if index.Schema != restored.Schema || index.Index != restored.Index || index.Kind != restored.Kind ||
			index.Partition != restored.Partition || index.TableSchema != restored.TableSchema || index.Table != restored.Table ||
			index.Definition != restored.Definition || !slices.Equal(index.Parents, restored.Parents) ||
			index.Parents == nil || len(index.Attributes) == 0 || len(index.Attributes) != len(restored.Attributes) {
			return fmt.Errorf("index attribute metadata does not match the restored structure of %s.%s", index.Schema, index.Index)
		}
		seen := make(map[string]bool, len(index.Attributes))
		for j, attribute := range index.Attributes {
			held := restored.Attributes[j]
			if attribute.Number != int16(j+1) || attribute.Number != held.Number ||
				attribute.Type != held.Type || attribute.Collation != held.Collation ||
				attribute.Inherited != held.Inherited || attribute.Local != held.Local ||
				attribute.Name == "" || len(attribute.Name) > 63 || strings.ContainsRune(attribute.Name, 0) || seen[attribute.Name] ||
				names && attribute.Name != held.Name {
				return fmt.Errorf("index attribute metadata does not match attribute %d of %s.%s", attribute.Number, index.Schema, index.Index)
			}
			seen[attribute.Name] = true
		}
	}
	return nil
}

type templateIndexTopologyError struct {
	index string
}

func (e *templateIndexTopologyError) Error() string {
	return "index attribute topology cannot be transferred with supported column renames: " + e.index
}

type templateIndexTransfer struct {
	want     templateIndex
	current  []templateIndexAttribute
	children []*templateIndexTransfer
}

func restoreTemplateIndexAttributes(ctx context.Context, conn *pgx.Conn, want *templateIndexAttributes) error {
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		got, err := readTemplateIndexAttributes(ctx, tx)
		if err != nil {
			return err
		}
		if err := checkTemplateIndexAttributes(want, got, false); err != nil {
			return err
		}
		if checkTemplateIndexAttributes(want, got, true) == nil {
			return nil
		}
		nodes := make(map[pgmigrate.RelationName]*templateIndexTransfer, len(want.Indexes))
		reserved := map[string]bool{}
		for i, index := range want.Indexes {
			node := &templateIndexTransfer{want: index, current: got.Indexes[i].Attributes}
			nodes[pgmigrate.RelationName{Schema: index.Schema, Name: index.Index}] = node
			for j, attribute := range index.Attributes {
				reserved[attribute.Name], reserved[node.current[j].Name] = true, true
				if attribute.Inherited != 0 {
					return &templateIndexTopologyError{index: index.Schema + "." + index.Index}
				}
			}
		}
		var roots []*templateIndexTransfer
		for _, index := range want.Indexes {
			node := nodes[pgmigrate.RelationName{Schema: index.Schema, Name: index.Index}]
			if len(index.Parents) == 0 {
				roots = append(roots, node)
				continue
			}
			if len(index.Parents) != 1 {
				return &templateIndexTopologyError{index: index.Schema + "." + index.Index}
			}
			parent := index.Parents[0]
			owner := nodes[pgmigrate.RelationName{Schema: parent.Schema, Name: parent.Index}]
			if owner == nil || owner.want.Kind != "I" || !index.Partition || len(owner.current) != len(node.current) {
				return &templateIndexTopologyError{index: index.Schema + "." + index.Index}
			}
			owner.children = append(owner.children, node)
		}
		visited := map[*templateIndexTransfer]bool{}
		var visit func(*templateIndexTransfer) error
		visit = func(node *templateIndexTransfer) error {
			if visited[node] {
				return &templateIndexTopologyError{index: node.want.Schema + "." + node.want.Index}
			}
			visited[node] = true
			for _, child := range node.children {
				if err := visit(child); err != nil {
					return err
				}
			}
			return nil
		}
		for _, root := range roots {
			if err := visit(root); err != nil {
				return err
			}
		}
		if len(visited) != len(nodes) {
			return &templateIndexTopologyError{index: "a parent cycle"}
		}
		nextTemporary := 0
		temporary := func() string {
			for {
				nextTemporary++
				name := fmt.Sprintf("__dispatch_index_attribute_%d", nextTemporary)
				if !reserved[name] {
					reserved[name] = true
					return name
				}
			}
		}
		var update func(*templateIndexTransfer, int, string)
		update = func(node *templateIndexTransfer, at int, name string) {
			node.current[at].Name = name
			for _, child := range node.children {
				update(child, at, name)
			}
		}
		rename := func(node *templateIndexTransfer, at int, name string) error {
			statement := "alter table " + pgx.Identifier{node.want.Schema, node.want.Index}.Sanitize() +
				" rename column " + pgx.Identifier{node.current[at].Name}.Sanitize() + " to " + pgx.Identifier{name}.Sanitize()
			if _, err := tx.Exec(ctx, statement); err != nil {
				return fmt.Errorf("restore index attribute %d of %s.%s: %w", at+1, node.want.Schema, node.want.Index, err)
			}
			update(node, at, name)
			return nil
		}
		var align func(*templateIndexTransfer, []templateIndexAttribute) error
		align = func(node *templateIndexTransfer, desired []templateIndexAttribute) error {
			for _, child := range node.children {
				if err := align(child, node.current); err != nil {
					return err
				}
			}
			var changed []int
			for i, attribute := range node.current {
				if attribute.Name != desired[i].Name {
					changed = append(changed, i)
					if err := rename(node, i, temporary()); err != nil {
						return err
					}
				}
			}
			for _, i := range changed {
				if err := rename(node, i, desired[i].Name); err != nil {
					return err
				}
			}
			return nil
		}
		var restore func(*templateIndexTransfer) error
		restore = func(node *templateIndexTransfer) error {
			if err := align(node, node.want.Attributes); err != nil {
				return err
			}
			for _, child := range node.children {
				if err := restore(child); err != nil {
					return err
				}
			}
			return nil
		}
		for _, root := range roots {
			if err := restore(root); err != nil {
				return err
			}
		}
		got, err = readTemplateIndexAttributes(ctx, tx)
		if err != nil {
			return err
		}
		return checkTemplateIndexAttributes(want, got, true)
	})
}
