//go:build testhooks

package cireconcile

import (
	"github.com/sjawhar/envoy/internal/contracts"
)

type passHooks struct {
	afterHeadLocked  func(repo string, number int, sha string)
	beforeAnswerWait func(running int)
	afterTakenUp     func(head contracts.CIHead, read bool)
}

func (h passHooks) runAfterHeadLocked(repo string, number int, sha string) {
	if h.afterHeadLocked != nil {
		h.afterHeadLocked(repo, number, sha)
	}
}

func (h passHooks) runBeforeAnswerWait(running int) {
	if h.beforeAnswerWait != nil {
		h.beforeAnswerWait(running)
	}
}

func (h passHooks) runAfterTakenUp(head contracts.CIHead, read bool) {
	if h.afterTakenUp != nil {
		h.afterTakenUp(head, read)
	}
}
