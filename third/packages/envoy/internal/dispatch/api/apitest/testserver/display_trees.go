//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func EventDisplayTrees(event model.Event) map[string]json.RawMessage {
	reader := texttrees.Built(context.Background(), true)
	events := []model.Event{event}
	core.AttachEventTreesForTest(events, reader)
	reader.Resolve()
	return events[0].Trees
}
