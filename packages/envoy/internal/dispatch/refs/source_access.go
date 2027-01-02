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
	sql.WriteString(`(case ` + kindExpr)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + rule(idExpr, byRefKey, viewer))
		}
	}
	sql.WriteString(`
			else false end)`)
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
	named := `source_document.id = ` + store.CastableUUID(id)
	if byRefKey {
		named = `source_document.ref_key = ` + id
	}
	return `exists (select 1 from artifacts source_document where ` + named + documentAccess("source_document", viewer) + ` offset 0)`
}

func blockSourceReadable(id string, _ bool, viewer func() string) string {
	return artifactSourceReadable(`split_part(`+id+`, '#', 1)`, true, viewer)
}

func componentSourceReadable(id string, _ bool, viewer func() string) string {
	return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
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
	return `exists (select 1 from check_results source_result where source_result.id = ` + store.CastableUUID(id) +
		` and ` + access.ResultClause("source_result", viewer()) + ` offset 0)`
}

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		return `exists (select 1 from ` + tables.items + ` source_item where source_item.id = ` + store.CastableUUID(id) +
			itemAccess(kind, "source_item", viewer) + ` offset 0)`
	}
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id string, _ bool, viewer func() string) string {
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + `
			where source_block.node_id = ` + id + itemAccess(kind, "source_item", viewer) + ` offset 0)`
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
			and (source_node.project_key is not null or coalesce(cardinality(source_node.parties), 0) > 0
				or not exists (` + CurrentFarEndSQL(`source_node.kind`, `source_node.id`, graphstore.TuplePartOf) + `)
				or ` + access.EveryProjectClause(viewer()) + `) offset 0)`
	}
}

// StandingReadableSQL is true where the reader whose viewer argument viewerParam binds (ViewerArg)
// may read the node of the standing kind at idExpr: the store's rule for the node's own row passes
// (storeSourceReadable), and so does the rule of the node at the foot of its placements, below each
// lens, finding and risk it stands on through its current part_of tuples. A foot of a kind the
// registry holds no rule for passes, as VisibleEnd passes one, except a requirement or a check of a
// conversation tree, which is held to its project. A node with no foot is held to its own row.
func StandingReadableSQL(kind, idExpr, viewerParam string) string {
	viewer := func() string { return viewerParam }
	foot := graphstore.AddressKindSQL(`standing_foot.kind`, `standing_foot.id`)
	return `(` + storeSourceReadable(kind)(idExpr, false, viewer) + ` and not exists (` +
		standingWalkSQL(`standing_foot`, `'`+StoredKindOf(kind)+`'`, idExpr, nil) + `
		select 1 from standing_foot
		where ` + foot + ` not in (` + store.QuoteLiterals(standingKinds) + `)
			and not ` + footReadable(foot, `standing_foot.id`, viewer) + `))`
}

func footReadable(kindExpr, idExpr string, viewer func() string) string {
	var sql strings.Builder
	sql.WriteString(`(case ` + kindExpr)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + rule(idExpr, true, viewer))
		}
	}
	for _, kind := range []string{graphstore.KindRequirement, graphstore.KindCheck} {
		sql.WriteString(`
			when '` + kind + `' then exists (select 1 from graph_nodes foot_node
				where foot_node.kind = '` + kind + `' and foot_node.id = ` + idExpr + `
				and ` + access.ProjectClause("foot_node.project_key", viewer()) + ` offset 0)`)
	}
	sql.WriteString(`
			else true end)`)
	return sql.String()
}
