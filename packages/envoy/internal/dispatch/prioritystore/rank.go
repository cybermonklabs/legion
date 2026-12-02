package prioritystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/rankorder"
)

// RankAt answers the order key one priority takes between two of its neighbours, and takes the
// allocation lock first so two moves cannot allocate the same key. Before names the priority
// this one lands above; after names the one it lands below. An empty neighbour is omitted;
// naming neither puts the priority last.
//
// The id is left out of its own neighbourhood. It need not exist yet: a caller about to create
// a priority passes the id it is about to write.
func RankAt(ctx context.Context, tx pgx.Tx, id, before, after string) (string, error) {
	held, err := rankorder.Lock(ctx, tx, rankorder.PriorityList())
	if err != nil {
		return "", fmt.Errorf("lock priority rank allocation: %w", err)
	}
	var place rankorder.Place
	if before != "" {
		place.Before = &before
	}
	if after != "" {
		place.After = &after
	}
	key, err := rankorder.Allocate(ctx, tx, held, id, place)
	if err == nil {
		return key, nil
	}
	if errors.Is(err, rankorder.ErrNotOrdered) {
		return "", fmt.Errorf("%w: %s and %s are not in that order", ErrRankNeighbor, after, before)
	}
	var neighbour *rankorder.NeighbourError
	if errors.As(err, &neighbour) {
		switch neighbour.Err {
		case rankorder.ErrNeighbourIsSelf:
			return "", fmt.Errorf("%w: %s must name another priority", ErrRankNeighbor, neighbour.ID)
		case rankorder.ErrNoNeighbour, rankorder.ErrNeighbourOutside:
			return "", fmt.Errorf("%w: %s is no priority", ErrRankNeighbor, neighbour.ID)
		case rankorder.ErrNeighbourUnkeyed:
			return "", fmt.Errorf("%w: %s holds no order", ErrRankNeighbor, neighbour.ID)
		}
	}
	return "", err
}

// Move writes one priority's order: the key RankAt answers for the neighbours named, onto the
// node row and into the log, in the caller's one transaction. It answers the key it wrote, which
// is what the route hands back. An id the store does not hold is ErrNoPriority, and a neighbour
// it does not hold is ErrRankNeighbor.
func Move(ctx context.Context, tx pgx.Tx, id, before, after string, actor model.Actor, at time.Time) (string, error) {
	key, err := RankAt(ctx, tx, id, before, after)
	if err != nil {
		return "", err
	}
	if err := SetAttributes(ctx, tx, id, map[string]string{AttributeRank: key}, actor, at); err != nil {
		return "", err
	}
	return key, nil
}
