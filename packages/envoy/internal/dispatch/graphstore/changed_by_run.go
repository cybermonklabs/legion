package graphstore

import (
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PlanChangedForRun(ctx context.Context, at time.Time, by model.Actor, node func() (Node, error)) (Uncaused, error) {
	if store.RunOf(ctx) == "" {
		return Uncaused{}, nil
	}
	changed, err := node()
	if err != nil {
		return Uncaused{}, err
	}
	write := PlanUncaused([]Node{changed}, nil)
	write.changes = []runChange{{kind: changed.Kind, id: changed.ID, at: at, by: by}}
	return write, nil
}

type runChange struct {
	kind, id string
	at       time.Time
	by       model.Actor
}

func changedByRunMarks(run string, nodes []Node, changes []runChange, tuples []Tuple) []Tuple {
	if run == "" {
		return nil
	}
	var marks []Tuple
	mark := func(kind, id string, at time.Time, who model.Actor, event int64) {
		marks = append(marks, Tuple{
			FromKind: kind, FromID: id, Kind: TupleChangedByRun, ToKind: KindInteraction, ToID: run,
			At: at, Who: who, SourceEvent: event, Asserted: true,
		})
	}
	for _, node := range nodes {
		if node.Changed {
			mark(node.Kind, node.ID, node.MadeAt, node.MadeBy, node.SourceEvent)
		}
	}
	for _, change := range changes {
		mark(change.kind, change.id, change.at, change.by, NoEvent)
	}
	for _, tuple := range tuples {
		if !tuple.Changes || slices.ContainsFunc(marks, func(marked Tuple) bool {
			return marked.FromKind == tuple.FromKind && marked.FromID == tuple.FromID
		}) {
			continue
		}
		mark(tuple.FromKind, tuple.FromID, tuple.At, tuple.Who, tuple.SourceEvent)
	}
	return marks
}
