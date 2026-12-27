package refs

import (
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func sourceReadable(kindExpr, idExpr, seen string, viewer func() string) string {
	var sql strings.Builder
	sql.WriteString(`(case ` + kindExpr)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + rule(idExpr, seen, viewer))
		}
	}
	sql.WriteString(`
			else false end)`)
	return sql.String()
}

func edgeSourceReadable(row, seen string, viewer func() string) string {
	return sourceReadable(row+`.other_kind`, row+`.other_id`, seen, viewer)
}

type sourceAccessRule func(id, seen string, viewer func() string) string

const everyRowTrue = `true`

func readerArgument(bind func(any) string, viewer model.Viewer) func() string {
	if viewer.All {
		return nil
	}
	placeholder := ""
	return func() string {
		if placeholder == "" {
			placeholder = bind(access.VisibilityArgument(viewer))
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

func readerRule(rule func(id, viewer string) string) sourceAccessRule {
	return func(id, _ string, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		return rule(id, viewer())
	}
}

var (
	issueSourceReadable    = readerRule(access.IssueProjectClause)
	personSourceReadable   = readerRule(access.PersonClause)
	sessionSourceReadable  = readerRule(access.SessionClause)
	roleSourceReadable     = readerRule(access.RoleClause)
	artifactSourceReadable = readerRule(func(id, viewer string) string {
		return `exists (select 1 from artifacts source_document where source_document.id = ` + store.CastableUUID(id) +
			` and ` + access.DocumentClause("source_document", viewer) + ` offset 0)`
	})
	componentSourceReadable = readerRule(func(id, viewer string) string {
		return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer) + ` offset 0)`
	})
	readableBlock = readerRule(func(id, viewer string) string {
		return `(not exists (select 1 from document_blocks addressed_block where addressed_block.node_id = ` + id + `)
		or exists (select 1 from document_blocks readable_block where readable_block.node_id = ` + id + `
			and exists (select 1 from artifacts block_document where block_document.id = readable_block.artifact_id
				and ` + access.DocumentClause("block_document", viewer) + ` offset 0)))`
	})
)

func pageSourceReadable(id, seen string, viewer func() string) string {
	role, session := graphstore.RolePageID(""), graphstore.SessionPageID("")
	unnamed := `false`
	if viewer == nil {
		unnamed = everyRowTrue
	}
	return `(case when starts_with(` + id + `, '` + role + `') then ` + pageSubjectReadable(graphstore.KindRole, pageSubject(id, role), seen, viewer) + `
			when starts_with(` + id + `, '` + session + `') then ` + pageSubjectReadable(graphstore.KindSession, pageSubject(id, session), seen, viewer) + `
			else ` + unnamed + ` end)`
}

func pageSubjectReadable(kind, subject, seen string, viewer func() string) string {
	return nodeRegistry[kind].access(subject, seen, viewer) + ` and ` + VisibleKind(kind, subject, seen)
}

func pageSubject(id, prefix string) string {
	return `substr(` + id + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

func resultSourceReadable(string, string, func() string) string { return `false` }

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return readerRule(func(id, viewer string) string {
		owners, rule := itemReadable(kind, "source_item", viewer)
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) +
			` and ` + rule + ` offset 0)`
	})
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return readerRule(func(id, viewer string) string {
		owners, rule := itemReadable(kind, "source_item", viewer)
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + ` and ` + rule + ` offset 0)`
	})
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
	return readerRule(func(id, viewer string) string {
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and (source_node.project_key is null or ` + access.ProjectClause("source_node.project_key", viewer) + `) offset 0)`
	})
}

type sourceNodeTest func(own func() string, seen string, viewer func() string) string

func referencedByIssueTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from issues x where x.key = e.other_id)` + accessOf(graphstore.KindIssue, seen, viewer)
}

func referencedByArtifactTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from artifacts x where x.id::text = e.other_id` + documentAccess("x", viewer) + `)`
}

func referencedByBlockTest(_ func() string, _ string, viewer func() string) string {
	return `exists (select 1 from document_blocks x join artifacts source_document on source_document.id = x.artifact_id
			where x.node_id = e.other_id and ` + loaderAdmits("x", "source_document", "e.other_id") + documentAccess("source_document", viewer) + `)`
}

func loaderAdmits(block, document, address string) string {
	return `not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = ` + block + `.artifact_id and deletion.deleted_at is not null)
			and ` + document + `.ref_key = split_part(` + address + `, '#', 1)`
}

func referencedByResultTest(func() string, string, func() string) string { return `false` }

func accessOf(kind, seen string, viewer func() string) string {
	return ` and ` + nodeRegistry[kind].access("e.other_id", seen, viewer)
}

func documentAccess(alias string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + access.DocumentClause(alias, viewer()) + ` offset 0`
}

func referencedByItemTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, _ string, viewer func() string) string {
		owners, rule := "", ""
		if viewer != nil {
			owners, rule = itemReadable(kind, "x", viewer())
			rule = ` and ` + rule + ` offset 0`
		}
		test := `exists (select 1 from ` + tables.items + ` x` + owners + ` where x.id::text = e.other_id`
		if issue := own(); issue != "" {
			test += ` and x.issue_key is distinct from ` + issue
		}
		return test + rule + `)`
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
		owners, rule := "", ""
		if viewer != nil {
			owners, rule = itemReadable(kind, "t", viewer())
			rule = ` and ` + rule
		}
		return `exists (select 1 from ` + tables.blocks + ` x join ` + tables.items + ` t on t.id = x.` + tables.item + owners +
			` where x.node_id = e.other_id and x.position is not null` + where + rule + ` offset 0)`
	}
}

func referencedByStoreNodeTest(kind string) sourceNodeTest {
	return func(_ func() string, seen string, viewer func() string) string {
		return `exists (select 1 from graph_nodes x where x.kind = '` + StoredKindOf(kind) + `' and x.id = e.other_id and x.state <> '` +
			graphstore.StateGone + `')` + accessOf(kind, seen, viewer)
	}
}
