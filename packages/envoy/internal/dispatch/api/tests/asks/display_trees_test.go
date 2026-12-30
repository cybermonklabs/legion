//go:build testhooks

package asks_test

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func builtDisplayTree(sum [32]byte, markdown string, mode pmdoc.DisplayMode) json.RawMessage {
	return core.BuiltDisplayTreeUnderForTest(pmdoc.ServedSchema(), sum, markdown, mode)
}
