package refs

import (
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sourceReadable gives each rule the id as a column, since a caller's idExpr can be computed (edgeFrom; see sourceKey).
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

// sourceKey is the one row source_key, whose id is a computed key. Under a row policy PostgreSQL searches an index for a
// key that stands in a column, but checks a condition that computes its key on every row that the policy admits.
func sourceKey(key string) string {
	return `(select ` + key + ` as id offset 0) source_key`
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
			placeholder = bind(argument)
		}
		return placeholder
	}
}

func binder(args *[]any) func(any) string {
	return func(value any) string {
		*args = append(*args, value)
		bound := len(*args)
		if _, mode := (*args)[0].(pgx.QueryExecMode); mode {
			bound--
		}
		return "$" + strconv.Itoa(bound)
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
	return `exists (select 1 from (select ` + id + ` as key offset 0) source_issue
			where ` + access.IssueProjectClause("source_issue.key", viewer()) + `)`
}

func artifactSourceReadable(id string, byRefKey bool, viewer func() string) string {
	column, key := `id`, store.CastableUUID(id)
	if byRefKey {
		column, key = `ref_key`, id
	}
	return `exists (select 1 from ` + sourceKey(key) + `, artifacts source_document
			where source_document.` + column + ` = source_key.id` + documentAccess("source_document", viewer) + ` offset 0)`
}

func blockSourceReadable(id string, _ bool, viewer func() string) string {
	return artifactSourceReadable(`split_part(`+id+`, '#', 1)`, true, viewer)
}

func componentSourceReadable(id string, _ bool, viewer func() string) string {
	return `exists (select 1 from (select split_part(` + id + `, '/', 1) as project_key, substr(` + id + `, strpos(` + id + `, '/') + 1) as id
				where strpos(` + id + `, '/') > 0 offset 0) source_key
			join components source_component on source_component.project_key = source_key.project_key and source_component.id = source_key.id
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
	return `(case when starts_with(` + id + `, '` + role + `') then (select ` + access.RoleClause(`source_key.id`, viewer()) + ` from ` + sourceKey(pageSubject(id, role)) + `)
			when starts_with(` + id + `, '` + session + `') then ` + access.SessionClause(pageSubject(id, session), viewer()) + `
			else false end)`
}

func pageSubject(id, prefix string) string {
	return `substr(` + id + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

func resultSourceReadable(id string, _ bool, viewer func() string) string {
	return `exists (select 1 from ` + sourceKey(store.CastableUUID(id)) + `, check_results source_result
			where source_result.id = source_key.id and ` + access.ResultClause("source_result", viewer()) + ` offset 0)`
}

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		owners, rule := itemAccess(kind, "source_item", viewer)
		return `exists (select 1 from ` + sourceKey(store.CastableUUID(id)) + `, ` + tables.items + ` source_item` + owners + `
			where source_item.id = source_key.id` + rule + ` offset 0)`
	}
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		owners, rule := itemAccess(kind, "source_item", viewer)
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + rule + ` offset 0)`
	}
}

func itemAccess(kind ItemKind, alias string, viewer func() string) (owners, rule string) {
	if kind == ItemMessage {
		return "", ` and ` + access.MessageClause(alias, viewer())
	}
	return ` left join issues owner_issue on owner_issue.key = ` + alias + `.issue_key
			left join artifacts owner_document on owner_document.id = ` + alias + `.artifact_id`,
		` and ` + access.OwnedRowClause(`coalesce(owner_issue.project_key, owner_document.project_key)`, `owner_document.parties`, viewer())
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
			and ` + access.StoreNodeClause("source_node.project_key", "source_node.parties", viewer()) + ` offset 0)`
	}
}
