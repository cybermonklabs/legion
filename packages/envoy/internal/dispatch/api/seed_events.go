package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func SeedAskAnsweredPayload(ask model.Ask, changes model.ReferenceChanges, scope string) any {
	return model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, changes, scope)}
}
