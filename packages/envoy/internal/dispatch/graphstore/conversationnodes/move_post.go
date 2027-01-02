package conversationnodes

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const postSeenSQL = `exists (select from graph_nodes n where n.kind = $2 and n.id = p.id::text
	and n.visibility = $3 and coalesce(cardinality(n.parties), 0) = 0)`

const postShownSQL = `exists (select from graph_nodes n where n.kind = $2 and n.id = p.id::text
	and n.visibility = $3 and coalesce(cardinality(n.parties), 0) = 0 and n.state <> $4)`

var movedPostSQL = map[string]string{
	graphstore.KindAsk: `select p.issue_key, ` + postSeenSQL + `, false, false,
		p.anchor is not null or p.block_id is not null or p.artifact_id is not null, ` + postShownSQL + `
		from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Anchor, askrows.BlockID, askrows.ArtifactID) + ` p where p.id = $1::uuid`,
	graphstore.KindComment: `select p.issue_key, ` + postSeenSQL + `, p.deleted_at is not null,
		p.reply_to is not null or p.answers is not null or p.ask_id is not null,
		p.anchor is not null or p.suggestion is not null or p.replies_to_block is not null or p.artifact_id is not null, ` + postShownSQL + `
		from comments p where p.id = $1::uuid`,
}

var parentPostSQL = map[string]string{
	graphstore.KindAsk: `select exists (select from ` + askrows.Judged(askrows.ID, askrows.IssueKey) + ` p
		where p.id = $1::uuid and p.issue_key = $5 and ` + postShownSQL + `)`,
	graphstore.KindComment: `select exists (select from comments p where p.id = $1::uuid and p.issue_key = $5 and p.deleted_at is null and ` + postShownSQL + `)`,
	graphstore.KindMessage: `select exists (select from messages p where p.id = $1::uuid and p.issue_key = $5 and p.deleted_at is null and ` + postShownSQL + `)`,
}

func postNodeOf(issue, address string) (nodeKey, bool) {
	node, ok := treeNodeOf(issue, address)
	if !ok || node.kind != graphstore.KindAsk && node.kind != graphstore.KindComment {
		return nodeKey{}, false
	}
	return node, true
}

// NamedNode is the node an op that is not create names on issue - a requirement or a check, or the
// ask or the comment a move names - keyed as Apply answers it (Written).
func NamedNode(issue, address string) (kind, id string, ok bool) {
	node, ok := parseNodeAddress(address)
	if !ok {
		node, ok = postNodeOf(issue, address)
	}
	return node.kind, node.id, ok
}

func article(kind string) string {
	if kind == graphstore.KindAsk {
		return "an " + kind
	}
	return "a " + kind
}

// movePost gives the ask or the comment key the place op names in the issue's conversation tree: a
// part_of to the node under names, and a place among the nodes under it. A post written with no
// under holds no part_of, and the conversation read lists it only while a requirement or a check
// stands beneath it, though the roots already hold it by when it was made: a move under the issue
// writes its part_of, and a place only where after puts it elsewhere among the roots.
func (b *batch) movePost(ctx context.Context, op NodeOperation, key nodeKey) error {
	address := PostAddress(b.issue, key.kind, key.id)
	switch {
	case op.Op != OpMove:
		return refuse(apicode.NodeOperationInput,
			"%s is %s, and an ask or a comment takes only a move: %s writes a requirement or a check", address, article(key.kind), op.Op)
	case op.Text != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil:
		return refuse(apicode.NodeOperationInput, "move takes node, under, after and revision alone")
	}
	if err := b.lockPost(ctx, key, address); err != nil {
		return err
	}
	if err := b.refuseOldRevision(ctx, op, key); err != nil {
		return err
	}
	parent, err := b.postParent(ctx, key, op.Under)
	if err != nil {
		return err
	}
	beneath, err := graphstore.StandsUnder(ctx, b.tx, parent.kind, parent.id, key.kind, key.id)
	if err != nil {
		return err
	}
	if beneath {
		return refuse(apicode.NodeUnderItself,
			"%[1]s stands beneath the %[2]s %[3]s, or is that %[2]s, and a node cannot stand under itself: name a node that is not beneath it",
			op.Under, key.kind, address)
	}
	placed, err := graphstore.CurrentOut(ctx, b.tx, key.kind, key.id, []string{graphstore.TuplePartOf})
	if err != nil {
		return err
	}
	var changes []graphstore.Tuple
	stays, root := false, true
	for _, was := range placed {
		if !graphstore.IsTreeUnderKind(was.ToKind) {
			continue
		}
		root = false
		if was.ToKind == parent.kind && was.ToID == parent.id {
			stays = true
			continue
		}
		changes = append(changes, b.link(key, graphstore.LinkPartOf, was.ToKind, was.ToID, false))
	}
	moves := true
	if stays || root && parent.kind == graphstore.KindIssue {
		there, err := b.standsThere(ctx, key, parent, op.Under, op.After)
		if err != nil || there && stays {
			return err
		}
		moves = !there
	}
	if !stays {
		changes = append(changes, b.link(key, graphstore.LinkPartOf, parent.kind, parent.id, true))
	}
	if moves {
		position, err := b.place(ctx, key, parent, op.Under, op.After)
		if err != nil {
			return err
		}
		changes = append(changes, b.value(key, graphstore.AttributePlace, position, true))
	}
	b.placed[parent] = true
	return b.write(nil, changes)
}

func (b *batch) lockPost(ctx context.Context, key nodeKey, address string) error {
	missing := refuse(apicode.NotFound, "no %s %s on issue %s that every reader of the issue sees", key.kind, address, b.issue)
	if uuid.Validate(key.id) != nil {
		return missing
	}
	if err := store.ExecLockWait(ctx, b.tx, graphstore.NodeRowLockSQL, key.kind, key.id); err != nil {
		return fmt.Errorf("lock the %s %s: %w", key.kind, key.id, err)
	}
	var issue *string
	var seen, deleted, reply, onText, shown bool
	err := b.tx.QueryRow(ctx, movedPostSQL[key.kind], key.id, key.kind, graphstore.VisibilityProject, graphstore.StateGone).
		Scan(&issue, &seen, &deleted, &reply, &onText, &shown)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return missing
	case err != nil:
		return fmt.Errorf("read the %s %s: %w", key.kind, key.id, err)
	case issue == nil || *issue != b.issue || !seen:
		return missing
	case deleted:
		return refuse(apicode.NodeGone, "the comment %s is deleted, and a deleted comment takes no new place in the tree", address)
	case reply:
		return refuse(apicode.NodeOperationInput,
			"the comment %s is a reply, and a reply stands under what it replies to: move the comment its thread starts at", address)
	case onText:
		return refuse(apicode.NodeOperationInput,
			"the %s %s stands on a document's text, and that text is its place: only an ask or a comment on no text moves in the tree",
			key.kind, address)
	case !shown:
		return missing
	}
	return nil
}

func (b *batch) postParent(ctx context.Context, key nodeKey, under string) (nodeKey, error) {
	if under == "" {
		return nodeKey{}, refuse(apicode.NodeOperationInput,
			"a move of %s needs under: dispatch://%s, the issue itself, for the top of the tree, or the address of the node it is to stand under",
			article(key.kind), b.issue)
	}
	if under == "dispatch://"+b.issue {
		return nodeKey{kind: graphstore.KindIssue, id: b.issue}, nil
	}
	parent, ok := b.treeNode(under)
	comment := key.kind == graphstore.KindComment
	switch {
	case ok && comment && parent.kind == graphstore.KindMessage:
		return nodeKey{}, refuse(apicode.UnderInput,
			"under names the message %s, and a comment cannot stand under a message: move the comment under the issue, an ask, a comment, a requirement or a check", under)
	case ok && parent.kind != graphstore.KindConstraint:
		shown, err := treeParentShown(ctx, b.tx, b.issue, parent)
		if err != nil {
			return nodeKey{}, err
		}
		if shown {
			return parent, nil
		}
	}
	nodes := "an ask, a comment, a message, a requirement or a check"
	if comment {
		nodes = "an ask, a comment, a requirement or a check"
	}
	return nodeKey{}, refuse(apicode.UnderInput,
		"under names no node %[1]s of %[2]s can stand under: give the issue itself, dispatch://%[2]s, or the dispatch:// address of "+
			"%[3]s of %[2]s that every reader of %[2]s sees; a deleted comment or message does not count",
		article(key.kind), b.issue, nodes)
}

func treeParentShown(ctx context.Context, q store.Queryer, issue string, node nodeKey) (bool, error) {
	if graphstore.IsConversationKind(node.kind) {
		held, found, err := graphstore.ReadConversationNode(ctx, q, node.kind, node.id)
		if err != nil || !found || held.Issue != issue {
			return false, err
		}
		return seenByEveryReader(ctx, q, node)
	}
	statement, known := parentPostSQL[node.kind]
	if !known || uuid.Validate(node.id) != nil {
		return false, nil
	}
	var shown bool
	if err := q.QueryRow(ctx, statement, node.id, node.kind, graphstore.VisibilityProject, graphstore.StateGone, issue).Scan(&shown); err != nil {
		return false, fmt.Errorf("read whether every reader of %s sees the %s %s: %w", issue, node.kind, node.id, err)
	}
	return shown, nil
}
