package conversationnodes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Posts makes and takes away the asks and the comments of a change_kind in the write's transaction,
// through the writes of POST /api/v2/issues/{key}/asks and POST /api/v2/issues/{key}/comments, the
// retraction of an ask and the delete of a comment. A post it makes stands at the top of the issue's
// tree until the write places it, and none of its events tells anybody: the words were there before.
type Posts interface {
	Comment(ctx context.Context, tx pgx.Tx, body string) (id string, err error)
	Ask(ctx context.Context, tx pgx.Tx, question string, op NodeOperation) (id string, err error)
	DeleteComment(ctx context.Context, tx pgx.Tx, id string) error
	RetractAsk(ctx context.Context, tx pgx.Tx, id, movedTo string) error
}

var changeKindMembers = map[string][]string{
	graphstore.KindRequirement: {"informed_by"},
	graphstore.KindCheck:       {"serves", "fields"},
	graphstore.KindAsk:         {"options", "multiple", "urgency", "asked_of"},
}

const replySeenSQL = `exists (select from graph_nodes n where n.kind = '` + graphstore.KindComment + `' and n.id = r.id::text
	and n.visibility = $3 and coalesce(cardinality(n.parties), 0) = 0)`

var changedPostSQL = map[string]string{
	graphstore.KindAsk: `select p.issue_key, ` + postSeenSQL + `, false, false,
		p.anchor is not null or p.block_id is not null or p.artifact_id is not null, ` + postShownSQL + `,
		p.author, p.question, p.state = '` + askrows.StateResolved + `', p.kind <> 'question',
		p.state = '` + askrows.StateAnswered + `' or exists (select from comments r where r.ask_id = p.id and r.deleted_at is null and ` + replySeenSQL + `)
		from ` + askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Anchor, askrows.BlockID, askrows.ArtifactID, askrows.Author,
		askrows.Question, askrows.State, askrows.Kind) + ` p where p.id = $1::uuid`,
	graphstore.KindComment: `select p.issue_key, ` + postSeenSQL + `, p.deleted_at is not null, p.answers is not null,
		p.anchor is not null or p.suggestion is not null or p.replies_to_block is not null or p.artifact_id is not null, ` + postShownSQL + `,
		p.author, p.body, false, false,
		exists (select from comments r where (r.reply_to = p.id or r.answers = p.id) and r.deleted_at is null and ` + replySeenSQL + `)
		from comments p where p.id = $1::uuid`,
}

type changedPost struct {
	author                  model.Actor
	words                   string
	ended, notQuestion, has bool
}

func (b *batch) changeKind(ctx context.Context, op NodeOperation) (nodeKey, error) {
	old, ok := parseNodeAddress(op.Node)
	post := false
	if !ok || old.kind == graphstore.KindSupersession {
		if old, post = postNodeOf(b.issue, op.Node); !post {
			return nodeKey{}, refuse(apicode.NodeOperationInput,
				"node %q is no address of a requirement or a check, dispatch://requirement/<uuid> or dispatch://check/<uuid>, "+
					"nor of an ask or a comment of %[2]s, dispatch://%[2]s/ask/<uuid> or dispatch://%[2]s/comment/<uuid>", op.Node, b.issue)
		}
	}
	var held graphstore.ConversationHeld
	var was changedPost
	var err error
	if post {
		was, err = b.lockChangedPost(ctx, old, op.Node)
	} else {
		held, err = b.lock(ctx, old)
	}
	if err != nil {
		return old, err
	}
	if err := changeKindInput(op, old); err != nil {
		return old, err
	}
	if err := b.refuseOldRevision(ctx, op, old); err != nil {
		return old, err
	}
	if post {
		err = refuseChangedPost(old, op.Node, was, b.writer)
	} else if err = refuseHeldState(op, old, held); err == nil {
		err = graphstore.ConversationStateRefusal(old.kind, old.id, &held, graphstore.StateGone, b.writer, false)
	}
	if err != nil {
		return old, err
	}
	if !post {
		values, err := currentValues(ctx, b.tx, old)
		if err != nil {
			return old, err
		}
		was.words = values[graphstore.AttributeText]
	}
	parent, err := b.treeParent(ctx, old)
	if err != nil {
		return old, err
	}
	made, err := b.makeInPlace(ctx, op, was.words, parent)
	if err != nil {
		return made, err
	}
	if err := b.moveChildren(ctx, old, made); err != nil {
		return made, err
	}
	return made, b.takeAway(ctx, old, made)
}

func changeKindInput(op NodeOperation, old nodeKey) error {
	switch {
	case !slices.Contains([]string{graphstore.KindAsk, graphstore.KindComment, graphstore.KindRequirement, graphstore.KindCheck}, op.Kind):
		return refuse(apicode.NodeOperationInput, "change_kind takes kind ask, comment, requirement or check")
	case op.Kind == old.kind:
		return refuse(apicode.NodeOperationInput, "%s is %s already: change_kind takes another kind", op.Node, article(old.kind))
	case op.Of != "":
		return refuse(apicode.NodeOperationInput, "change_kind takes no of")
	case op.Text != "":
		return refuse(apicode.NodeOperationInput, "change_kind takes no text: the item keeps its words")
	case op.Under != "" || op.After != "":
		return refuse(apicode.NodeOperationInput, "change_kind takes no under and no after: the item keeps its place")
	}
	for _, member := range []struct {
		name string
		set  bool
	}{
		{"serves", op.Serves != nil}, {"informed_by", op.InformedBy != nil}, {"fields", op.Fields != nil},
		{"options", op.Options != nil}, {"multiple", op.Multiple != nil}, {"urgency", op.Urgency != ""}, {"asked_of", op.AskedOf != nil},
	} {
		if member.set && !slices.Contains(changeKindMembers[op.Kind], member.name) {
			return refuse(apicode.NodeOperationInput, "change_kind to %s takes no %s", article(op.Kind), member.name)
		}
	}
	return nil
}

func (b *batch) lockChangedPost(ctx context.Context, key nodeKey, address string) (changedPost, error) {
	missing := refuse(apicode.NotFound, "no %s %s on issue %s that every reader of the issue sees", key.kind, address, b.issue)
	if uuid.Validate(key.id) != nil {
		return changedPost{}, missing
	}
	if err := store.ExecLockWait(ctx, b.tx, graphstore.NodeRowLockSQL, key.kind, key.id); err != nil {
		return changedPost{}, fmt.Errorf("lock the %s %s: %w", key.kind, key.id, err)
	}
	var was changedPost
	var issue *string
	var seen, deleted, answer, onText, shown bool
	var author []byte
	err := b.tx.QueryRow(ctx, changedPostSQL[key.kind], key.id, key.kind, graphstore.VisibilityProject, graphstore.StateGone).
		Scan(&issue, &seen, &deleted, &answer, &onText, &shown, &author, &was.words, &was.ended, &was.notQuestion, &was.has)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return changedPost{}, missing
	case err != nil:
		return changedPost{}, fmt.Errorf("read the %s %s: %w", key.kind, key.id, err)
	case issue == nil || *issue != b.issue || !seen:
		return changedPost{}, missing
	case deleted:
		return changedPost{}, refuse(apicode.NodeGone, "the comment %s is deleted, and a deleted comment takes no other kind", address)
	case answer:
		return changedPost{}, refuse(apicode.NodeOperationInput, "the comment %s is the answer of the comment it answers, and keeps its kind", address)
	case onText:
		return changedPost{}, refuse(apicode.NodeOperationInput,
			"the %s %s stands on a document's text, and only an ask or a comment on no text takes another kind", key.kind, address)
	case !shown:
		return changedPost{}, missing
	}
	if err := json.Unmarshal(author, &was.author); err != nil {
		return changedPost{}, fmt.Errorf("decode the author of the %s %s: %w", key.kind, key.id, err)
	}
	return was, nil
}

func refuseChangedPost(key nodeKey, address string, was changedPost, writer model.Actor) error {
	switch {
	case !was.author.SameAs(writer):
		return refuse(apicode.NotAuthor, "only the author of the %s %s may change its kind", key.kind, address)
	case was.ended:
		return refuse(apicode.NodeGone, "the ask %s is closed, and only an open ask takes another kind", address)
	case was.notQuestion:
		return refuse(apicode.NodeOperationInput, "the ask %s is no question, and only a question takes another kind", address)
	case was.has:
		return refuse(apicode.NodeHasReplies, "the %s %s has a reply or an answer, and neither can move to another thread: the %[1]s keeps its kind", key.kind, address)
	}
	return nil
}

func (b *batch) treeParent(ctx context.Context, key nodeKey) (nodeKey, error) {
	parent := nodeKey{kind: graphstore.KindIssue, id: b.issue}
	err := b.tx.QueryRow(ctx, graphstore.TreeParentSQL(`$1::text`, `$2::text`), key.kind, key.id).Scan(&parent.kind, &parent.id)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nodeKey{}, fmt.Errorf("read the node the %s %s stands under: %w", key.kind, key.id, err)
	}
	return parent, nil
}

func (b *batch) nodeAddress(key nodeKey) string {
	switch {
	case key.kind == graphstore.KindIssue:
		return "dispatch://" + b.issue
	case key.kind == graphstore.KindAsk || key.kind == graphstore.KindComment || key.kind == graphstore.KindMessage:
		return PostAddress(b.issue, key.kind, key.id)
	}
	return Address(key.kind, key.id)
}

func (b *batch) makeInPlace(ctx context.Context, op NodeOperation, words string, parent nodeKey) (nodeKey, error) {
	under := b.nodeAddress(parent)
	if graphstore.IsConversationKind(op.Kind) {
		return b.create(ctx, NodeOperation{
			Op: OpCreate, Kind: op.Kind, Text: words, Under: under, After: op.Node, Serves: op.Serves, InformedBy: op.InformedBy, Fields: op.Fields,
		})
	}
	switch {
	case parent.kind == graphstore.KindConstraint:
		return nodeKey{}, refuse(apicode.UnderInput, "%s stands under the constraint %s, and %s cannot stand under a constraint", op.Node, under, article(op.Kind))
	case parent.kind == graphstore.KindMessage && op.Kind == graphstore.KindComment:
		return nodeKey{}, refuse(apicode.UnderInput, "%s stands under the message %s, and a comment cannot stand under a message", op.Node, under)
	}
	var id string
	var err error
	if op.Kind == graphstore.KindAsk {
		id, err = b.posts.Ask(ctx, b.tx, words, op)
	} else {
		id, err = b.posts.Comment(ctx, b.tx, words)
	}
	if err != nil {
		return nodeKey{}, err
	}
	made := nodeKey{kind: op.Kind, id: id}
	position, err := b.place(ctx, made, parent, under, op.Node)
	if err != nil {
		return made, err
	}
	var tuples []graphstore.Tuple
	if parent.kind != graphstore.KindIssue {
		tuples = append(tuples, b.link(made, graphstore.LinkPartOf, parent.kind, parent.id, true))
	}
	b.placed[parent] = true
	return made, b.write(nil, append(tuples, b.value(made, graphstore.AttributePlace, position, true)))
}

func (b *batch) moveChildren(ctx context.Context, old, made nodeKey) error {
	placed, err := graphstore.CurrentIn(ctx, b.tx, old.kind, old.id, []string{graphstore.TuplePartOf})
	if err != nil {
		return err
	}
	approve := graphstore.MaySettleConversationNode(b.writer)
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	for _, tuple := range placed {
		child := nodeKey{kind: tuple.FromKind, id: tuple.FromID}
		if child.kind != graphstore.KindSupersession && !graphstore.IsTreeUnderKind(child.kind) {
			continue
		}
		if err := store.ExecLockWait(ctx, b.tx, graphstore.NodeRowLockSQL, child.kind, child.id); err != nil {
			return fmt.Errorf("lock the %s %s: %w", child.kind, child.id, err)
		}
		if graphstore.IsConversationKind(child.kind) {
			held, _, err := graphstore.ReadConversationNode(ctx, b.tx, child.kind, child.id)
			if err != nil {
				return err
			}
			if held.State == graphstore.StateGone {
				continue
			}
			if held.State == graphstore.StateSettled && !approve {
				node, err := b.stateNode(ctx, child, graphstore.StateProposed)
				if err != nil {
					return err
				}
				nodes = append(nodes, node)
			}
		}
		tuples = append(tuples,
			b.link(child, graphstore.LinkPartOf, old.kind, old.id, false), b.link(child, graphstore.LinkPartOf, made.kind, made.id, true))
	}
	if len(tuples) == 0 {
		return nil
	}
	return b.write(nodes, tuples)
}

func (b *batch) takeAway(ctx context.Context, old, made nodeKey) error {
	moved := b.link(old, graphstore.LinkMovedTo, made.kind, made.id, true)
	var nodes []graphstore.Node
	switch old.kind {
	case graphstore.KindComment:
		if err := b.posts.DeleteComment(ctx, b.tx, old.id); err != nil {
			return err
		}
	case graphstore.KindAsk:
		if err := b.posts.RetractAsk(ctx, b.tx, old.id, Written{Kind: made.kind, ID: made.id, Issue: b.issue}.Address()); err != nil {
			return err
		}
	default:
		node, err := b.stateNode(ctx, old, graphstore.StateGone)
		if err != nil {
			return err
		}
		nodes = append(nodes, node)
	}
	return b.write(nodes, []graphstore.Tuple{moved})
}
