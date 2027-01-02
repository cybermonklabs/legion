package conversationnodes

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

func (b *batch) supersede(ctx context.Context, op NodeOperation) (nodeKey, error) {
	switch {
	case op.Node != "" || op.Revision != "" || op.Text != "" || op.After != "" || op.Serves != nil || op.InformedBy != nil || op.Fields != nil:
		return nodeKey{}, refuse(apicode.NodeOperationInput, "a create of a supersession takes kind, under and of alone")
	case op.Of != "" && op.Of != graphstore.OfAnswer:
		return nodeKey{}, refuse(apicode.NodeOperationInput, "of %q is none of answer: leave it out to supersede the node under names", op.Of)
	}
	key := nodeKey{kind: op.Kind, id: uuid.NewString()}
	head, err := b.parseSource(key, op.Under)
	if err != nil {
		return key, err
	}
	shown := false
	if !graphstore.IsConversationKind(head.kind) {
		if shown, err = treeParentShown(ctx, b.tx, b.issue, head); err != nil {
			return key, err
		}
	}
	if !shown {
		return key, needsSource(key, op.Under)
	}
	var values []graphstore.Tuple
	if op.Of == graphstore.OfAnswer {
		if err := b.refuseNoAnswer(ctx, op.Under, head); err != nil {
			return key, err
		}
		values = append(values, b.value(key, graphstore.AttributeOf, graphstore.OfAnswer, true))
	}
	if err := b.writeNew(graphstore.TypeSupersession, key, head, graphstore.StateProposed, values); err != nil {
		return key, err
	}
	return key, b.refuseSecondSupersession(ctx, key)
}

func (b *batch) refuseNoAnswer(ctx context.Context, under string, head nodeKey) error {
	if head.kind != graphstore.KindAsk {
		return refuse(apicode.NodeOperationInput, "of answer needs as under an ask, and %s is %s", under, article(head.kind))
	}
	var answered bool
	if err := b.judged.QueryRow(ctx, `
		select coalesce((select t.asserted from graph_tuples t
			where t.from_kind = $1 and t.from_id = $2 and t.kind = $3 and t.to_kind = $4
			order by t.seq desc limit 1), false)
	`, head.kind, head.id, graphstore.TupleAnsweredAt, graphstore.KindValue).Scan(&answered); err != nil {
		return fmt.Errorf("read whether the ask %s is answered: %w", head.id, err)
	}
	if !answered {
		return refuse(apicode.NodeNeedsSource, "the ask %s holds no answer now, so no answer of it is superseded: leave of out to supersede the ask", under)
	}
	return nil
}

func supersedesAnswerSQL(mark string) string {
	return `exists (select 1 from graph_tuples f where f.from_kind = '` + graphstore.KindSupersession + `' and f.from_id = ` + mark + `
		and f.kind = '` + graphstore.AttributeOf + `')`
}

var secondSupersessionSQL = `
	select other.from_id
	from graph_tuples held
	join graph_tuples other on other.to_kind = any(` + graphstore.PostKindsSQL(graphstore.PostKindSQL("held.to_kind")) + `) and other.to_id = held.to_id and other.kind = held.kind
		and other.from_kind = held.from_kind and other.from_id <> held.from_id and other.to_kind <> '` + graphstore.KindValue + `'
	join graph_nodes n on n.kind = other.from_kind and n.id = other.from_id and n.state <> '` + graphstore.StateGone + `'
	cross join lateral (select ` + supersedesAnswerSQL("held.from_id") + ` as answer) head
	where held.from_kind = '` + graphstore.KindSupersession + `' and held.from_id = $1 and held.kind = '` + graphstore.TuplePartOf + `'
	  and ` + supersedesAnswerSQL("other.from_id") + ` = head.answer
	  and not (head.answer and exists (
		select 1 from graph_tuples a
		where a.from_kind = held.to_kind and a.from_id = held.to_id and a.kind = '` + graphstore.TupleAnsweredAt + `'
		  and a.to_kind = '` + graphstore.KindValue + `' and a.asserted
		  and a.seq > least(held.seq, other.seq) and a.seq < greatest(held.seq, other.seq)))
	limit 1`

func (b *batch) refuseSecondSupersession(ctx context.Context, key nodeKey) error {
	var other string
	switch err := b.judged.QueryRow(ctx, secondSupersessionSQL, key.id).Scan(&other); {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the other supersessions of the head of %s: %w", key.id, err)
	}
	if shown, err := seenByEveryReader(ctx, b.tx, nodeKey{kind: key.kind, id: other}); err != nil {
		return err
	} else if !shown {
		return refuse(apicode.SupersessionExists,
			"another supersession stands on this head, and a head takes one that is not gone: whoever reads that one settles it or deletes it first")
	}
	return refuse(apicode.SupersessionExists,
		"the supersession %s stands on this head, and a head takes one that is not gone: settle that one to agree to it, or delete it first",
		Address(key.kind, other))
}
