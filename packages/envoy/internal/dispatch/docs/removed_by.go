package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type dropper struct {
	person  bool
	remover string
	actor   model.Actor
}

func dropperOf(ctx context.Context, actor model.Actor) dropper {
	if !writtenByPerson(ctx, actor) {
		return dropper{actor: actor}
	}
	return dropper{person: true, remover: personOf(actor), actor: actor}
}

func personOf(actor model.Actor) string {
	if actor.Kind == "user" {
		return model.CanonicalLogin(actor.ID)
	}
	if actor.Owner != nil {
		return model.CanonicalLogin(*actor.Owner)
	}
	return ""
}

type heldRemoval struct {
	person string
	actor  model.Actor
	at     time.Time
}

func answerDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.Node, lost func(blockID string) bool, by dropper, standing bool) error {
	if by.person && !holdsRemovals(ctx, by) {
		return nil
	}
	answered, err := readAnsweredAskRows(ctx, q, artifactID)
	if err != nil {
		return err
	}
	return answerDroppedAsks(ctx, artifactID, answered, after, lost, by, standing)
}

func holdsRemovals(ctx context.Context, by dropper) bool {
	return by.remover != "" && graphstore.AddressFits(by.remover) && ledgerFrom(ctx) != nil
}

func answerDroppedAsks(ctx context.Context, artifactID string, answered []answeredAskRow, after *pmdoc.Node, lost func(blockID string) bool, by dropper, standing bool) error {
	if !by.person {
		return refuseDroppedAsks(answered, after, lost, standing)
	}
	if !holdsRemovals(ctx, by) {
		return nil
	}
	ledger := ledgerFrom(ctx)
	at := time.Now().UTC()
	for _, ask := range answered {
		if (standing && !ask.stands) || !lost(ask.block) {
			continue
		}
		if _, held := ledger.removals[artifactID][ask.ask]; held {
			continue
		}
		if ledger.removals == nil {
			ledger.removals = map[string]map[string]heldRemoval{}
		}
		if ledger.removals[artifactID] == nil {
			ledger.removals[artifactID] = map[string]heldRemoval{}
		}
		ledger.removals[artifactID][ask.ask] = heldRemoval{person: by.remover, actor: by.actor.Recorded(), at: at}
	}
	return nil
}

func holdRoomRemovals(ctx context.Context, q store.Queryer, artifactID string, live *pmdoc.Node, authors []model.Actor) error {
	if live == nil {
		return nil
	}
	person, author := versionPerson(authors, "")
	if person == "" {
		return nil
	}
	held := openAskBlockIDs(live)
	return answerDroppedAnsweredAsks(ctx, q, artifactID, live, func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, dropper{person: true, remover: person, actor: author}, true)
}

func roomReadTree(ctx context.Context, artifactID string, versioned *pmdoc.Node) *pmdoc.Node {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || len(write.updates) == 0 {
		return versioned
	}
	return write.readTree
}

func removalsOf(ctx context.Context, artifactID string) graphstore.Uncaused {
	ledger := ledgerFrom(ctx)
	if ledger == nil || len(ledger.removals[artifactID]) == 0 {
		return graphstore.Uncaused{}
	}
	held := ledger.removals[artifactID]
	delete(ledger.removals, artifactID)
	var nodes []graphstore.Node
	var tuples []graphstore.Tuple
	people := map[string]bool{}
	for _, ask := range slices.Sorted(maps.Keys(held)) {
		removal := held[ask]
		if !people[removal.person] {
			people[removal.person] = true
			nodes = append(nodes, graphstore.PersonNode(removal.person, removal.actor, removal.at, graphstore.NoEvent))
		}
		tuples = append(tuples, graphstore.Tuple{
			FromKind: graphstore.KindAsk, FromID: ask, Kind: graphstore.TupleRemovedBy,
			ToKind: graphstore.KindPerson, ToID: removal.person,
			At: removal.at, Who: removal.actor, SourceEvent: graphstore.NoEvent, Asserted: true,
		})
	}
	return graphstore.PlanUncaused(nodes, tuples)
}

func queueRemovals(ctx context.Context, tx pgx.Tx, artifactID string) (graphstore.Uncaused, error) {
	removals := removalsOf(ctx, artifactID)
	if len(removals.Nodes) == 0 && len(removals.Tuples) == 0 {
		return graphstore.Uncaused{}, nil
	}
	if err := write(ctx, tx, func(b *store.WriteBatch) error {
		graphstore.QueueNodes(b, removals)
		return nil
	}); err != nil {
		return graphstore.Uncaused{}, fmt.Errorf("state the removals of the answered asks of %s: %w", artifactID, err)
	}
	return removals, nil
}
