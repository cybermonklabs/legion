// Package indexertest is a Stepper only package api's test files import.
package indexertest

import (
	"context"

	"github.com/jackc/pgx/v5/pgxpool"
)

// Pool is the pool the fake reads.
var Pool *pgxpool.Pool

// Stepper is a test's Stepper.
type Stepper struct{}

func (Stepper) Step(ctx context.Context) error {
	var held string
	return Pool.QueryRow(ctx, "select a from fake_stepper").Scan(&held)
}
