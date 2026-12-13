package pmdoc

import "encoding/json"

// DisplayJSONWithSoftBreaks is the display tree of markdown read in mode, encoded as DisplayJSON
// encodes one, with each soft break read as a line break where lines is set, rather than as the
// space every display mode reads it as: the display read's one driver (readForDisplay), whose tree
// for an empty text is a document of one empty paragraph, where DisplayJSON answers none.
//
// Only a test hook calls it (POST /api/v1/markdown/_test/display-tree): the dashboard's live view of
// an agent's turn reads a soft break as a line break, and no text the server serves is read so, so
// a browser check holds that view to the server's engine in the view's own mode through it.
func DisplayJSONWithSoftBreaks(markdown string, mode DisplayMode, lines bool) (json.RawMessage, error) {
	return json.Marshal(readForDisplay(markdown, mode, false, lines).doc.toDisplayJSON())
}
