//go:build testhooks

package asks_test

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func builtDisplayTree(sum [32]byte, markdown string, mode pmdoc.DisplayMode) json.RawMessage {
	return texttrees.BuildUnder(pmdoc.ServedSchema(), sum, markdown, mode)
}
