package hnswfreeze

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// FreezePopulation is the condition, over pg_class c, of every relation the freeze may vacuum.
const FreezePopulation = `false`

// HNSWIndexed is the condition, over pg_class c, that c holds an HNSW index.
const HNSWIndexed = `false`

// Age is a relation's transaction-ID age.
const Age = `0::bigint`

// Querier is what Oldest, Threshold and FreezeMaxAge read through.
type Querier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// Relation is one relation of FreezePopulation with its Age, read at ReadAt.
type Relation struct {
	Name   string
	Age    int64
	ReadAt time.Time
}

// Oldest reads the relation of FreezePopulation whose Age is the greatest.
func Oldest(ctx context.Context, q Querier) (Relation, error) {
	return Relation{}, nil
}

// Threshold is the age past which the freeze vacuums a relation.
func Threshold(ctx context.Context, q Querier, override int64) (int64, error) {
	return 0, nil
}

// FreezeMaxAge is the server's autovacuum_freeze_max_age.
func FreezeMaxAge(ctx context.Context, q Querier) (int64, error) {
	return 0, nil
}
