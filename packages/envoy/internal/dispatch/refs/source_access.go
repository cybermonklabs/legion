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

// sourceReadable is the SQL that is true of an edge's source, whose kind is kindExpr and whose id,
// as the from side of an edge spells it (edgeFrom), is idExpr, when the reader may read it: the
// rule of the paged Referenced by list's rows, its footnoted documents and the nodes a page names
// (Query.viewer, withholdUnreadNames). It is a case over the kind, each arm the kind's rule
// (nodeKind.access), and a kind with no arm is no source any reader reads. The count holds each
// counted kind's source to the same rules inside its test of that kind (countedRows.condition).
// viewer answers the placeholder of the reader's access argument (access.VisibilityArgument), or
// is nil for a reader who sees every row, whom a rule holds only to the reservations it reads.
//
// A rule reads access's own clauses over the row the id names, so the rule of who reads a
// project, a conversation, a person, a session and a role has one home, access.go and items.go;
// an item of no project is read through the party rule of its conversation (access.PartyClause),
// which refuses some conversations to a viewer who sees every project. Beside them a rule holds a
// source to the reservation of what owns it, which the graph's visibility rule (visibility.go),
// bound over the source itself, does not read: a document's block to its document's
// (documentReadable) and an item's block to its item's (itemVisible), for the credential bound at
// seen.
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

// sourceAccessRule is the rule of a source kind nodeRegistry resolves (nodeKind.access): the test
// of sourceReadable over the source whose id is id, for the reader whose access argument's
// placeholder viewer answers (nil for a reader who sees every row, for whom only the reservations
// the rule reads hold), and the credential whose visibility argument seen names. A rule calls
// viewer only where it writes the argument, since a statement binds it only where a test reads it
// (countedRows.condition). Each probe is an exists by its row's key, ended by `offset 0` so it
// stays a probe of that key for each row, as access.HiddenPrivateProjectClause writes one: a uuid
// through store.CastableUUID, which answers null rather than failing the statement on an id no
// uuid spells, and a block by its node_id, which each blocks table indexes by hash.
type sourceAccessRule func(id, seen string, viewer func() string) string

// everyRowTrue is the rule a kind with no reservation of an owner renders for a reader who sees
// every row.
const everyRowTrue = `true`

// readerArgument answers the placeholder of viewer's access argument, which bind binds the first
// time a rule asks for it, or nil for a reader who sees every row.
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

// binder binds each value it is given as the next parameter of args and answers its placeholder.
func binder(args *[]any) func(any) string {
	return func(value any) string {
		*args = append(*args, value)
		return "$" + strconv.Itoa(len(*args))
	}
}

// issueSourceReadable is the rule of an issue: its own project.
func issueSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.IssueProjectClause(id, viewer())
}

// artifactSourceReadable is the rule of a document of an issue or of a project, or of a file of an
// agent's conversation.
func artifactSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return `exists (select 1 from artifacts source_document where source_document.id = ` + store.CastableUUID(id) +
		` and ` + access.DocumentClause("source_document", viewer()) + ` offset 0)`
}

// blockSourceReadable is the rule of a document's block: its document's, and its document's own
// reservation (documentReadable).
func blockSourceReadable(id, seen string, viewer func() string) string {
	return `exists (select 1 from document_blocks source_block
			join artifacts source_document on source_document.id = source_block.artifact_id
			where source_block.node_id = ` + id + ` and ` + documentReadable("source_document", seen, viewer) + ` offset 0)`
}

// documentReadable is the rule of the document the artifacts row alias names, as what owns a
// block: access's clause over it for the reader whose argument's placeholder viewer answers, and
// for every reader the document's own reservation, the graph's visibility rule over its node (a
// document is keyed in the store by its ref_key).
func documentReadable(alias, seen string, viewer func() string) string {
	rule := VisibleKind(graphstore.KindArtifact, alias+`.ref_key`, seen)
	if viewer != nil {
		rule = access.DocumentClause(alias, viewer()) + ` and ` + rule
	}
	return rule
}

// componentSourceReadable is the rule of a component: its project.
func componentSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return `exists (select 1 from components source_component
			where source_component.project_key = split_part(` + id + `, '/', 1)
			and source_component.project_key || '/' || source_component.id = ` + id + `
			and ` + access.ProjectClause("source_component.project_key", viewer()) + ` offset 0)`
}

// personSourceReadable is access's own rule of a person, who belongs to no project and no
// conversation.
func personSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.PersonClause(id, viewer())
}

// sessionSourceReadable is access's own rule of a session, which belongs to no project and no
// conversation.
func sessionSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.SessionClause(id, viewer())
}

// roleSourceReadable is access's own rule of a role, which belongs to no project and no
// conversation.
func roleSourceReadable(id, _ string, viewer func() string) string {
	if viewer == nil {
		return everyRowTrue
	}
	return access.RoleClause(id, viewer())
}

// pageSourceReadable is the rule of a page, which belongs to no project and no conversation, and
// which the graph's visibility rule already holds.
func pageSourceReadable(string, string, func() string) string { return everyRowTrue }

// resultSourceReadable is the rule of a result, which no reader reads: the whole read resolves no
// result for a source (loadResultNodes answers one only for a read that opts in), so a result is no
// row of either read.
func resultSourceReadable(string, string, func() string) string { return `false` }

// itemSourceReadable is the test of an ask, a comment or a message by its uuid: an ask or a
// comment through its owner, its issue's project or its document's, else the party rule of the
// conversation file it sits on (access.ItemOwnerClause; an ask on a project document's block
// carries that document as its owner, asks_one_owner), and a message through its issue's project,
// else the party rule of its conversation (access.MessageClause).
func itemSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, _ string, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		owners, rule := itemReadable(kind, "source_item", viewer())
		return `exists (select 1 from ` + tables.items + ` source_item` + owners + ` where source_item.id = ` + store.CastableUUID(id) +
			` and ` + rule + ` offset 0)`
	}
}

// itemBlockSourceReadable is the test of a block of an item of kind by its node id: its item's
// rule, and its item's own reservation (itemVisible) for every reader.
func itemBlockSourceReadable(kind ItemKind) sourceAccessRule {
	tables, _ := kind.tables()
	return func(id, seen string, viewer func() string) string {
		owners, rule := itemRule(kind, "source_item", seen, viewer)
		return `exists (select 1 from ` + tables.blocks + ` source_block
			join ` + tables.items + ` source_item on source_item.id = source_block.` + tables.item + owners + `
			where source_block.node_id = ` + id + ` and ` + rule + ` offset 0)`
	}
}

// itemRule is the rule of the item of kind aliased item, as what owns a block, and the joins it
// reads: access's clause for the reader whose argument's placeholder viewer answers (itemReadable)
// and for every reader the item's own reservation (itemVisible).
func itemRule(kind ItemKind, item, seen string, viewer func() string) (owners, rule string) {
	rule = itemVisible(kind, item, seen)
	if viewer != nil {
		var readable string
		owners, readable = itemReadable(kind, item, viewer())
		rule = readable + ` and ` + rule
	}
	return owners, rule
}

// itemVisible is the graph's visibility rule of the item of kind aliased item, for the credential
// whose visibility argument seen names: a block of an item is held to its item's reservation, as
// CurrentItemBlock holds it, since no writer makes a node of an item block's own kind, whose test
// always passes.
func itemVisible(kind ItemKind, item, seen string) string {
	return VisibleKind(string(kind), item+`.id::text`, seen)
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
func storeSourceReadable(kind string) sourceAccessRule {
	return func(id, _ string, viewer func() string) string {
		if viewer == nil {
			return everyRowTrue
		}
		return `exists (select 1 from graph_nodes source_node
			where source_node.kind = '` + StoredKindOf(kind) + `' and source_node.id = ` + id + `
			and (source_node.project_key is null or ` + access.ProjectClause("source_node.project_key", viewer()) + `) offset 0)`
	}
}

// sourceNodeTest is the test of a source kind nodeRegistry resolves (nodeKind.countTest) that its
// loader answers a node for a row's source, e.other_id, for the credential bound at seen: an exists
// over the kind's own table by the conditions the loader reads its rows by (resolveNodesWith), and
// each join the loader makes that finds a row for every row it starts from, a foreign key's (a
// document block's document, an item block's item) or a left join's. Of the visibility predicate
// the loader binds whole, the test binds what the whole read's statement spares through the gate
// (authorOnlyGate, loaderVisible): the statement binds the rest over the same row of graph_nodes
// (gatedEnd). own answers "" on today's page and on the new page the placeholder of the issue's
// key, and the test of an ask, a comment or a message, or of a block of one, then also requires
// that item to belong to no issue or to another (listedEdges). The test of a document's block also
// reads block_scope, the scope of the blocks of the list the reader may read, which only the
// count's statement defines (referencedByCountStatement, referencedByBlockTest). A kind whose entry
// carries no test is no row of the count; TestReferencedByCountIsTheRowsItsPagesHold refuses a kind
// the registry resolves whose entry carries none, and writes a source of each kind that names no
// node.
//
// viewer is nil or answers the placeholder of the reader's access argument, and then the test
// also holds the source to the access rule, calling viewer only where it writes the argument, as
// own is called: the rule of a page reads no viewer, and Postgres refuses a statement that binds an
// argument no parameter reads. A document, a document's block, an item and an item's block are
// held to it over the rows the test reads already, in the same exists, as their access rules
// (nodeKind.access) hold them with access's own clauses: a block's node id names one row of its
// table (its document's or its item's id, '#' and its block id), so the one row passing both tests
// is each row passing its own. Measured on a preview seeded to production's links, the count read
// each of those rows twice with the two tests apart, 25 ms of its 133. Every other kind is held to
// its access rule beside its test (accessOf).
type sourceNodeTest func(own func() string, seen string, viewer func() string) string

// referencedByIssueTest is the test of an issue (loadIssueNodes).
func referencedByIssueTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from issues x where x.key = e.other_id` + loaderVisible(graphstore.KindIssue, "x.key", seen) + `)` +
		accessOf(graphstore.KindIssue, seen, viewer)
}

// referencedByArtifactTest is the test of a document (loadArtifactNodes), by uuid, as the from
// side of an edge names a document, whose predicate reads the store's row by its ref_key.
func referencedByArtifactTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from artifacts x where x.id::text = e.other_id` + loaderVisible(graphstore.KindArtifact, "x.ref_key", seen) +
		documentAccess("x", viewer) + `)`
}

// referencedByComponentTest is the test of a component (loadComponentNodes).
func referencedByComponentTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from components x where x.project_key || '/' || x.id = e.other_id` +
		loaderVisible("component", "x.project_key || '/' || x.id", seen) + `)` + accessOf("component", seen, viewer)
}

// referencedByBlockTest is the test of a document's block (loadBlockNodes): a current block of a
// document its delete has not marked, answered in the scope the whole read reads its blocks in
// (blockNodesAddressed), taken over the blocks the reader may read: held to its document's
// ref_key, which its node id names, else where those blocks of the statement are one, else where
// one of them names that ref_key in its node id (the count statement's block_scope,
// referencedByCountStatement). The scope is read only for a block whose node id names another
// ref_key, a block of a document that moved: Postgres evaluates each subquery of block_scope, which
// reads no outer column, the first time the test reaches it.
func referencedByBlockTest(_ func() string, seen string, viewer func() string) string {
	return `exists (select 1 from document_blocks x join artifacts source_document on source_document.id = x.artifact_id where x.node_id = e.other_id
			and not exists (select 1 from artifact_deletions deletion where deletion.artifact_id = x.artifact_id and deletion.deleted_at is not null)
			and (source_document.ref_key = split_part(e.other_id, '#', 1) or (select blocks from block_scope) = 1
				or source_document.ref_key = any((select documents from block_scope)::text[]))` +
		loaderVisible(BlockNodeKind, "x.node_id", seen) + ` and ` + documentReadable("source_document", seen, viewer) + ` offset 0)`
}

// referencedByResultTest is the test of a result, which none passes: loadResultNodes resolves a
// result only for a read that opts in (WithResultNodes), which neither this list nor its count is.
func referencedByResultTest(func() string, string, func() string) string { return `false` }

// accessOf is ` and ` the access rule of kind's source, e.other_id, for the viewer whose
// placeholder viewer answers and the credential seen names (nodeKind.access), and "" where viewer
// is nil, for whom the rule of each kind that calls it is true.
func accessOf(kind, seen string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + nodeRegistry[kind].access("e.other_id", seen, viewer)
}

// documentAccess is ` and ` access's clause over the artifacts row alias names, the last condition
// of the exists that reads it, which `offset 0` ends so it stays a probe of the row's key for each
// row, as the access rules' probes stay (sourceAccessRule); "" where viewer is nil.
func documentAccess(alias string, viewer func() string) string {
	if viewer == nil {
		return ""
	}
	return ` and ` + access.DocumentClause(alias, viewer()) + ` offset 0`
}

// loaderVisible is ` and ` the predicate of kind at address, for the credential bound at seen,
// where the whole read's statement spares it through the gate (endGateKeeps), and "" where the
// statement binds it. The gate spares the predicate of a kind the store reserves for nobody, which
// holds of every row a writer stores; a node's loader binds it whole all the same, so a row no
// writer stores, a node of such a kind reserved for its author, is no node of the pages, and the
// count must leave it out too. It reads the store's small index of the rows a predicate can refuse
// (unhiddenKind), not each source's row.
func loaderVisible(kind, address, seen string) string {
	if endGateKeeps(kind) {
		return ""
	}
	return ` and ` + unhiddenKind(kind, address, seen)
}

// endGateKeeps is whether the whole read's statement binds kind's predicate over a source of that
// kind (gatedEnd). Its gate decides by the kind as the graph addresses the source
// (authorOnlyGate), which for a source the count tests as kind is kind itself, so it spares a
// document's block, which gateKeeps keeps since the store keys a lens's finding as a block. It
// keeps the predicate of a kind the store admits `author` for, and of a standing kind or one the
// registry does not hold, as gateKeeps does.
func endGateKeeps(kind string) bool {
	if !rowAloneRefuses(kind) {
		return true
	}
	admitted, _ := storeAdmitsAuthor()
	return slices.Contains(admitted, kind)
}

// referencedByItemTest is the test of an ask, a comment or a message of kind: the item, by the
// uuid its edges name it by, and where viewer names the reader's access argument, readable by it
// (itemReadable) in the same exists.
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

// referencedByItemBlockTest is the test of a block of an item of kind: a block its item holds now,
// and of a message only where the message has an issue, since a direct message has no address and
// loadMessageBlockNodes resolves none of its blocks; and its item's rule (itemRule) in the same
// exists, as the pages' access rule holds it (itemBlockSourceReadable).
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

// referencedByStoreNodeTest is the test of a node of kind the store holds itself: its row, under
// the kind the store keys it by (StoredKindOf: a finding of a lens is a block whose id names its
// lens), not gone, and visible by the predicate over that row where the gate spares it.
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
