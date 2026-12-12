package pmdoc

import (
	"encoding/json"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
)

// DisplayJSONWithSoftBreaks is the display tree of markdown read in mode, encoded as DisplayJSON
// encodes one, with each soft break read as a line break where lines is set, rather than as the
// space every display mode reads it as: the display read's own engine call (displayEngineRead)
// under mode's policy (displayPolicy) with that one field changed, and mode's steps after it
// (displayModeSteps). A read the engine cannot answer is the text's literal characters, as
// ReadForDisplay answers it.
//
// Only a test hook calls it (POST /api/v1/markdown/_test/display-tree): the dashboard's live view of
// an agent's turn reads a soft break as a line break, and no text the server serves is read so, so
// a browser check holds that view to the server's engine in the view's own mode through it.
func DisplayJSONWithSoftBreaks(markdown string, mode DisplayMode, lines bool) (json.RawMessage, error) {
	text := nulAsReplacement(LineFeeds(markdown))
	policy := displayPolicy(mode)
	if lines {
		policy.SoftBreaks = mdengine.SoftBreaksLine
	}
	doc, _, err := displayEngineRead(text, policy, false)
	if err != nil {
		doc = literalDocument(text)
	}
	return json.Marshal(displayModeSteps(doc, mode).toDisplayJSON())
}
