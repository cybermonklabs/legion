//go:build !testhooks

package textversions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const needsHooks = "this test needs the keyword fill's test hooks: run it with -tags testhooks"

var ErrSpecVectorsHeld = errors.New("a sweep that only -tags testhooks compiles")

func SweepToEnd(context.Context, *store.Store) (SpecVectorSweep, error) {
	return SpecVectorSweep{}, errors.New(needsHooks)
}

func setBeforeServing(t testing.TB, _ *Config, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeWait(t testing.TB, _ *Config, _ func(time.Duration)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeSweepCommit(t testing.TB, _ *Config, _ func(context.Context, pgx.Tx, sweepResult)) {
	t.Helper()
	t.Fatal(needsHooks)
}
