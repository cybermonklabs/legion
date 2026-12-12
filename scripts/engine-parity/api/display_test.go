//go:build engineparity

package pmdoc

import "encoding/json"

// The display reads in each mode (ReadForDisplay) and the JSON a response carries of each
// (DisplayJSON).
func init() {
	for name, mode := range map[string]DisplayMode{"latest": DisplayLatest, "version": DisplayVersion, "body": DisplayBody} {
		parityReaders["display_"+name] = func(markdown string) (*Node, error) {
			return ReadForDisplay(markdown, mode), nil
		}
		parityFacts["display_json_"+name] = func(markdown string) (any, error) {
			return json.RawMessage(DisplayJSON(markdown, mode)), nil
		}
	}
}
