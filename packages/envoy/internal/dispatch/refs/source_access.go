package refs

import (
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func sourceReadable(kindExpr, idExpr, seen string, viewer func() string) string {
	return sourceCase(kindExpr, func(_ string, rule sourceAccessRule) string { return rule(idExpr, seen, viewer) })
}

func nodeReadable(kindExpr, idExpr, seen string, viewer func() string) string {
	return `(` + sourceReadable(graphstore.AddressKindSQL(kindExpr, idExpr), idExpr, seen, viewer) + ` and ` +
		VisibleEnd(AnyKind, kindExpr, idExpr, false, seen) + `)`
}

func edgeSourceReadable(row, block, seen string, viewer func() string) string {
	return sourceCase(row+`.other_kind`, func(kind string, rule sourceAccessRule) string {
		if kind == BlockNodeKind {
			return block
		}
		return rule(row+`.other_id`, seen, viewer)
	})
}

func sourceCase(kindExpr string, readable func(kind string, rule sourceAccessRule) string) string {
	var sql strings.Builder
	sql.WriteString(`(case ` + kindExpr)
	for _, kind := range VisibilityKinds() {
		if rule := nodeRegistry[kind].access; rule != nil {
			sql.WriteString(`
			when '` + kind + `' then ` + readable(kind, rule))
		}
	}
	sql.WriteString(`
			else false end)`)
	return sql.String()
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
)

func placedBlockReadable(id, seen string, viewer func() string) string {
	rule := `coalesce(
			(select bool_or(` + documentReadable("source_document", seen, viewer) + `) from ` + blocksHeldAt("source_block", id) + `
				join artifacts source_document on source_document.id = source_block.artifact_id),
			(select ` + documentReadable("named_document", seen, viewer) + ` from artifacts named_document
				where named_document.ref_key = split_part(` + id + `, '#', 1)),
			true)
		or exists (select 1 from artifacts named_document
			where named_document.ref_key = split_part(` + id + `, '#', 1)
				and ` + documentReadable("named_document", seen, viewer) + `
				and ` + removedBlockPinSQL("named_document.id", `substr(`+id+`, length(named_document.ref_key) + 2)`) + ` is not null)`
	return `(` + rule + `)`
}

func documentReadable(alias, seen string, viewer func() string) string {
	rule := VisibleKind(graphstore.KindArtifact, alias+`.ref_key`, seen)
	if viewer != nil {
		rule = access.DocumentClause(alias, viewer()) + ` and ` + rule
	}
	return rule
}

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

func resultSourceReadable(id, _ string, viewer func() string) string {
	rule := everyRowTrue
	if viewer != nil {
		rule = access.ResultClause("source_result", viewer())
	}
	return `exists (select 1 from check_results source_result where source_result.id = ` + store.CastableUUID(id) + ` and ` + rule + ` offset 0)`
}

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
	return func(id, seen string, viewer func() string) string {
		owners, rule := itemRule(kind, "source_item", seen, viewer)
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + ` and ` + rule + ` offset 0)`
	}
}

func itemRule(kind ItemKind, item, seen string, viewer func() string) (owners, rule string) {
	rule = itemVisible(kind, item, seen)
	if viewer != nil {
		var readable string
		owners, readable = itemReadable(kind, item, viewer())
		rule = readable + ` and ` + rule
	}
	return owners, rule
}

func itemVisible(kind ItemKind, item, seen string) string {
	return VisibleKind(string(kind), item+`.id::text`, seen)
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
	return `exists (select 1 from issues x where x.key = e.other_id` + loaderVisible(graphstore.KindIssue, "x.key", seen) + `)` +
		accessOf(graphstore.KindIssue, seen, viewer)
}

func referencedByArtifactTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from artifacts x where x.id::text = e.other_id` + loaderVisible(graphstore.KindArtifact, "x.ref_key", seen) +
		documentAccess("x", viewer) + `)`
}

func referencedByComponentTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from components x where x.project_key || '/' || x.id = e.other_id` +
		loaderVisible("component", "x.project_key || '/' || x.id", seen) + `)` + accessOf("component", seen, viewer)
}

func referencedByBlockTest(_ func() string, seen string, viewer func() string) string {
	shown := func(block, document string) string {
		return block + `.node_id = e.other_id and ` + loaderAdmits(block, document, `e.other_id`, `(select blocks from block_scope) = 1`,
			`(select documents from block_scope)::text[]`) + ` and ` + documentBlockReadable(block, seen, viewer)
	}
	written := `exists (select 1 from document_blocks written_block
			join artifacts written_document on written_document.id = written_block.artifact_id
			where written_block.artifact_id = row_writer.artifact_id and written_block.block_id = row_writer.block_id
			and ` + shown("written_block", "written_document") + `)`
	resolved := `exists (select 1 from document_blocks x join artifacts source_document on source_document.id = x.artifact_id
			where ` + shown("x", "source_document") + ` offset 0)`
	readable := writtenBlockReadable(`row_writer.artifact_id`, `row_writer.block_id`, seen, viewer)
	return linkWritten("e", `(`+written+` or (`+resolved+` and `+readable+`))`)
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

func loaderVisible(kind, address, seen string) string {
	if endGateKeeps(kind) {
		return ""
	}
	return ` and ` + unhiddenKind(kind, address, seen)
}

func endGateKeeps(kind string) bool {
	if !rowAloneRefuses(kind) {
		return true
	}
	admitted, _ := storeAdmitsAuthor()
	return slices.Contains(admitted, kind)
}

func referencedByItemTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, seen string, viewer func() string) string {
		owners, rule := "", ""
		if viewer != nil {
			owners, rule = itemReadable(kind, "x", viewer())
			rule = ` and ` + rule + ` offset 0`
		}
		test := `exists (select 1 from ` + tables.items + ` x` + owners + ` where x.id::text = e.other_id` + loaderVisible(string(kind), "x.id::text", seen)
		if issue := own(); issue != "" {
			test += ` and x.issue_key is distinct from ` + issue
		}
		return test + rule + `)`
	}
}

func referencedByItemBlockTest(kind ItemKind) sourceNodeTest {
	tables, _ := kind.tables()
	return func(own func() string, seen string, viewer func() string) string {
		where := ""
		if kind == ItemMessage {
			where = ` and t.issue_key is not null`
		}
		if issue := own(); issue != "" {
			where += ` and t.issue_key is distinct from ` + issue
		}
		owners, rule := itemRule(kind, "t", seen, viewer)
		return `exists (select 1 from ` + tables.blocks + ` x join ` + tables.items + ` t on t.id = x.` + tables.item + owners +
			` where x.node_id = e.other_id and x.position is not null` + where + loaderVisible(kind.BlockKind(), "x.node_id", seen) +
			` and ` + rule + ` offset 0)`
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
		return test + `)` + accessOf(kind, seen, viewer)
	}
}
