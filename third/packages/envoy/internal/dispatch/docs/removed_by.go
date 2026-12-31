package docs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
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

func answerDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, after *pmdoc.SparseDocument, lost func(blockID string) bool, by dropper, standing bool) error {
	if !by.person {
		return refuseDroppedAnsweredAsks(ctx, q, artifactID, after, lost, standing)
	}
	return stageDroppedAnsweredAsks(ctx, q, artifactID, lost, by, standing)
}

func stageDroppedAnsweredAsks(ctx context.Context, q store.Queryer, artifactID string, lost func(blockID string) bool, by dropper, standing bool) error {
	ledger := ledgerFrom(ctx)
	if by.remover == "" || !graphstore.AddressFits(by.remover) || ledger == nil {
		return nil
	}
	rows, err := q.Query(ctx, `
		select k.id::text, k.block_id from `+askrows.Unchecked(askrows.ID, askrows.BlockID, askrows.BlockArtifactID, askrows.RowState)+` k
		where k.block_artifact_id = $1 and k.row_state = 'answered' and k.block_id is not null
		  and (not $2 or exists (
			select 1 from document_blocks d
			where d.artifact_id = k.block_artifact_id and d.block_id = k.block_id and d.type = any($3::text[])))
		order by k.block_id
	`, artifactID, standing, pmdoc.WaitingTypes())
	if err != nil {
		return fmt.Errorf("read the answered asks a person's write removes: %w", err)
	}
	asks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var ask [2]string
		err := row.Scan(&ask[0], &ask[1])
		return ask, err
	})
	if err != nil {
		return fmt.Errorf("read the answered asks a person's write removes: %w", err)
	}
	at := time.Now().UTC()
	for _, ask := range asks {
		if !lost(ask[1]) {
			continue
		}
		if ledger.holdsRemoval(artifactID, ask[0]) {
			continue
		}
		ledger.stageRemoval(artifactID, ask[0], heldRemoval{person: by.remover, actor: by.actor.Recorded(), at: at})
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
	return stageRoomRemovals(ctx, q, artifactID, openAskBlockIDs(live), person, author)
}

func holdRoomRemovalAskBlocks(ctx context.Context, q store.Queryer, artifactID string, held map[string]struct{}, authors []model.Actor) error {
	if held == nil {
		return nil
	}
	person, author := versionPerson(authors, "")
	if person == "" {
		return nil
	}
	return stageRoomRemovals(ctx, q, artifactID, held, person, author)
}

func holdRoomReadRemovals(ctx context.Context, q store.Queryer, artifactID string, versioned *pmdoc.Node, authors []model.Actor) error {
	write := joinedLiveWrite(ctx, artifactID)
	if write == nil || len(write.updates) == 0 {
		return holdRoomRemovals(ctx, q, artifactID, versioned, authors)
	}
	return holdRoomRemovalAskBlocks(ctx, q, artifactID, write.readAskBlocks, authors)
}

func stageRoomRemovals(ctx context.Context, q store.Queryer, artifactID string, held map[string]struct{}, person string, author model.Actor) error {
	return stageDroppedAnsweredAsks(ctx, q, artifactID, func(blockID string) bool {
		_, kept := held[blockID]
		return !kept
	}, dropper{person: true, remover: person, actor: author}, true)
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
