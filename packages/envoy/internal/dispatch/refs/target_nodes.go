package refs

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// Nodes resolves many nodes at once: each target resolved for who through its kind's loader, in
// one read per kind rather than one per node, and answered under the target it was asked by, as
// an edge at the node carries it - the whole text and the frames of a run are its own address's
// alone (Node). A target that names no node, and a node reserved for an author who is not who, is
// absent from the answer, exactly as Node answers it not found. The targets are addressed as the
// to side of an edge addresses them (TargetOf), so an artifact's id is its ref_key, as in
// TargetNames.
func Nodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target) (map[Target]model.GraphNode, error) {
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	nodes := make(map[Target]model.GraphNode, len(resolved))
	for key, node := range resolved {
		nodes[Target{Kind: key[0], ID: key[1]}] = node.GraphNode
	}
	return nodes, nil
}

// ExcerptedNode is one node ExcerptedNodes resolves: the node, and the excerpt an edge at it
// shows (excerptOf), nil for a node that has no text.
type ExcerptedNode struct {
	Node    model.GraphNode
	Excerpt *model.GraphExcerpt
}

// ExcerptedNodes is Nodes with each node's excerpt beside it, cut as an edge at the node cuts it:
// a read that lists nodes rather than edges - the proposed nodes of an issue - answers each one
// with the words a reader recognises it by. What it answers and what it leaves out is Nodes'. The
// targets are addressed as the to side of an edge addresses them (TargetOf), so an artifact's id
// is its ref_key, as in TargetNames; origins are the server's, whose dashboard URLs each excerpt
// is cut around as references (excerptOf).
func ExcerptedNodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]ExcerptedNode, error) {
	resolved, err := resolveTargets(ctx, q, who, true, targets)
	if err != nil {
		return nil, err
	}
	nodes := make(map[Target]ExcerptedNode, len(resolved))
	for key, node := range resolved {
		nodes[Target{Kind: key[0], ID: key[1]}] = ExcerptedNode{Node: node.GraphNode, Excerpt: excerptOf(node, origins)}
	}
	return nodes, nil
}

// TargetName is what TargetNames answers for one target: Name, the words it is named by, and
// the marks of a comment or a message its author corrected, which a target naming the post or a
// block of it carries as the post's graph node does (model.GraphNode): EditedAt, the time of its
// author's last edit, and DeletedAt and DeletedBy, the mark of its author's delete. A target
// naming a document its delete marked carries that delete's DeletedAt and DeletedBy beside its
// name, which the delete keeps. All three are nil on a post that stands as first written, a live
// document and a target of any other kind. Gone is true on the one entry for a target nothing
// addresses now: a block of a deleted post.
//
// Author is the first maker the target's graph node carries (model.GraphNode.MadeBy), on an ask,
// a comment or a message and on a block of one (itemTarget): a comment's or a message's author,
// which a block of either records too, an ask's asker, and for a part of an ask the one that
// made that part, the answerer for its answer (ask_blocks.made_by). It is nil on a target of
// any other kind, on a Gone entry and on a node that records no maker. AskPart is the type of a
// part of an ask (AskParts), "" on every other target. DocumentName is the name of the project
// document an ask or a comment is written on (projectDocumentName), on that item and on a block
// of it, "" on an item of an issue and on every other target. Status is the issue's status as
// its issues.status column stores it ("in_progress", "done"), for a target of kind issue alone,
// since only an issue's node carries one (resolvedNode); every other target carries no status.
//
// TargetNames answers no node who's viewer may not read (nodeKind.access): such a target answers
// as an address no node holds. A project that a generated status comment names, and that who's
// viewer may not read, is hidden before Name is cut.
//
// Piece is that Name starts inside the target's text rather than at its start, so a U+FEFF it
// starts with is its first character and no byte order mark.
//
// Title is the first line of that text (Title), and TitlePiece is for it what Piece is for Name. A node
// that has a name in place of a text, such as an issue, is titled by all of it, within the same bound.
//
// Node is the target's whole graph node, as Nodes answers it, and the zero value on a Gone entry.
type TargetName struct {
	Node         model.GraphNode
	Name         string
	Piece        bool
	Title        string
	TitlePiece   bool
	Gone         bool
	EditedAt     *time.Time
	DeletedAt    *time.Time
	DeletedBy    *model.Actor
	Author       *model.Actor
	AskPart      string
	DocumentName string
	Status       string
}

// TargetNames is the words each of targets is named by where who is shown a reference to it
// rather than its own text: an issue's title, a document's name, an ask's question, a comment's
// or a message's body, a component's title and a block's text, each cut as an edge's excerpt is
// cut (resolvedNode.name), which is what GET /api/v1/references already shows beside an edge at
// that node; origins are the server's, whose dashboard URLs are references, so no cut splits
// one. The targets are addressed as the to side of an edge addresses them (TargetOf), so an
// artifact's id is its ref_key. A comment or a message, and a block of one, carries its post's
// marks beside its name (TargetName), and an issue its status, read in the statement that reads
// the issue's title (loadIssueNodes). A deleted post's node stands, with the empty body its
// delete left, so its name is "" beside its delete mark. An ask, a comment and a message, and a
// block of one, carry their maker, a part of an ask its type, and an item of a project document
// and a block of it that document's name (TargetName), each read by the statement that reads
// the node, so none of them costs a statement.
//
// One entry per target that resolves for who, as Nodes resolves it: a target with no entry is
// one nothing addresses now — its node was deleted or is gone, or its kind is one this build
// cannot address (resolveNodes) — or one who may not see, which each kind's loader leaves out as
// it leaves out a node that does not exist (visibility.go), a target reserved for an author who
// is not who among them, which answers as an address nobody holds does (Node). A caller draws
// either as a reference whose target is gone. A deleted document's block resolves to nothing here
// (loadBlockNodes); the reference-targets read then checks DeletedDocumentBlockNames, which can
// also check pinned versions. A block of a deleted comment or message resolves to nothing too,
// since the delete indexes the empty body, which takes every block out of its post (api's
// planEditedItem, in clearDeletedPostBody), but it has an entry: Gone, with no name and its
// post's marks, the delete's and, where its author edited the post before deleting it, the last
// edit's time, as a block read of it is refused naming the deletion (api's itemBlockNotFound).
// That entry is read for who too, so a block of a post who may not see has none. Each kind is
// read in one statement whatever the number of targets, so a batch costs a statement per kind,
// not per target; a block of a comment or a message that resolves to nothing, whose post targets
// does not name too, costs one statement more per kind of post, which reads whether its post was
// deleted.
func TargetNames(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]TargetName, error) {
	return targetNames(ctx, q, who, noScopes, targets, origins)
}

// TargetNamesInScope is TargetNames with the document that each text's own addresses resolve against, in
// Node (model.NamedDocument).
func TargetNamesInScope(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]TargetName, error) {
	return targetNames(ctx, q, who, allScopes, targets, origins)
}

func targetNames(ctx context.Context, q store.Queryer, who model.Actor, scopes nodeScopes, targets []Target, origins text.Origins) (map[Target]TargetName, error) {
	nodes, err := resolveTargetsWith(ctx, q, who, true, scopes, targets)
	if err != nil {
		return nil, err
	}
	names := make(map[Target]TargetName, len(nodes))
	for key, node := range nodes {
		name := TargetName{
			Name: node.name(origins), EditedAt: node.EditedAt, DeletedAt: node.DeletedAt, DeletedBy: node.DeletedBy,
			AskPart: node.askPart, DocumentName: node.documentName, Status: node.status, Piece: node.piece,
			Node: node.GraphNode,
		}
		name.Title, name.TitlePiece = node.title(origins)
		if itemTarget(key[0]) && len(node.MadeBy) > 0 {
			name.Author = &node.MadeBy[0]
		}
		names[Target{Kind: key[0], ID: key[1]}] = name
	}
	if err := deletedPostBlocks(ctx, q, who, targets, names); err != nil {
		return nil, err
	}
	return names, nil
}

// TargetNode is what TargetNodes answers for one target: its node's dispatch:// address (Ref,
// empty for a node that has none), the issue it belongs to (nil for a project document and the
// items written on one), the project it belongs to, the words it is named by, cut as TargetNames
// cuts them (resolvedNode.name), and, for a comment or a message its author deleted, the mark's
// time (nil on every other node).
type TargetNode struct {
	Ref       string
	IssueKey  *string
	Project   string
	Name      string
	DeletedAt *time.Time
}

// TargetNodes is each of targets' resolved node, for who: the same node a read of the graph
// resolves it to (resolveNodes), with the facts a reader of a list of targets is shown beside each
// in place of the node itself (TargetNode). One entry per target that resolves for who, exactly as
// TargetNames answers one: a target with no entry is one nothing addresses now - its node was
// deleted, or its kind is one this build cannot address - or one who may not see, which each kind's
// loader leaves out as it leaves out a node that does not exist (visibility.go). A deleted post's
// node stands, with the empty body its delete left, so it has an entry, named "" beside its
// delete's time. A target names an artifact by its uuid, as a search's hit of a document does
// (api's search record), where TargetNames takes its ref_key, as the to side of an edge does. Each
// kind is read in one statement whatever the number of targets, so a batch costs a statement per
// kind, not per target.
//
// It answers no node who's viewer may not read (nodeKind.access): such a target answers as an
// address no node holds. A project that a generated status comment names, and that who's viewer may
// not read, is hidden before the name is cut.
func TargetNodes(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, origins text.Origins) (map[Target]TargetNode, error) {
	nodes, err := resolveTargets(ctx, q, who, false, targets)
	if err != nil {
		return nil, err
	}
	resolved := make(map[Target]TargetNode, len(nodes))
	for key, node := range nodes {
		resolved[Target{Kind: key[0], ID: key[1]}] = TargetNode{
			Ref: node.Ref, IssueKey: node.IssueKey, Project: node.Project, Name: node.name(origins), DeletedAt: node.DeletedAt,
		}
	}
	return resolved, nil
}

// resolveTargets resolves each of targets for who through its kind's loader, as Node resolves one
// and as the other end of an edge resolves (resolveNodes), byRefKey saying how a target names an
// artifact: by its ref_key, as the to side of an edge addresses it (TargetOf), or by its uuid. It
// is the one read Nodes, ExcerptedNodes, TargetNames and TargetNodes each make their answer from,
// keyed by each target's kind and id.
func resolveTargets(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, targets []Target) (map[[2]string]resolvedNode, error) {
	return resolveTargetsWith(ctx, q, who, byRefKey, noScopes, targets)
}

func resolveTargetsWith(ctx context.Context, q store.Queryer, who model.Actor, byRefKey bool, scopes nodeScopes, targets []Target) (map[[2]string]resolvedNode, error) {
	rows := make([]edgeRow, len(targets))
	for index, target := range targets {
		rows[index] = edgeRow{otherKind: target.Kind, otherID: target.ID}
	}
	return resolveNodes(ctx, q, who, byRefKey, scopes, rows)
}

// itemTarget reports whether kind, the kind a target is stored under (TargetOf), is an item's,
// an ask's, a comment's or a message's (itemKinds), or that of a block of one
// (ItemKind.BlockKind): the targets a TargetName names the Author of.
func itemTarget(kind string) bool {
	return slices.ContainsFunc(itemKinds, func(item ItemKind) bool {
		return kind == string(item) || kind == item.BlockKind()
	})
}

// deletedPostBlocks enters into names, Gone and under its post's marks (its delete's and its last
// edit's), each of targets that is a block of a comment or a message
// (ParseItemBlockNode) with no entry in names, whose post its author deleted. A post targets
// names too has its marks in names already; the others are read as nodes of their own kind for
// who (resolveNodes), in one statement per kind of post, and none when every block resolved or
// every such post is named. A post who may not see resolves to nothing, so its blocks get no
// entry.
func deletedPostBlocks(ctx context.Context, q store.Queryer, who model.Actor, targets []Target, names map[Target]TargetName) error {
	var posts []edgeRow
	blocks := map[[2]string][]Target{}
	for _, target := range targets {
		if _, named := names[target]; named {
			continue
		}
		kind, itemID, _, ok := ParseItemBlockNode(target.ID)
		if !ok || kind == ItemAsk || target.Kind != kind.BlockKind() {
			continue
		}
		post := [2]string{string(kind), itemID}
		if _, held := blocks[post]; !held {
			if _, named := names[Target{Kind: post[0], ID: post[1]}]; !named {
				posts = append(posts, edgeRow{otherKind: post[0], otherID: post[1]})
			}
		}
		blocks[post] = append(blocks[post], target)
	}
	if len(blocks) == 0 {
		return nil
	}
	nodes, err := resolveNodes(ctx, q, who, true, noScopes, posts)
	if err != nil {
		return err
	}
	for post, held := range blocks {
		marks, named := names[Target{Kind: post[0], ID: post[1]}]
		if !named {
			node, found := nodes[post]
			if !found {
				continue
			}
			marks = TargetName{EditedAt: node.EditedAt, DeletedAt: node.DeletedAt, DeletedBy: node.DeletedBy}
		}
		if marks.DeletedAt == nil {
			continue
		}
		gone := TargetName{Gone: true, EditedAt: marks.EditedAt, DeletedAt: marks.DeletedAt, DeletedBy: marks.DeletedBy}
		for _, target := range held {
			names[target] = gone
		}
	}
	return nil
}

// DocumentBlockAddress is a block of a document by its ref_key and block id. A zero Pin names
// the current block; any other pin names the block as an indexed version held it.
type DocumentBlockAddress struct {
	Document string
	Block    string
	Pin      int
}

// DeletedDocumentBlockNames answers delete marks, keyed by index in blocks, for recorded blocks
// of visible deleted documents that the reader may see. The latest index verifies a current
// block; a pin checks the indexed version and the last record at or before that version. The
// query returns only the document's mark, never the block's text. It runs once per batch of
// unresolved blocks and not at all when every block was named by TargetNames.
func DeletedDocumentBlockNames(ctx context.Context, q store.Queryer, who model.Actor, blocks []DocumentBlockAddress) (map[int]TargetName, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	documents, ids, pins := make([]string, len(blocks)), make([]string, len(blocks)), make([]int64, len(blocks))
	for index, block := range blocks {
		documents[index], ids[index], pins[index] = block.Document, block.Block, int64(block.Pin)
	}
	args := []any{documents, ids, pins, VisibilityArg(who)}
	viewer, err := readerArgument(binder(&args), who)
	if err != nil {
		return nil, err
	}
	readable := documentAccess("a", viewer)
	rows, err := q.Query(ctx, `
		select b.n, mark.deleted_at, mark.deleted_by
		from unnest($1::text[], $2::text[], $3::bigint[]) with ordinality as b (document, block_id, pin, n)
		join artifacts a on a.ref_key = b.document
		join artifact_deletions mark on mark.artifact_id = a.id and mark.deleted_at is not null
		where `+VisibleKind("artifact", "a.ref_key", "$4")+` and
		      `+VisibleKind("block", "a.ref_key || '#' || b.block_id", "$4")+readable+`
		  and case when b.pin = 0 then exists (
		      select 1 from document_blocks d where d.artifact_id = a.id and d.block_id = b.block_id
		  ) else exists (
		      select 1 from document_indexed_versions i where i.artifact_id = a.id and i.version = b.pin
		  ) and coalesce((
		      select t.present from document_block_history t
		      where t.artifact_id = a.id and t.block_id = b.block_id and t.version <= b.pin
		      order by t.version desc limit 1
		  ), false) end`, args...)
	if err != nil {
		return nil, fmt.Errorf("name blocks of deleted documents: %w", err)
	}
	defer rows.Close()
	var names map[int]TargetName
	for rows.Next() {
		var ordinal int
		var deletedAt *time.Time
		var deletedBy []byte
		if err := rows.Scan(&ordinal, &deletedAt, &deletedBy); err != nil {
			return nil, fmt.Errorf("scan a deleted document block's mark: %w", err)
		}
		at, by, err := model.DeletedPostMark(deletedAt, deletedBy)
		if err != nil {
			return nil, fmt.Errorf("decode a deleted document block's mark: %w", err)
		}
		if names == nil {
			names = make(map[int]TargetName)
		}
		names[ordinal-1] = TargetName{DeletedAt: at, DeletedBy: by}
	}
	return names, rows.Err()
}
