package refs

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// This file holds the project rule. It stands beside the node rule, which visibility.go's
// predicates state: a node reserved for its author reaches that author alone. The project rule is
// the access package's: a node of a project reaches a viewer who sees that project, and a node of a
// conversation no project owns a viewer who may read that conversation. A read of the graph made
// under a context that holds a viewer (WithViewer) holds every node it answers, and every node it
// reads through, to both: the far end of each edge, the node a reference names, the candidates of a
// short id, the document a source's text belongs to and the asks of its question map. A read under
// a context that holds none binds the node rule alone, as every read did before a project could be
// private; the API holds a read to a viewer only where that viewer does not see every row, so the
// reads of every other caller send the statements they sent before.

// heldViewerKey carries, on a read's context, the viewer WithViewer holds its reads to.
type heldViewerKey struct{}

// WithViewer is ctx holding every read of the graph made under it to what viewer sees, by the
// project rule (SeenNode) beside the node rule each read binds for its acting person: a node the
// viewer does not see is one the read does not hold, answered exactly as a node nobody holds is.
func WithViewer(ctx context.Context, viewer model.Viewer) context.Context {
	return context.WithValue(ctx, heldViewerKey{}, viewer)
}

// HeldViewer is the viewer ctx holds its reads to (WithViewer), and nil where it holds none.
func HeldViewer(ctx context.Context) *model.Viewer {
	viewer, held := ctx.Value(heldViewerKey{}).(model.Viewer)
	if !held {
		return nil
	}
	return &viewer
}

// heldViewerOf is the viewer ctx holds a read for who to (HeldViewer), and nil for a read for no
// person, who nil: the index-time resolver's, which answers no reader.
func heldViewerOf(ctx context.Context, who *model.Actor) *model.Viewer {
	if who == nil {
		return nil
	}
	return HeldViewer(ctx)
}

// SeenNode is the project rule of the node whose kind and id are the SQL kindExpr and idExpr, as a
// read of the graph addresses it (a finding of a lens as a block whose id names its lens, or as
// lens_block; an artifact by its ref_key where byRefKey, else by its uuid), for the viewer bound at
// param (access.VisibilityArgument): the access package's clause over the row that holds the node,
// each kind by its own (seenKindSQL), and, for a node the store alone holds, its graph_nodes row's
// project or parties (StoredNodeSeen). A node no row holds passes nobody, which no read answers a
// node of anyway.
func SeenNode(kindExpr, idExpr string, byRefKey bool, param string) string {
	var cases strings.Builder
	cases.WriteString(`(case ` + graphstore.AddressKindSQL(kindExpr, idExpr))
	for _, kind := range seenKinds {
		cases.WriteString(` when '` + kind + `' then ` + seenKindSQL(kind, idExpr, byRefKey, param))
	}
	cases.WriteString(` else exists (select 1 from graph_nodes seen_node where seen_node.kind = ` + storedKindSQL(kindExpr) +
		` and seen_node.id = ` + idExpr + ` and ` + StoredNodeSeen("seen_node", param) + `) end)`)
	return cases.String()
}

// seenKinds are the kinds seenKindSQL states a clause of its own for. Every other kind is a node the
// store alone holds (a lens, a finding of one, a risk), held to its graph_nodes row
// (StoredNodeSeen).
var seenKinds = []string{
	"issue", graphstore.KindArtifact, BlockNodeKind, string(ItemAsk), string(ItemComment), string(ItemMessage),
	ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind(), ResultNodeKind, "component",
	graphstore.KindPerson, graphstore.KindSession, graphstore.KindRole, graphstore.KindPage,
	graphstore.KindLensKind, graphstore.KindConstraint, graphstore.KindInteraction,
}

// seenKindSQL is the project rule of a node of kind whose id the SQL address names (SeenNode), for
// the viewer bound at param:
//
//   - an issue by its project (access.IssueProjectClause);
//   - a document, and a block of one (`<ref_key>#<block id>`), by the document's project or the
//     conversation whose file it is (access.DocumentClause);
//   - an ask or a comment by its issue or its document, or the conversation of the file it is on
//     (access.ItemOwnerClause), a message by its issue or its parties (access.MessageClause), and a
//     block or a part of one (`<kind>/<uuid>#<block id>`) by its item;
//   - a recorded result by its issue's project and by the project of the issue its check belongs
//     to, as the sight gate reads one;
//   - a component (`<project>/<id>`) by its project;
//   - a person by access.PersonClause, a session by access.SessionClause, a role by
//     access.RoleClause, and a page by the role or the session it is the page of;
//   - a lens kind, a node of the lens catalogue, which every caller reads (GET /api/v2/lens-kinds),
//     passes every viewer, and so does a constraint of that catalogue, which is in no project and
//     between no parties; a constraint a lens's issue holds is in that issue's project
//     (StoredNodeSeen);
//   - a run of the command bar by the project its caller named (StoredNodeSeen), and one that named
//     none by its maker, the credential its made_by records (seenMakerSQL): a run is a person's or a
//     session's act, not the catalogue's, so it passes only a viewer who sees who made it.
//
// Every id a kind reads as a uuid is cast through store.CastableUUID, as the loaders of this
// package read theirs: an address in no uuid spelling - a graph_edges row no migration casts, an
// id a caller wrote - then matches no row, so it is a node nobody sees, rather than raising
// SQLSTATE 22P02 for the whole statement this clause stands in, which would refuse every node it
// asked about.
func seenKindSQL(kind, address string, byRefKey bool, param string) string {
	switch kind {
	case "issue":
		return access.IssueProjectClause(address, param)
	case graphstore.KindArtifact:
		match := `seen_document.ref_key = ` + address
		if !byRefKey {
			match = `seen_document.id = ` + store.CastableUUID(address)
		}
		return `exists (select 1 from artifacts seen_document where ` + match + ` and ` + access.DocumentClause("seen_document", param) + `)`
	case BlockNodeKind:
		return `exists (select 1 from artifacts seen_document where seen_document.ref_key = split_part(` + address + `, '#', 1) and ` +
			access.DocumentClause("seen_document", param) + `)`
	case string(ItemAsk), string(ItemComment), string(ItemMessage):
		return seenItemSQL(ItemKind(kind), store.CastableUUID(address), param)
	case ItemAsk.BlockKind(), ItemComment.BlockKind(), ItemMessage.BlockKind():
		item, _, _ := strings.Cut(kind, "_")
		return seenItemSQL(ItemKind(item), store.CastableUUID(`split_part(split_part(`+address+`, '#', 1), '/', 2)`), param)
	case ResultNodeKind:
		return `exists (select 1 from check_results seen_result where seen_result.id = ` + store.CastableUUID(address) + ` and ` +
			access.IssueProjectClause("seen_result.issue_key", param) + ` and (seen_result.check_issue_key is null or ` +
			access.IssueProjectClause("seen_result.check_issue_key", param) + `))`
	case "component":
		return access.ProjectClause(`split_part(`+address+`, '/', 1)`, param)
	case graphstore.KindPerson:
		return access.PersonClause(address, param)
	case graphstore.KindSession:
		return access.SessionClause(address, param)
	case graphstore.KindRole:
		return access.RoleClause(address, param)
	case graphstore.KindPage:
		role, session := graphstore.RolePageID(""), graphstore.SessionPageID("")
		return `(case when starts_with(` + address + `, '` + role + `') then ` +
			access.RoleClause(`substr(`+address+`, `+strconv.Itoa(len(role)+1)+`)`, param) + ` else ` +
			access.SessionClause(`substr(`+address+`, `+strconv.Itoa(len(session)+1)+`)`, param) + ` end)`
	case graphstore.KindLensKind:
		return `true`
	case graphstore.KindConstraint:
		return `exists (select 1 from graph_nodes seen_node where seen_node.kind = '` + kind +
			`' and seen_node.id = ` + address + ` and (seen_node.project_key is null and seen_node.parties is null or ` +
			StoredNodeSeen("seen_node", param) + `))`
	case graphstore.KindInteraction:
		return `exists (select 1 from graph_nodes seen_node where seen_node.kind = '` + kind +
			`' and seen_node.id = ` + address + ` and (case when seen_node.project_key is not null then ` +
			access.ProjectClause("seen_node.project_key", param) + ` else ` + seenMakerSQL("seen_node.made_by", param) + ` end))`
	}
	return `exists (select 1 from graph_nodes seen_node where seen_node.kind = '` + StoredKindOf(kind) +
		`' and seen_node.id = ` + address + ` and ` + StoredNodeSeen("seen_node", param) + `)`
}

// seenItemSQL is the project rule of the ask, the comment or the message of kind whose uuid the SQL
// id answers, which is null for an address in no uuid spelling (seenKindSQL's store.CastableUUID)
// and so matches no row, for the viewer bound at param (seenKindSQL).
func seenItemSQL(kind ItemKind, id, param string) string {
	if kind == ItemMessage {
		return `exists (select 1 from messages seen_item where seen_item.id = ` + id + ` and ` + access.MessageClause("seen_item", param) + `)`
	}
	table := "asks"
	if kind == ItemComment {
		table = "comments"
	}
	return `exists (select 1 from ` + table + ` seen_item where seen_item.id = ` + id + ` and ` +
		access.ItemOwnerClause("seen_item.issue_key", "seen_item.artifact_id", param) + `)`
}

// seenMakerSQL is whether the viewer bound at param sees the maker a node's made_by column records
// (a credential: graphstore's authorCredential): a session by access.SessionClause, a credential
// acting for a person (its owner, or a person at a browser) by access.PersonClause, and a credential
// that names neither, the shared bearer or a service, by nobody.
func seenMakerSQL(madeBy, param string) string {
	return `(case when ` + madeBy + `->>'kind' = 'session' then ` + access.SessionClause(madeBy+`->>'id'`, param) +
		` when coalesce(` + madeBy + `->>'owner', '') <> '' then ` + access.PersonClause(madeBy+`->>'owner'`, param) +
		` when ` + madeBy + `->>'kind' = 'user' then ` + access.PersonClause(madeBy+`->>'id'`, param) +
		` else false end)`
}

// StoredNodeSeen is the project rule over a graph_nodes row a read already holds as alias, for the
// viewer bound at param: the project the row names (access.ProjectClause), else the parties of the
// conversation it is between (access.PartyClause), which passes a row naming neither to an open
// viewer while no project is private and to no viewer but the server's once one is. Every node a
// reasoning write stores names its issue's project, and a run of the command bar the project its
// caller named, where it named one.
func StoredNodeSeen(alias, param string) string {
	return `(case when ` + alias + `.project_key is not null then ` + access.ProjectClause(alias+`.project_key`, param) +
		` else ` + access.PartyClause(alias+`.parties`, param) + ` end)`
}

// keepSeen deletes from nodes, the nodes a read of the graph resolved, each the viewer does not see
// by the project rule (SeenNode), in one statement whatever their number and kinds; byRefKey says
// how an artifact among them is keyed (resolveNodes).
func keepSeen(ctx context.Context, q store.Queryer, viewer model.Viewer, byRefKey bool, nodes map[[2]string]resolvedNode) error {
	kinds, ids := make([]string, 0, len(nodes)), make([]string, 0, len(nodes))
	for key := range nodes {
		kinds, ids = append(kinds, key[0]), append(ids, key[1])
	}
	rows, err := q.Query(ctx, `select held.kind, held.id from unnest($1::text[], $2::text[]) as held (kind, id)
		where `+SeenNode("held.kind", "held.id", byRefKey, "$3"), kinds, ids, access.VisibilityArgument(viewer))
	if err != nil {
		return fmt.Errorf("read which of %d nodes the caller sees: %w", len(nodes), err)
	}
	defer rows.Close()
	seen := make(map[[2]string]bool, len(nodes))
	for rows.Next() {
		var key [2]string
		if err := rows.Scan(&key[0], &key[1]); err != nil {
			return fmt.Errorf("scan a node the caller sees: %w", err)
		}
		seen[key] = true
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read which of %d nodes the caller sees: %w", len(nodes), err)
	}
	for key := range nodes {
		if !seen[key] {
			delete(nodes, key)
		}
	}
	return nil
}
