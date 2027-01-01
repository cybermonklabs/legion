//go:build testhooks

package cireconcile

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func setAfterExpiryCheck(_ testing.TB, r *Reconciler, hook func()) {
	r.hooks.afterExpiryCheck = hook
}

func setAfterHeadsListed(_ testing.TB, r *Reconciler, hook func([]unreadHead)) {
	r.hooks.afterHeadsListed = hook
}

func setAfterHeadLocked(_ testing.TB, r *Reconciler, hook func(string, int, string)) {
	r.hooks.afterHeadLocked = hook
}

func setBeforeClear(_ testing.TB, r *Reconciler, hook func(unreadHead)) {
	r.hooks.beforeClear = hook
}

func setBeforeAnswerWait(_ testing.TB, r *Reconciler, hook func(int)) {
	r.hooks.beforeAnswerWait = hook
}

func setAfterTakenUp(_ testing.TB, r *Reconciler, hook func(contracts.CIHead, bool)) {
	r.hooks.afterTakenUp = hook
}

func hearAfterTakenUp(_ testing.TB, r *Reconciler, hear func(contracts.CIHead, bool)) {
	before := r.hooks.afterTakenUp
	r.hooks.afterTakenUp = func(head contracts.CIHead, read bool) {
		before(head, read)
		hear(head, read)
	}
}
