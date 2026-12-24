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

func sourceReadable(kindExpr, idExpr, seen string, byRefKey bool, viewer func() string) string {
	var sql strings.Builder
	sql.WriteString(`(case ` + kindExpr)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + rule(idExpr, seen, byRefKey, viewer))
		}
	}
	sql.WriteString(`
			else false end)`)
	return sql.String()
}

type sourceAccessRule func(id, seen string, byRefKey bool, viewer func() string) string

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

func heldAccess(args *[]any, who model.Actor, kind, idExpr, seen string, byRefKey bool) (string, error) {
	viewer, err := readerArgument(binder(args), who)
	if err != nil || viewer == nil {
		return "", err
	}
	rule := nodeRegistry[kind].access(idExpr, seen, byRefKey, viewer)
	if rule == everyRowTrue {
		return "", nil
	}
	return ` and ` + rule, nil
}

func everyReader(string, string, bool, func() string) string { return everyRowTrue }

func issueSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.IssueProjectClause(id, viewer())
}

func artifactSourceReadable(id, _ string, byRefKey bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	named := `source_document.id = ` + store.CastableUUID(id)
	if byRefKey {
		named = `source_document.ref_key = ` + id
	}
	return `exists (select 1 from artifacts source_document where ` + named +
		` and ` + access.DocumentClause("source_document", viewer()) + ` offset 0)`
}

func blockSourceReadable(id, seen string, _ bool, viewer func() string) string {
	rule := `coalesce(
			(select bool_and(` + documentReadable("source_document", seen, viewer) + `) from document_blocks source_block
				join artifacts source_document on source_document.id = source_block.artifact_id
				where source_block.node_id = ` + id + `),
			(select ` + documentReadable("named_document", seen, viewer) + ` from artifacts named_document
				where named_document.ref_key = split_part(` + id + `, '#', 1)),
			true)`
	if viewer == nil {
		return `(` + noDocumentReservedFrom(seen) + ` or ` + rule + `)`
	}
	return rule
}

func documentReadable(alias, seen string, viewer func() string) string {
	rule := documentBlockVisible(alias+`.ref_key`, seen)
	if viewer != nil {
		rule = access.DocumentClause(alias, viewer()) + ` and ` + rule
	}
	return rule
}

func componentSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
}

func personSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.PersonClause(id, viewer())
}

func sessionSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.SessionClause(id, viewer())
}

func roleSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.RoleClause(id, viewer())
}

func pageSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	role, session := graphstore.RolePageID(""), graphstore.SessionPageID("")
	return `(case when starts_with(` + id + `, '` + role + `') then ` + access.RoleClause(pageSubject(id, role), viewer()) + `
			when starts_with(` + id + `, '` + session + `') then ` + access.SessionClause(pageSubject(id, session), viewer()) + `
			else false end)`
}

func pageSubject(id, prefix string) string {
	return `substr(` + id + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

func resultSourceReadable(id, _ string, _ bool, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return `exists (select 1 from check_results source_result where source_result.id = ` + store.CastableUUID(id) +
		` and ` + access.ResultClause("source_result", viewer()) + ` offset 0)`
}

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, _ string, _ bool, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) +
			` and ` + rule + ` offset 0)`
	}
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, _ string, _ bool, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + ` and ` + rule + ` offset 0)`
	}
}

func itemReadable(kind ItemKind, alias, viewer string) (owners, rule string) {
	if kind == ItemMessage {
		return "", access.MessageClause(alias, viewer)
	}
	return ` left join issues owner_issue on owner_issue.key = ` + alias + `.issue_key
			left join artifacts owner_document on owner_document.id = ` + alias + `.artifact_id`,
		access.OwnedRowClause(`coalesce(owner_issue.project_key, owner_document.project_key)`, `owner_document.session_id`, viewer)
}

func storeSourceReadable(kind string) sourceAccessRule {
	return func(id, _ string, _ bool, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and ` + access.StoreNodeClause("source_node.project_key", "source_node.parties", viewer()) + ` offset 0)`
	}
}
