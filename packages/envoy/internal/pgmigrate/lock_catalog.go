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
	if len(parts) == 2 && parts[0] == "public" {
		parts = parts[1:]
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

func (w *relationWalk) qualifyName(name string) (string, error) {
	parts, ok := relationIdentifier(name)
	if !ok || len(parts) != 1 {
		return canonicalRelationIdentity(name), nil
	}
	if temporary := w.temporary[parts[0]]; temporary != "" {
		return temporary, nil
	}
	if schema, ok := w.relationNames[name]; ok {
		return identifierName(pgx.Identifier{schema, parts[0]}), nil
	}
	schema := w.defaultSchema
	if w.q != nil {
		var found *string
		if err := w.q.QueryRow(w.ctx, `select (select n.nspname::pg_catalog.text from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid OPERATOR(pg_catalog.=) c.relnamespace where c.oid OPERATOR(pg_catalog.=) pg_catalog.to_regclass($1)::pg_catalog.oid)`, name).Scan(&found); err != nil {
			return "", err
		}
		if found != nil {
			schema = *found
		}
	}
	w.relationNames[name] = schema
	if schema == "" {
		return name, nil
	}
	return identifierName(pgx.Identifier{schema, parts[0]}), nil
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
