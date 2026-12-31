//go:build !testhooks

package embedqueue

import (
	"context"
	"errors"
	"testing"
	"time"
)

const needsHooks = "this test needs the embedding queue's test hooks: run it with -tags testhooks"

func ProcessBatch(context.Context, Deps) (succeeded, failed int, blocked, throttled bool, err error) {
	return 0, 0, false, false, errors.New(needsHooks)
}

func Cover(context.Context, Deps) error {
	return errors.New(needsHooks)
}

func withBeforeCoverageWait(t testing.TB, deps Deps, _ func(bool)) Deps {
	t.Helper()
	t.Fatal(needsHooks)
	return deps
}

func withBeforeScanWait(t testing.TB, deps Deps, _ func(time.Time, bool)) Deps {
	t.Helper()
	t.Fatal(needsHooks)
	return deps
}

func withBeforeScanRest(t testing.TB, deps Deps, _ func()) Deps {
	t.Helper()
	t.Fatal(needsHooks)
	return deps
}

func withAfterRecountInputsLocked(t testing.TB, deps CountsDeps, _ func()) CountsDeps {
	t.Helper()
	t.Fatal(needsHooks)
	return deps
}
