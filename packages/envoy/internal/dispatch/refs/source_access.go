package refs

import (
	"slices"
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

func blockEndReadable(kindExpr, idExpr, seen string, byRefKey bool, viewer func() string) string {
	return `(` + kindExpr + ` <> '` + BlockNodeKind + `' or ` + blockSourceReadable(idExpr, seen, byRefKey, viewer) + `)`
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
	if err != nil {
		return "", err
	}
	return heldAccessFor(viewer, kind, idExpr, seen, byRefKey), nil
}

func heldAccessFor(viewer func() string, kind, idExpr, seen string, byRefKey bool) string {
	if viewer == nil && kind != graphstore.KindPage {
		return ""
	}
	rule := nodeRegistry[kind].access(idExpr, seen, byRefKey, viewer)
	if rule == everyRowTrue {
		return ""
	}
	return ` and ` + rule
}

func everyReader(string, string, bool, func() string) string { return everyRowTrue }

func issueSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return access.IssueProjectClause(id, viewer())
}

func artifactSourceReadable(id, _ string, byRefKey bool, viewer func() string) string {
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
	if viewer == nil {
		return `(` + noDocumentReservedFrom(seen) + ` or (` + rule + `))`
	}
	return `(` + rule + `)`
}

func documentReadable(alias, seen string, viewer func() string) string {
	rule := documentBlockVisible(alias+`.ref_key`, seen)
	if viewer != nil {
		rule = access.DocumentClause(alias, viewer()) + ` and ` + rule
	}
	return rule
}

func componentSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
}

func personSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return access.PersonClause(id, viewer())
}

func sessionSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return access.SessionClause(id, viewer())
}

func roleSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return access.RoleClause(id, viewer())
}

func pageSourceReadable(id, seen string, _ bool, viewer func() string) string {
	role, session := graphstore.RolePageID(""), graphstore.SessionPageID("")
	return `(case when starts_with(` + id + `, '` + role + `') then ` + pageSubjectReadable(graphstore.KindRole, pageSubject(id, role), seen, viewer) + `
			when starts_with(` + id + `, '` + session + `') then ` + pageSubjectReadable(graphstore.KindSession, pageSubject(id, session), seen, viewer) + `
			else false end)`
}

func pageSubjectReadable(kind, subject, seen string, viewer func() string) string {
	return `(` + VisibleKind(kind, subject, seen) + heldAccessFor(viewer, kind, subject, seen, false) + `)`
}

func pageSubject(id, prefix string) string {
	return `substr(` + id + `, ` + strconv.Itoa(len(prefix)+1) + `)`
}

func resultSourceReadable(id, _ string, _ bool, viewer func() string) string {
	return `exists (select 1 from check_results source_result where source_result.id = ` + store.CastableUUID(id) +
		` and ` + access.ResultClause("source_result", viewer()) + ` offset 0)`
}

func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, _ string, _ bool, viewer func() string) string {
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) +
			` and ` + rule + ` offset 0)`
	}
}

func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, seen string, _ bool, viewer func() string) string {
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
	return func(id, _ string, _ bool, viewer func() string) string {
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and ` + access.StoreNodeClause("source_node.project_key", "source_node.parties", viewer()) + ` offset 0)`
	}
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
	return `(case when e.artifact_ids is null then ` + resolved + ` else ` +
		linkWritten("e", `(`+written+` or (`+resolved+` and `+readable+`))`) + ` end)`
}

func referencedByResultTest(func() string, string, func() string) string { return `false` }

func accessOf(kind, seen string, viewer func() string) string {
	return heldAccessFor(viewer, kind, "e.other_id", seen, false)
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
