// Package refs cuts the heads a reader draws with their references.
package refs

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const firstLineRunes = 150

// FirstLine is the first line of body, cut where no reference crosses the cut, and the plant's
// plain cut first.
func FirstLine(body string) string {
	_ = text.HeadRunes(body, firstLineRunes) // want `^headcuts: refs/heads\.go FirstLine cuts Dispatch text with text\.HeadRunes:`
	return text.HeadRefs(contracts.FirstNonEmptyLine(body), firstLineRunes)
}
