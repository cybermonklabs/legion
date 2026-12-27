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
		owners, rule := itemAccess(kind, "source_item", viewer)
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) + rule + ` offset 0)`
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
	switch {
	case viewer == nil:
		return "", ""
	case kind == ItemMessage:
		return "", ` and ` + access.MessageClause(alias, viewer())
	}
	return ` left join issues owner_issue on owner_issue.key = ` + alias + `.issue_key
			left join artifacts owner_document on owner_document.id = ` + alias + `.artifact_id`,
		` and ` + access.OwnedRowClause(`coalesce(owner_issue.project_key, owner_document.project_key)`, `owner_document.session_id`, viewer())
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

type sourceNodeTest func(own func() string, seen string, viewer func() string) string

func referencedByIssueTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from issues x where x.key = e.other_id)` + accessOf(graphstore.KindIssue, viewer)
}

func referencedByArtifactTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from artifacts x where x.id::text = e.other_id` + documentAccess("x", viewer) + ` offset 0)`
}

func referencedByComponentTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from components x where x.project_key || '/' || x.id = e.other_id)` + accessOf("component", viewer)
}

func referencedByBlockTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from document_blocks x join artifacts source_document on source_document.id = x.artifact_id
			where x.node_id = e.other_id
			and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = x.artifact_id and deletion.deleted_at is not null)` +
		documentAccess("source_document", viewer) + ` offset 0)`
}

func citesNoIssue(func() string, string, func() string) string { return `false` }

func accessOf(kind string, viewer func() string) string {
	return heldAccessFor(viewer, kind, "e.other_id", false)
}

func referencedByItemTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, _ string, viewer func() string) string {
		owners, rule := itemAccess(kind, "x", viewer)
		test := `exists (select 1 from ` + tables.items + ` x` + owners + ` where x.id::text = e.other_id`
		if issue := own(); issue != "" {
			test += ` and x.issue_key is distinct from ` + issue
		}
		return test + rule + ` offset 0)`
	}
}

func referencedByItemBlockTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, _ string, viewer func() string) string {
		where := ""
		if kind == ItemMessage {
			where = ` and t.issue_key is not null`
		}
		if issue := own(); issue != "" {
			where += ` and t.issue_key is distinct from ` + issue
		}
		owners, rule := itemAccess(kind, "t", viewer)
		return `exists (select 1 from ` + tables.blocks + ` x join ` + tables.items + ` t on t.id = x.` + tables.item + owners +
			` where x.node_id = e.other_id and x.position is not null` + where + rule + ` offset 0)`
	}
}

func referencedByStoreNodeTest(kind string) sourceNodeTest {
	return func(_ func() string, seen string, viewer func() string) string {
		test := `exists (select 1 from graph_nodes x where x.kind = '` + StoredKindOf(kind) + `' and x.id = e.other_id and x.state <> '` +
			graphstore.StateGone + `'`
		if kind == graphstore.KindLensBlock {
			test += ` and ` + graphstore.FindingIDSQL(`x.id`)
		}
		if !gateKeeps(kind) {
			test += ` and ` + VisibleKindRow(kind, "x", seen)
		}
		return test + `)` + accessOf(kind, viewer)
	}
}
