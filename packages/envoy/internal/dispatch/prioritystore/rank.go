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

// RankAt allocates a key between the named neighbours, or at the end when neither is named.
// A create passes nil for held so RankAt takes the rank lock; a move passes the lock it already holds.
func RankAt(ctx context.Context, tx pgx.Tx, held *rankorder.Held, id, before, after string) (string, error) {
	if held == nil {
		lock, err := rankorder.Lock(ctx, tx, rankorder.PriorityList())
		if err != nil {
			return "", fmt.Errorf("lock priority rank allocation: %w", err)
		}
		held = &lock
	}
	var place rankorder.Place
	if before != "" {
		place.Before = &before
	}
	if after != "" {
		place.After = &after
	}
	key, err := rankorder.Allocate(ctx, tx, *held, id, place)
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

// Move allocates a key under the rank lock the caller already holds, writes it to the node
// and the log, and returns it. A missing id is ErrNoPriority and a bad neighbour is ErrRankNeighbor.
func Move(ctx context.Context, tx pgx.Tx, held rankorder.Held, id, before, after string, actor model.Actor, at time.Time) (string, error) {
	key, err := RankAt(ctx, tx, &held, id, before, after)
	if err != nil {
		return "", err
	}
	if err := SetAttributes(ctx, tx, id, map[string]string{AttributeRank: key}, actor, at); err != nil {
		return "", err
	}
	return key, nil
}
