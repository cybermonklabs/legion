//go:build testhooks

package v2routes

import (
	"io/fs"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// SharedLayers is the one line of a file of refusalfaults/ whose route has no refusal to list there:
// an old form that stands at a final address, and whose shared layers keep the codes of
// SharedLayerRefusals. Every other old route keeps them too, without this line.
const SharedLayers = "shared layers"

// SharedLayerRefusals is each code of before that the layers every route shares answer in front of the
// handler of an old route. The row of an old route can declare one too, and is then held to the pair
// of condition and code. A layer's answer is held to the code alone, since a layer knows no condition;
// a code without a condition is one that no row declares for these layers.
//
// The change that gives a route its final form deletes the route's file of refusalfaults/, also where
// that form replaces the old one at the same address, and the route's line of
// testdata/v2-old-at-final-addresses.txt. No test can see that change where the file holds the line
// SharedLayers alone.
var SharedLayerRefusals = []apicode.Refusal{
	{Condition: apicode.JSONBodyHoldsNUL, Code: apicode.NULCharacter},
	{Condition: apicode.JSONBodyInvalid, Code: apicode.InvalidJSON},
	{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
	{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
	{Code: apicode.InvalidAsOf},
	{Code: apicode.InvalidBody},
	{Code: apicode.InvalidKind},
	{Code: apicode.InvalidQuery},
	{Code: apicode.InvalidUTF8},
	{Code: apicode.NotFound},
	{Code: apicode.SessionScope},
	{Code: apicode.StateInvalid},
	{Code: apicode.ThreadForbidden},
}

// RefusalFaults is each route of refusalfaults/ with the lines of its file.
func RefusalFaults() map[string][]string {
	lines := make(map[string][]string, len(refusalFaults))
	for route, name := range refusalFaults {
		data, err := fs.ReadFile(files, name)
		if err != nil {
			panic(err)
		}
		for line := range strings.Lines(string(data)) {
			if line = strings.TrimSpace(line); line != "" {
				lines[route] = append(lines[route], line)
			}
		}
	}
	return lines
}
