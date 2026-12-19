package refs

import (
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// sourceReadable is the SQL that is true of an edge's source, whose kind is kindExpr and whose id,
// as the from side of an edge spells it (edgeFrom), is idExpr, when the viewer bound at
// viewerParam (access.VisibilityArgument) may read the project or the conversation the source
// belongs to, or the person, the session or the role it is: the rule of the paged Referenced by
// list's rows and its footnoted documents (Query.viewer). It is a case over the kind, each arm one
// of access's own clauses over the row the id names (sourceAccess), so the rule of who reads a
// project, a conversation, a person, a session and a role has one home, access.go and items.go; a
// kind with no arm is no source any reader reads. The count holds each counted kind's source to the
// same clauses inside its test of that kind (countedRows.condition), over the row the test reads.
//
// It is not the graph's visibility rule (visibility.go), which the read binds beside it and which
// says whether a node is reserved for its author. Nor is it a test of graph_nodes.project_key
// alone: the store names no project on an item's block (graphcensus' projectKinds), and an item of
// no project is read through the party rule of its conversation (access.PartyClause), which
// refuses some conversations to a viewer who sees every project, so no arm is skipped for such a
// viewer either.
func sourceReadable(kindExpr, idExpr, viewerParam string) string {
	var sql strings.Builder
	sql.WriteString(`(case ` + kindExpr)
	viewer := func() string { return viewerParam }
	for _, kind := range slices.Sorted(maps.Keys(sourceAccess)) {
		sql.WriteString(`
			when '` + kind + `' then ` + sourceAccess[kind](idExpr, viewer))
	}
	sql.WriteString(`
			else false end)`)
	return sql.String()
}

// sourceAccess is, for each source kind nodeRegistry resolves, the test of sourceReadable over the
// source whose id is id, for the viewer whose placeholder viewer answers, which a test calls only
// where it writes the viewer, since a statement binds the viewer's argument only where a test reads
// it (countedRows.condition). Each probe is an exists by its row's key,
// ended by `offset 0` so it stays a probe of that key for each row, as
// access.HiddenPrivateProjectClause writes one: a uuid through store.CastableUUID, which answers
// null rather than failing the statement on an id no uuid spells, and a block by its node_id,
// which each blocks table indexes by hash.
var sourceAccess = map[string]func(id string, viewer func() string) string{
	// The issue's own project.
	graphstore.KindIssue: func(id string, viewer func() string) string { return access.IssueProjectClause(id, viewer()) },
	// A document of an issue or of a project, or a file of an agent's conversation.
	graphstore.KindArtifact: func(id string, viewer func() string) string {
		return `exists (select 1 from artifacts source_document where source_document.id = ` + store.CastableUUID(id) +
			` and ` + access.DocumentClause("source_document", viewer()) + ` offset 0)`
	},
	BlockNodeKind: func(id string, viewer func() string) string {
		return `exists (select 1 from document_blocks source_block
			join artifacts source_document on source_document.id = source_block.artifact_id
			where source_block.node_id = ` + id + ` and ` + access.DocumentClause("source_document", viewer()) + ` offset 0)`
	},
	string(ItemAsk):     itemSourceReadable(ItemAsk),
	string(ItemComment): itemSourceReadable(ItemComment),
	string(ItemMessage): itemSourceReadable(ItemMessage),
	// A block of an item follows its item.
	ItemAsk.BlockKind():     itemBlockSourceReadable(ItemAsk),
	ItemComment.BlockKind(): itemBlockSourceReadable(ItemComment),
	ItemMessage.BlockKind(): itemBlockSourceReadable(ItemMessage),
	"component": func(id string, viewer func() string) string {
		return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
	},
	// The kinds the store holds alone: the project their own row names, if any.
	graphstore.KindLens:        storeSourceReadable(graphstore.KindLens),
	graphstore.KindLensBlock:   storeSourceReadable(graphstore.KindLensBlock),
	graphstore.KindLensKind:    storeSourceReadable(graphstore.KindLensKind),
	graphstore.KindConstraint:  storeSourceReadable(graphstore.KindConstraint),
	graphstore.KindRisk:        storeSourceReadable(graphstore.KindRisk),
	graphstore.KindInteraction: storeSourceReadable(graphstore.KindInteraction),
	// A person, a session and a role belong to no project and no conversation: access's own rule
	// of each.
	graphstore.KindPerson:  func(id string, viewer func() string) string { return access.PersonClause(id, viewer()) },
	graphstore.KindSession: func(id string, viewer func() string) string { return access.SessionClause(id, viewer()) },
	graphstore.KindRole:    func(id string, viewer func() string) string { return access.RoleClause(id, viewer()) },
	// A page belongs to no project and no conversation, and the graph's visibility rule already
	// holds it.
	graphstore.KindPage: func(string, func() string) string { return `true` },
	// The whole read resolves no result for a source (loadResultNodes answers one only for a read
	// that opts in), so a result is no row of either read.
	ResultNodeKind: func(string, func() string) string { return `false` },
}

// itemSourceReadable is the test of an ask, a comment or a message by its uuid: an ask or a
// comment through its owner, its issue's project or its document's, else the party rule of the
// conversation file it sits on (access.ItemOwnerClause; an ask on a project document's block
// carries that document as its owner, asks_one_owner), and a message through its issue's project,
// else the party rule of its conversation (access.MessageClause).
func itemSourceReadable(kind ItemKind) func(id string, viewer func() string) string {
	tables, _ := kind.tables()
	return func(id string, viewer func() string) string {
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) +
			` and ` + rule + ` offset 0)`
	}
}

// itemBlockSourceReadable is the test of a block of an item of kind by its node id: its item's.
func itemBlockSourceReadable(kind ItemKind) func(id string, viewer func() string) string {
	tables, _ := kind.tables()
	return func(id string, viewer func() string) string {
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + ` and ` + rule + ` offset 0)`
	}
}

// itemReadable is access's clause over the item row aliased alias, and the joins it reads, to add
// to the from list beside that row: an ask's or a comment's issue and document, each joined once,
// which access.OwnedRowClause takes as access.ItemOwnerClause reads them (ItemOwnerClause reads
// the issue twice, once to test its project for null and once to test it), and none for a
// message, whose clause reads its own row.
func itemReadable(kind ItemKind, alias, viewer string) (owners, rule string) {
	if kind == ItemMessage {
		return "", access.MessageClause(alias, viewer)
	}
	return ` left join issues owner_issue on owner_issue.key = ` + alias + `.issue_key
			left join artifacts owner_document on owner_document.id = ` + alias + `.artifact_id`,
		access.OwnedRowClause(`coalesce(owner_issue.project_key, owner_document.project_key)`, `owner_document.session_id`, viewer)
}

// storeSourceReadable is the test of a node the store holds alone, by its row under the kind the
// store keys it by (StoredKindOf: a finding of a lens is a block there): no project, or one the
// viewer sees.
func storeSourceReadable(kind string) func(id string, viewer func() string) string {
	return func(id string, viewer func() string) string {
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and (source_node.project_key is null or ` + access.ProjectClause("source_node.project_key", viewer()) + `) offset 0)`
	}
}
