//go:build !testhooks

package cireconcile

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

const needsPassHooks = "this test sets a hook of the CI verify loop: run it with -tags testhooks"

func setAfterHeadLocked(t testing.TB, _ *Reconciler, _ func(string, int, string)) {
	t.Helper()
	t.Fatal(needsPassHooks)
}

func setBeforeAnswerWait(t testing.TB, _ *Reconciler, _ func(int)) {
	t.Helper()
	t.Fatal(needsPassHooks)
}

func setAfterTakenUp(t testing.TB, _ *Reconciler, _ func(contracts.CIHead, bool)) {
	t.Helper()
	t.Fatal(needsPassHooks)
}

func hearAfterTakenUp(t testing.TB, _ *Reconciler, _ func(contracts.CIHead, bool)) {
	t.Helper()
	t.Fatal(needsPassHooks)
}
