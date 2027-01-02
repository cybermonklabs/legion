package prioritystore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rank"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
)

const rankKey = `attributes->>'` + AttributeRank + `' collate "C"`

// Ranks gives out the places of the priority list under the list's rank lock, which LockRanks takes and
// the transaction holds until it ends. A zero Ranks holds no lock and gives out no place.
type Ranks struct{ tx pgx.Tx }

// LockRanks takes the rank lock of the priority list. A write takes it before it reads for a write, or
// writes, any priority's row: a write that held a row while it waited here could wait for a move that
// waits for that row.
func LockRanks(ctx context.Context, tx pgx.Tx) (Ranks, error) {
	lock := store.AdvisoryLock{Key: "hashtext($1)", Arg: "priority-rank"}
	if err := store.LockRegistered(ctx, tx, lock, advisorystore.LockPriorityRank(), advisorystore.Exclusive); err != nil {
		return Ranks{}, fmt.Errorf("lock the ranks of the priority list: %w", err)
	}
	return Ranks{tx: tx}, nil
}

// At is a new rank for the priority id, between the priorities that after and before name. "" for
// either names none, and "" for both is the end of the list.
func (r Ranks) At(ctx context.Context, id, before, after string) (string, error) {
	var previous, next string
	var err error
	if after != "" {
		if previous, err = rankBoundary(ctx, r.tx, id, after); err != nil {
			return "", err
		}
	}
	if before != "" {
		if next, err = rankBoundary(ctx, r.tx, id, before); err != nil {
			return "", err
		}
	}
	if previous != "" && next != "" && previous >= next {
		return "", fmt.Errorf("%w: %s and %s are not in that order", ErrRankNeighbor, after, before)
	}
	return rank.Place(ctx, listRanks{q: r.tx, id: id}, previous, next)
}

// Move gives the priority id the rank that At answers.
func (r Ranks) Move(ctx context.Context, id, before, after string, actor model.Actor, at time.Time) (string, error) {
	key, err := r.At(ctx, id, before, after)
	if err != nil {
		return "", err
	}
	if err := SetAttributes(ctx, r.tx, id, AttributesPatch{Rank: &key}, actor, at); err != nil {
		return "", err
	}
	return key, nil
}

type listRanks struct {
	q  store.Queryer
	id string
}

func (l listRanks) Next(ctx context.Context, after, before string) (string, error) {
	if before == "" {
		return l.read(ctx, ` and `+rankKey+` > $2::text`, "", after)
	}
	return l.read(ctx, ` and `+rankKey+` > $2::text and `+rankKey+` < $3::text`, "", after, before)
}

func (l listRanks) Previous(ctx context.Context, before string) (string, error) {
	return l.read(ctx, ` and `+rankKey+` < $2::text`, " desc", before)
}

func (l listRanks) Last(ctx context.Context) (string, error) {
	return l.read(ctx, ` and attributes->>'`+AttributeRank+`' is not null`, " desc")
}

func (l listRanks) read(ctx context.Context, bounds, order string, args ...any) (string, error) {
	var key string
	err := l.q.QueryRow(ctx, `
		select `+rankKey+` from priority_nodes
		where kind = '`+KindPriority+`' and id <> $1`+bounds+`
		order by `+rankKey+order+`
		limit 1
	`, append([]any{l.id}, args...)...).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the ranks of the priority list beside %s: %w", l.id, err)
	}
	return key, nil
}

func rankBoundary(ctx context.Context, q store.Queryer, id, neighbor string) (string, error) {
	if neighbor == id {
		return "", fmt.Errorf("%w: %s must name another priority", ErrRankNeighbor, neighbor)
	}
	var key string
	err := q.QueryRow(ctx, `
		select coalesce(`+rankKey+`, '') from priority_nodes
		where kind = '`+KindPriority+`' and id = $1 and state = '`+StateLive+`'
	`, neighbor).Scan(&key)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: %s is no priority", ErrRankNeighbor, neighbor)
	}
	if err != nil {
		return "", fmt.Errorf("read the order of priority %s: %w", neighbor, err)
	}
	if key == "" {
		return "", fmt.Errorf("%w: %s holds no order", ErrRankNeighbor, neighbor)
	}
	return key, nil
}
