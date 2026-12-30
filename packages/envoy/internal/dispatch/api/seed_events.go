package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SeedAskAnsweredPayload(ask model.Ask, changes model.ReferenceChanges, scope string) any {
	return core.AnswerTransition(model.Actor{}, nil, nil, core.AnswerOptions{}).Payload(model.NewAskEventPayload(ask, changes, scope))
}
