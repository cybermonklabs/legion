package pgmigrate

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

func (w *relationWalk) relationExecutionPrincipal(name string) (uint32, error) {
	if w.q == nil || w.created[name] {
		return w.principal, nil
	}
	var owner uint32
	var invoker bool
	err := w.q.QueryRow(w.ctx, `select c.relowner,exists(select from pg_catalog.unnest(c.reloptions) option where pg_catalog.lower(option) OPERATOR(pg_catalog.=) any(array['security_invoker=true','security_invoker=on','security_invoker=1']::pg_catalog.text[])) from pg_catalog.pg_class c where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid`, name).Scan(&owner, &invoker)
	if err != nil {
		return 0, err
	}
	if invoker {
		return w.principal, nil
	}
	return owner, nil
}

func canonicalRelationName(name string) string {
	parts, ok := relationIdentifier(name)
	if !ok {
		return name
	}
	if len(parts) == 2 {
		return CanonicalRelationName(parts[0], parts[1])
	}
	return identifierName(parts)
}

func canonicalRelationIdentity(name string) string {
	parts, ok := relationIdentifier(name)
	if !ok {
		return name
	}
	return identifierName(parts)
}

func relationIdentifier(name string) (pgx.Identifier, bool) {
	var parts pgx.Identifier
	for len(name) != 0 {
		var part string
		if name[0] == '"' {
			var value strings.Builder
			i, closed := 1, false
			for i < len(name) {
				if name[i] != '"' {
					value.WriteByte(name[i])
					i++
					continue
				}
				if i+1 < len(name) && name[i+1] == '"' {
					value.WriteByte('"')
					i += 2
					continue
				}
				i++
				closed = true
				break
			}
			if !closed {
				return nil, false
			}
			part, name = value.String(), name[i:]
		} else {
			i := strings.IndexByte(name, '.')
			if i < 0 {
				i = len(name)
			}
			part, name = name[:i], name[i:]
			if part == "" || !(part[0] >= 'a' && part[0] <= 'z' || part[0] == '_') || strings.IndexFunc(part, func(c rune) bool { return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '$') }) >= 0 {
				return nil, false
			}
		}
		parts = append(parts, part)
		if name == "" {
			return parts, true
		}
		if name[0] != '.' || len(name) == 1 {
			return nil, false
		}
		name = name[1:]
	}
	return nil, false
}

func (w *relationWalk) relationAt(name string) (key string, vacant bool) {
	key, moved := w.currentRelations[name]
	if !moved {
		key = name
	}
	return key, key == "" || w.dropped[key]
}

func (w *relationWalk) relationKey(name string) string {
	if key, _ := w.relationAt(name); key != "" {
		return key
	}
	return name
}

func (w *relationWalk) relationRef(relation *pg_query.RangeVar) string {
	if key, bound := w.relationBindings[relation]; bound {
		return key
	}
	return w.relationKey(relationName(relation))
}

func (w *relationWalk) relationLabel(key string) string {
	if label := w.relationLabels[key]; label != "" {
		return label
	}
	return key
}

func (w *relationWalk) requestRelation(key string) string {
	if w.created[key] {
		return w.relationLabel(key)
	}
	return key
}

func (w *relationWalk) createRelation(name string) {
	w.relationSequence++
	key := fmt.Sprintf("%s#%d", name, w.relationSequence)
	w.currentRelations[name], w.relationLabels[key], w.created[key] = key, name, true
}

func (w *relationWalk) rememberRelationRename(s statement) {
	rename := s.tree.GetRenameStmt()
	if rename == nil || rename.GetRenameType() != pg_query.ObjectType_OBJECT_TABLE {
		return
	}
	old := relationName(rename.GetRelation())
	parts, ok := relationIdentifier(old)
	if !ok || len(parts) != 2 {
		return
	}
	key, next := w.relationKey(old), identifierName(pgx.Identifier{parts[0], rename.GetNewname()})
	w.currentRelations[old] = ""
	w.currentRelations[next], w.relationLabels[key] = key, next
	if w.temporary[parts[1]] == old {
		delete(w.temporary, parts[1])
		w.temporary[rename.GetNewname()] = next
	}
}

func (w *relationWalk) catalogSchema(name string) (string, error) {
	schema, cached := w.relationNames[name]
	if cached || w.q == nil {
		return schema, nil
	}
	if err := w.q.QueryRow(w.ctx, `select coalesce((select n.nspname::pg_catalog.text from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid),'')`, name).Scan(&schema); err != nil {
		return "", err
	}
	w.relationNames[name] = schema
	return schema, nil
}

func (w *relationWalk) qualifyCatalogName(name string) (string, error) {
	parts, ok := relationIdentifier(name)
	if !ok || len(parts) != 1 {
		return canonicalRelationIdentity(name), nil
	}
	schema, err := w.catalogSchema(name)
	if err != nil {
		return "", err
	}
	if schema == "" {
		schema = w.defaultSchema
	}
	if schema == "" {
		return name, nil
	}
	return identifierName(pgx.Identifier{schema, parts[0]}), nil
}

func (w *relationWalk) qualifyName(name string) (string, error) {
	parts, ok := relationIdentifier(name)
	if !ok || len(parts) != 1 {
		return canonicalRelationIdentity(name), nil
	}
	if temporary := w.temporary[parts[0]]; temporary != "" {
		return temporary, nil
	}
	found, err := w.catalogSchema(name)
	if err != nil {
		return "", err
	}
	for _, schema := range w.searchPath {
		candidate := identifierName(pgx.Identifier{schema, parts[0]})
		if key, vacant := w.relationAt(candidate); !vacant && (schema == found || key != candidate || w.created[key]) {
			return candidate, nil
		}
	}
	return w.qualifyCatalogName(name)
}

func (w *relationWalk) resolveRelation(name string) (string, error) {
	qualified, err := w.qualifyName(name)
	if err != nil {
		return "", err
	}
	return w.relationKey(qualified), nil
}

func (w *relationWalk) bindRelations(root protoreflect.Message, catalog bool) error {
	qualify := w.qualifyName
	if catalog {
		qualify = w.qualifyCatalogName
	}
	ctes := cteRangeVars(root)
	var failure error
	walk(root, func(message protoreflect.Message) {
		relation, ok := message.Interface().(*pg_query.RangeVar)
		if !ok || ctes[relation] || failure != nil || relation.GetCatalogname() != "" {
			return
		}
		if _, bound := w.relationBindings[relation]; bound {
			return
		}
		name, err := qualify(relationName(relation))
		if err != nil {
			failure = err
			return
		}
		if parts, ok := relationIdentifier(name); ok && len(parts) == 2 {
			relation.Schemaname = parts[0]
		}
		if !catalog {
			name = w.relationKey(name)
		}
		w.relationBindings[relation] = name
	})
	if failure != nil {
		return fmt.Errorf("resolve stored relations: %w", failure)
	}
	return nil
}

func (w *relationWalk) qualifyRelations(s statement) error {
	_, root, ok := nodeOf(s.tree)
	if !ok {
		return nil
	}
	ctes := cteRangeVars(root)
	creating := map[*pg_query.RangeVar]bool{}
	if node := s.tree.GetCreateStmt(); node != nil {
		creating[node.GetRelation()] = true
	}
	if node := s.tree.GetViewStmt(); node != nil {
		creating[node.GetView()] = true
	}
	if node := s.tree.GetCreateTableAsStmt(); node != nil {
		creating[node.GetInto().GetRel()] = true
	}
	if node := s.tree.GetSelectStmt(); node != nil && node.GetIntoClause() != nil {
		creating[node.GetIntoClause().GetRel()] = true
	}
	var failure error
	walk(root, func(message protoreflect.Message) {
		relation, ok := message.Interface().(*pg_query.RangeVar)
		if !ok || ctes[relation] || failure != nil || relation.GetCatalogname() != "" {
			return
		}
		if _, bound := w.relationBindings[relation]; bound {
			return
		}
		if relation.GetRelpersistence() == "t" || creating[relation] && relation.GetSchemaname() == "pg_temp" {
			relation.Schemaname = "pg_temp"
			w.temporary[relation.GetRelname()] = relationName(relation)
			return
		}
		if relation.GetSchemaname() != "" {
			return
		}
		if creating[relation] {
			relation.Schemaname = w.defaultSchema
			return
		}
		resolved, err := w.qualifyName(relationName(relation))
		if err != nil {
			failure = err
			return
		}
		parts, ok := relationIdentifier(resolved)
		if ok && len(parts) == 2 {
			relation.Schemaname = parts[0]
		}
	})
	if failure != nil {
		return fmt.Errorf("resolve statement relations: %w", failure)
	}
	return nil
}
