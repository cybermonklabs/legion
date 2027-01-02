package refs

import (
	"encoding/json"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func sourceReadable(kindExpr, idExpr string, byRefKey bool, viewer func() string) string {
	var sql strings.Builder
	sql.WriteString(`(select (case source_end.kind`)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + rule(`source_end.id`, byRefKey, viewer))
		}
	}
	sql.WriteString(`
			else false end) from (select ` + kindExpr + ` as kind, ` + idExpr + ` as id offset 0) source_end)`)
	return sql.String()
}

type sourceAccessRule func(id string, byRefKey bool, viewer func() string) string

const everyRowTrue = `true`

func readerArgument(bind func(any) string, who model.Actor) (func() string, error) {
	argument, err := readerAccess(who)
	if err != nil || argument == nil {
		return nil, err
	}
	return boundOnce(bind, argument), nil
}

func boundOnce(bind func(any) string, argument []byte) func() string {
	placeholder := ""
	return func() string {
		if placeholder == "" {
			placeholder = bind(json.RawMessage(argument))
		}
		return placeholder
	}
}

func binder(args *[]any) func(any) string {
	return func(value any) string {
		*args = append(*args, value)
		return "$" + strconv.Itoa(len(*args))
	}
}

func heldAccess(args *[]any, who model.Actor, kind, idExpr string, byRefKey bool) (string, error) {
	viewer, err := readerArgument(binder(args), who)
	if err != nil {
		return "", err
	}
	return heldAccessFor(viewer, kind, idExpr, byRefKey), nil
}

func heldAccessFor(viewer func() string, kind, idExpr string, byRefKey bool) string {
	if viewer == nil {
		return ""
	}
	rule := nodeRegistry[kind].access(idExpr, byRefKey, viewer)
	if rule == everyRowTrue {
		return ""
	}
	return ` and ` + rule
}

func everyReader(string, bool, func() string) string { return everyRowTrue }

func issueSourceReadable(id string, _ bool, viewer func() string) string {
	return access.IssueProjectClause(id, viewer())
}

func artifactSourceReadable(id string, byRefKey bool, viewer func() string) string {
	column, value := `id`, store.CastableUUID(id)
	if byRefKey {
		column, value = `ref_key`, id
	}
	return `exists (select 1 from ` + store.RowByKey(`artifacts`, `source_document`, column, value) + ` where true` + documentAccess("source_document", viewer) + ` offset 0)`
}

func blockSourceReadable(id string, _ bool, viewer func() string) string {
	return artifactSourceReadable(`split_part(`+id+`, '#', 1)`, true, viewer)
}

func componentSourceReadable(id string, _ bool, viewer func() string) string {
	return `exists (select 1 from ` + componentByAddress(`components`, `source_component`, id) + `
			where ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
}

func personSourceReadable(id string, _ bool, viewer func() string) string {
	return access.PersonClause(id, viewer())
}

func sessionSourceReadable(id string, _ bool, viewer func() string) string {
	return access.SessionClause(id, viewer())
}

func roleSourceReadable(id string, _ bool, viewer func() string) string {
	return access.RoleClause(id, viewer())
}

func pageSourceReadable(id string, _ bool, viewer func() string) string {
	role, session := graphstore.RolePageID(""), graphstore.SessionPageID("")
	return `(case when starts_with(` + id + `, '` + role + `') then ` + access.RoleClause(pageSubject(id, role), viewer()) + `
			when starts_with(` + id + `, '` + session + `') then ` + access.SessionClause(pageSubject(id, session), viewer()) + `
			else false end)`
}

func pageSubject(id, prefix string) string {
	return `substr(` + id + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

func resultSourceReadable(id string, _ bool, viewer func() string) string {
	return `exists (select 1 from ` + store.RowByKey(`check_results`, `source_result`, `id`, store.CastableUUID(id)) +
		` where ` + access.ResultClause("source_result", viewer()) + ` offset 0)`
}

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		return `exists (select 1 from ` + store.RowByKey(tables.items, `source_item`, `id`, store.CastableUUID(id)) + ` where true` +
			itemAccess(kind, "source_item", viewer) + ` offset 0)`
	}
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		return `exists (select 1 from ` + store.RowByKey(tables.blocks, `source_block`, `node_id`, id) + `
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + `
			where true` + itemAccess(kind, "source_item", viewer) + ` offset 0)`
	}
}

func movedPostBlockSourceReadable(id string, byRefKey bool, viewer func() string) string {
	return itemBlockSourceReadable(ItemComment)(commentBlockSpelling(id), byRefKey, viewer)
}

func itemAccess(kind ItemKind, alias string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	owned := access.ItemClause(alias, viewer())
	if kind == ItemComment {
		owned = access.CommentClause(alias, owned, viewer())
	}
	return ` and ` + owned
}

func documentAccess(alias string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + access.DocumentClause(alias, viewer())
}

func storeSourceReadable(kind string) sourceAccessRule {
	return func(id string, _ bool, viewer func() string) string {
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and ` + access.StoreNodeClause("source_node", viewer()) + `
			and ` + PlacedClause("source_node", viewer()) + ` offset 0)`
	}
}

// PlacedClause passes for a row of graph_nodes, aliased alias, that names the project or the parties it
// belongs to, or stands on nothing. Any other row says of itself that nobody knows whose it is, so only
// a reader who sees every project reads it.
func PlacedClause(alias, viewerParam string) string {
	return `(` + alias + `.project_key is not null or coalesce(cardinality(` + alias + `.parties), 0) > 0
				or not exists (` + CurrentFarEndSQL(alias+`.kind`, alias+`.id`, graphstore.TuplePartOf) + `)
				or ` + access.EveryProjectClause(viewerParam) + `)`
}
