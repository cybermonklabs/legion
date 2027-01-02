//go:build !testhooks

package outbox

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const needsHooks = "this test needs the outbox's test hooks: run it with -tags testhooks"

func setAfterRetryArmed(t testing.TB, _ *Outbox, _ func(time.Duration)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterIntentPassArmed(t testing.TB, _ *Outbox, _ func(time.Duration)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterListening(t testing.TB, _ *Outbox, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeServeWait(t testing.TB, _ *Outbox, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func addBeforeServeWait(t testing.TB, _ *Outbox, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeStandbyWait(t testing.TB, _ *Outbox, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setBeforeGateWait(t testing.TB, _ *Outbox, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterHoldRead(t testing.TB, _ *Deps, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterHoldLocked(t testing.TB, _ *Deps, _ func()) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterIntentSend(t testing.TB, _ *Deps, _ func(model.DeliveryIntent)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setAfterIntentHandOn(t testing.TB, _ *Deps, _ func(model.DeliveryIntent)) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setSendEndsTime(t testing.TB, _ *Deps, _ time.Duration) {
	t.Helper()
	t.Fatal(needsHooks)
}

func setStepsStandInLineAtOnce(t testing.TB, _ *store.Pool) {
	t.Helper()
	t.Fatal(needsHooks)
}

func ExpiryNoticeRefusal(context.Context, KeptLaneReader, envoybustest.StoredMessage) (string, error) {
	return "", errors.New(needsHooks)
}
