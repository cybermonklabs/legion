//go:build testhooks

package cievents

import (
	"context"
	"time"
)

type repairHooks struct {
	Now               func() time.Time
	stopBeforePublish func() bool
	publishRefused    func() error
	beforeEachAnswer  func()
	stopAfterStore    func() bool
}

func (h *repairHooks) aroundNow(now time.Time) time.Time {
	if h.Now == nil {
		return now
	}
	return h.Now()
}

func (h *repairHooks) aroundStored(answers []storedAnswer) []storedAnswer {
	if h.stopBeforePublish != nil && h.stopBeforePublish() {
		return nil
	}
	return answers
}

func (h *repairHooks) aroundPublish(publish publishAnswers) publishAnswers {
	return func(ctx context.Context, stop *streamStop, answers []storedAnswer, mayGoOn func() bool) ([]string, error) {
		if h.publishRefused != nil {
			if err := h.publishRefused(); err != nil {
				return nil, err
			}
		}
		published, err := publish(ctx, stop, answers, mayGoOn)
		if len(published) != 0 && h.stopAfterStore != nil && h.stopAfterStore() {
			return nil, err
		}
		return published, err
	}
}

func (h *repairHooks) runBeforeAnswer() {
	if h.beforeEachAnswer != nil {
		h.beforeEachAnswer()
	}
}

type turnHooks struct{ turnTaken func() }

func (h *turnHooks) runAfterTurn() {
	if h.turnTaken != nil {
		h.turnTaken()
	}
}
