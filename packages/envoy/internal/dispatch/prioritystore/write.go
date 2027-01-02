package prioritystore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Create writes a new live priority. It refuses the id of one that the store holds, also of a removed one.
func Create(ctx context.Context, tx pgx.Tx, id string, values Attributes, actor model.Actor, at time.Time) error {
	patch := AttributesPatch{Title: &values.Title, Description: &values.Description, Owner: &values.Owner, Rank: &values.Rank}
	target := targetOf(id)
	target.Make, target.New = &graphstore.NewNode{At: at, By: actor}, true
	return changePriority(ctx, tx, target, func(graphstore.HeldNode) (graphstore.NodeChange, error) {
		return patchOf(id, patch, actor, at, valueTuple(id, AttributeVisibility, VisibilityProject, actor, at), valueTuple(id, AttributeState, StateLive, actor, at))
	})
}

// SetAttributes sets the fields that patch names on a live priority.
func SetAttributes(ctx context.Context, tx pgx.Tx, id string, patch AttributesPatch, actor model.Actor, at time.Time) error {
	if patch == (AttributesPatch{}) {
		return nil
	}
	return changePriority(ctx, tx, targetOf(id), func(held graphstore.HeldNode) (graphstore.NodeChange, error) {
		if held.State != StateLive {
			return graphstore.NodeChange{}, graphstore.ErrNoNode
		}
		return patchOf(id, patch, actor, at)
	})
}

// SetState removes a live priority, or brings any priority back to live.
func SetState(ctx context.Context, tx pgx.Tx, id, state string, actor model.Actor, at time.Time) error {
	return changePriority(ctx, tx, targetOf(id), func(held graphstore.HeldNode) (graphstore.NodeChange, error) {
		if held.State != StateLive && state != StateLive {
			return graphstore.NodeChange{}, graphstore.ErrNoNode
		}
		return graphstore.NodeChange{State: state, Tuples: []graphstore.Tuple{valueTuple(id, AttributeState, state, actor, at)}}, nil
	})
}

func Advance(ctx context.Context, tx pgx.Tx, issueKey, id string, actor model.Actor, at time.Time) error {
	return relate(ctx, tx, issueKey, id, true, actor, at)
}

func Retract(ctx context.Context, tx pgx.Tx, issueKey, id string, actor model.Actor, at time.Time) error {
	return relate(ctx, tx, issueKey, id, false, actor, at)
}

func relate(ctx context.Context, tx pgx.Tx, issueKey, id string, asserted bool, actor model.Actor, at time.Time) error {
	if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{
		FromKind: KindIssue, FromID: issueKey, Kind: graphstore.LinkAdvances,
		ToKind: KindPriority, ToID: id,
		At: at, Who: actor, SourceEvent: NoEvent, Asserted: asserted,
	}}); err != nil {
		return fmt.Errorf("relate %s to priority %s: %w", issueKey, id, err)
	}
	return nil
}

func targetOf(id string) graphstore.NodeTarget {
	return graphstore.NodeTarget{Type: graphstore.TypePriority, ID: id}
}

func changePriority(ctx context.Context, tx pgx.Tx, target graphstore.NodeTarget, judge func(graphstore.HeldNode) (graphstore.NodeChange, error)) error {
	_, _, err := graphstore.ChangeNode(ctx, tx, target, judge)
	switch {
	case errors.Is(err, graphstore.ErrNodeExists):
		err = ErrPriorityExists
	case errors.Is(err, graphstore.ErrNoNode):
		err = ErrNoPriority
	}
	if err != nil {
		return fmt.Errorf("write priority %s: %w", target.ID, err)
	}
	return nil
}

func patchOf(id string, patch AttributesPatch, actor model.Actor, at time.Time, facts ...graphstore.Tuple) (graphstore.NodeChange, error) {
	attributes, err := json.Marshal(patch)
	if err != nil {
		return graphstore.NodeChange{}, fmt.Errorf("encode the attributes: %w", err)
	}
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
			facts = append(facts, valueTuple(id, field.name, *field.value, actor, at))
		}
	}
	return graphstore.NodeChange{Attributes: attributes, Tuples: facts}, nil
}

func valueTuple(id, attribute, value string, actor model.Actor, at time.Time) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: KindPriority, FromID: id, Attribute: attribute,
		ToKind: KindValue, ToID: value,
		At: at, Who: actor, SourceEvent: NoEvent, Asserted: true,
	}
}
