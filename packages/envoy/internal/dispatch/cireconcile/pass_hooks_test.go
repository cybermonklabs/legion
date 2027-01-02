//go:build testhooks

package cireconcile

import (
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func setAfterHeadLocked(_ testing.TB, r *Reconciler, hook func(string, int, string)) {
	r.hooks.afterHeadLocked = hook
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
