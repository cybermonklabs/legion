package refs

import (
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// This file holds how a backlink count leaves out the edges whose source belongs to a project the
// caller does not read (backlinkTarget.hides): each arm answers, beside each edge it counts, whether
// that edge's source is hidden, and the count of each address is its edges that are not.

// grouped is the count of each address over arms, the union of the arms built for t: the number
// of its edges, or, for a target that hides, of its edges whose source is not hidden, each arm
// answering hidden beside each edge (hiddenSource). An address whose every edge is hidden is
// absent, as an address with no edge is. The count of every project's statement is the first,
// the one a test rewrites (WithCountStatement) and refstest splits on " union all ".
func (t backlinkTarget) grouped(arms []string) string {
	union := strings.Join(arms, " union all ")
	if t.hides == "" {
		return `select to_id, count(*)::int from (` + union + `) edge (to_id) group by to_id`
	}
	return `select to_id, (count(*) filter (where not hidden))::int from (` + union + `) edge (to_id, hidden)
		group by to_id having count(*) filter (where not hidden) > 0`
}

// hiddenSource is, for a target that hides (hides), the column `, ... as hidden` an arm answers
// beside each edge: whether the node kindSQL and address name, as graph_nodes keys it, is one the
// caller does not read (hiddenRow). The test is behind the gate that the caller sees every row
// (readsEveryRow), a test of no row that Postgres reads once, so for such a caller no row of
// graph_nodes is read for it. It is "" for a count of every edge. The project-owned kinds name
// their project on their row (graphcensus's projectKinds): an issue, a document, an ask, a
// comment, a message and a document's block, each from its own write or the project backfill. A
// block of an ask, a comment or a message is held to its item's row (hiddenItem). A node the store
// holds no row for hides nothing, so such an edge stays counted whatever the caller reads, where
// the list beside the count, which reads a node's project from the node's own table
// (resolveNodes), may leave it out. The node's own arm of a block's links reads the source's row
// anyway and answers the same test from it (hiddenRow over that row).
func (t backlinkTarget) hiddenSource(kindSQL, address string) string {
	if t.hides == "" {
		return ""
	}
	return `, (not ` + readsEveryRow(t.hides) + ` and exists (select 1 from graph_nodes unread
		where unread.kind = ` + kindSQL + ` and unread.id = ` + address + `
			and ` + t.hiddenRow(`unread`) + `
		offset 0)) as hidden`
}

// hiddenRow is whether the graph_nodes row alias names is one the caller does not read: the rule
// of access.OwnedRowClause over a row on no conversation file, the rule api's unreadProject copies
// for the lists beside the count. A row of a project passes where the caller sees that project
// (access.ProjectClause), and a row of no project - a file of an agent's conversation, a person, a
// session, a component - where the caller sees every row (access.PartyClause over no parties: the
// server, or an open caller while no project is private).
func (t backlinkTarget) hiddenRow(alias string) string {
	return `not ` + access.OwnedRowClause(alias+`.project_key`, `null::text`, t.hides)
}

// CountKey is everything of viewer that a backlink count read for it reads (hiddenRow,
// readsEveryRow), as one line: whether it reads every project, whether it is open, whether the
// deployment holds a private project, and the projects it sees. An answer kept or validated across
// readers that carries such a count names this line, so two readers whose counts can differ never
// share it; a change to what hiddenRow reads of the viewer changes this line beside it.
func CountKey(viewer model.Viewer) string {
	return fmt.Sprintf("all=%t open=%t private=%t sees=%s", viewer.All, viewer.Open, viewer.AnyPrivate, strings.Join(viewer.Sees, ","))
}

// hiddenKind is hiddenSource of a node of kind, as the graph addresses it, at address, the id the
// store keys it by, as VisibleKind reads them.
func (t backlinkTarget) hiddenKind(kind, address string) string {
	return t.hiddenSource(`'`+StoredKindOf(kind)+`'`, address)
}

// hiddenEnd is hiddenSource of an edge's source whose kind is the column kindExpr and whose id
// idExpr is the from side's spelling, an artifact's uuid read as its address, as VisibleEnd reads
// them.
func (t backlinkTarget) hiddenEnd(kindExpr, idExpr string) string {
	return t.hiddenSource(storedKindSQL(kindExpr), `case `+kindExpr+` when 'artifact' then `+artifactStoreAddress(idExpr)+` else `+idExpr+` end`)
}

// hiddenItem is hiddenSource of the item - an ask, a comment or a message - that holds the block
// an edge comes from, the item whose id the item's column of the row alias names (ItemKind.tables).
// The store's node of an item's block names no project (graphcensus's projectKinds holds no such
// kind), so the project of the block is its item's, whose node names it.
func (t backlinkTarget) hiddenItem(item ItemKind, alias string) string {
	tables, _ := item.tables()
	return t.hiddenKind(string(item), alias+`.`+tables.item+`::text`)
}

// hiddenOf is the hidden column of the rows alias names, which an arm that reads its edges in a
// subquery of its own answered there, for a target that hides, and "" for one that does not.
func (t backlinkTarget) hiddenOf(alias string) string {
	if t.hides == "" {
		return ""
	}
	return `, ` + alias + `.hidden`
}

// readsEveryRow is whether the caller whose projects param binds sees every row - the server's
// viewer, or an open one while the deployment holds no private project - as a subquery of no row
// of the statement's, which Postgres reads once for the statement. It is the test api's
// unreadProject and #9626's viewerSeesEveryRow make, so the count and the list beside it agree.
func readsEveryRow(param string) string {
	return `(select ` + access.ViewerFlag(param, "all") + ` or (` + access.OpenClause(param) + ` and not ` + access.ViewerFlag(param, "private") + `))`
}
