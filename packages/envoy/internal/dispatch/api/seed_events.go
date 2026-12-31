package api

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func SeedAskAnsweredPayload(ask model.Ask, changes model.ReferenceChanges, scope string) model.AskAnsweredEventPayload {
	return model.AskAnsweredEventPayload{AskEventPayload: model.NewAskEventPayload(ask, changes, scope)}
}
