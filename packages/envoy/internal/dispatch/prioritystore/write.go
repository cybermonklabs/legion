package prioritystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Write writes nodes and appends their facts through the graph store's one writer, inside the
// caller's transaction. The node write takes each row before its tuples are appended, ordering
// the commits of facts of one node. Each node carries its whole typed attributes object.
func Write(ctx context.Context, tx pgx.Tx, nodes []Node, tuples []Tuple) error {
	written := make([]graphstore.Node, len(nodes))
	for index, node := range nodes {
		written[index] = graphstore.Node{
			Kind: node.Kind, ID: node.ID, Supertag: node.Supertag,
			Visibility: node.Visibility, State: node.State, Attributes: node.Attributes,
			MadeAt: node.MadeAt, MadeBy: node.MadeBy, SourceEvent: node.SourceEvent,
		}
	}
	if err := graphstore.Write(ctx, tx, written, tuples); err != nil {
		return fmt.Errorf("write priorities: %w", err)
	}
	return nil
}

// Create writes a priority and all its initial facts. Every create takes the rank allocation
// lock before checking the id, so concurrent creates cannot both pass that check.
func Create(ctx context.Context, tx pgx.Tx, id string, values Attributes, actor model.Actor, at time.Time) error {
	if err := lockRankAllocation(ctx, tx); err != nil {
		return err
	}
	var held bool
	if err := tx.QueryRow(ctx, `
		select exists (select 1 from graph_nodes where kind = '`+KindPriority+`' and id = $1)
	`, id).Scan(&held); err != nil {
		return fmt.Errorf("read whether priority %s is written: %w", id, err)
	}
	if held {
		return fmt.Errorf("write priority %s: %w", id, ErrPriorityExists)
	}
	tuples := make([]Tuple, 0, 6)
	tuples = append(tuples,
		valueTuple(id, AttributeVisibility, VisibilityProject, actor, at),
		valueTuple(id, AttributeState, StateLive, actor, at))
	all := AttributesPatch{Title: &values.Title, Description: &values.Description, Owner: &values.Owner, Rank: &values.Rank}
	return Write(ctx, tx, []Node{{
		Kind: KindPriority, ID: id, Supertag: KindPriority,
		Visibility: VisibilityProject, State: StateLive, Attributes: values,
		MadeAt: at, MadeBy: actor, SourceEvent: NoEvent,
	}}, appendAttributeTuples(tuples, id, all, actor, at))
}

// SetAttributes locks the priority, applies the patch to its whole attributes object, and writes
// that object with one value tuple for each named field. A missing or gone priority is refused.
func SetAttributes(ctx context.Context, tx pgx.Tx, id string, patch AttributesPatch, actor model.Actor, at time.Time) error {
	if patch == (AttributesPatch{}) {
		return nil
	}
	node, err := lockedNode(ctx, tx, id, liveRow)
	if err != nil {
		return err
	}
	for _, field := range [...]struct {
		value *string
		held  *string
	}{
		{patch.Title, &node.Attributes.Title},
		{patch.Description, &node.Attributes.Description},
		{patch.Owner, &node.Attributes.Owner},
		{patch.Rank, &node.Attributes.Rank},
	} {
		if field.value != nil {
			*field.held = *field.value
		}
	}
	var tuples [4]Tuple
	return Write(ctx, tx, []Node{node}, appendAttributeTuples(tuples[:0], id, patch, actor, at))
}

// SetState states the write's state at its own time, preserving the row's creation time and
// writer. Restoring is the only write admitted on a gone priority.
func SetState(ctx context.Context, tx pgx.Tx, id, state string, actor model.Actor, at time.Time) error {
	rows := liveRow
	if state == StateLive {
		rows = anyRow
	}
	node, err := lockedNode(ctx, tx, id, rows)
	if err != nil {
		return err
	}
	node.State = state
	return Write(ctx, tx, []Node{node}, []Tuple{valueTuple(id, AttributeState, state, actor, at)})
}

// Advance states an issue's relation to a priority. The caller holds the issue's row lock and
// checks that the issue exists and the priority is live.
func Advance(ctx context.Context, tx pgx.Tx, issueKey, id string, actor model.Actor, at time.Time) error {
	return relate(ctx, tx, issueKey, id, true, actor, at)
}

// Retract ends Advance's relation by appending a retraction, never changing an existing tuple.
func Retract(ctx context.Context, tx pgx.Tx, issueKey, id string, actor model.Actor, at time.Time) error {
	return relate(ctx, tx, issueKey, id, false, actor, at)
}

func relate(ctx context.Context, tx pgx.Tx, issueKey, id string, asserted bool, actor model.Actor, at time.Time) error {
	return Write(ctx, tx, nil, []Tuple{{
		FromKind: KindIssue, FromID: issueKey, Kind: RelationAdvances,
		ToKind: KindPriority, ToID: id,
		At: at, Who: actor, SourceEvent: NoEvent, Asserted: asserted,
	}})
}

// liveRow admits every named write but a restore, which reaches gone rows through anyRow.
const (
	liveRow = ` and state = '` + StateLive + `'`
	anyRow  = ``
)

// lockedNode takes the same row lock as the graph store's node update. A second writer reads
// the first writer's committed attributes, including the liveRow guard, before changing them.
func lockedNode(ctx context.Context, tx pgx.Tx, id, rows string) (Node, error) {
	node, err := scanNode(tx.QueryRow(ctx, `
		select `+nodeColumns+`
		from graph_nodes
		where kind = '`+KindPriority+`' and id = $1`+rows+`
		for no key update
	`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return Node{}, fmt.Errorf("write priority %s: %w", id, ErrNoPriority)
	}
	if err != nil {
		return Node{}, fmt.Errorf("write priority %s: %w", id, err)
	}
	return node, nil
}

// Preserve name order so existing history reads see multi-attribute writes in the same order.
func appendAttributeTuples(tuples []Tuple, id string, patch AttributesPatch, actor model.Actor, at time.Time) []Tuple {
	for _, field := range [...]struct {
		name  string
		value *string
	}{
		{AttributeDescription, patch.Description},
		{AttributeOwner, patch.Owner},
		{AttributeRank, patch.Rank},
		{AttributeTitle, patch.Title},
	} {
		if field.value != nil {
			tuples = append(tuples, valueTuple(id, field.name, *field.value, actor, at))
		}
	}
	return tuples
}

func valueTuple(id, attribute, value string, actor model.Actor, at time.Time) Tuple {
	return Tuple{
		FromKind: KindPriority, FromID: id, Kind: attribute,
		ToKind: KindValue, ToID: value,
		At: at, Who: actor, SourceEvent: NoEvent, Asserted: true,
	}
}
