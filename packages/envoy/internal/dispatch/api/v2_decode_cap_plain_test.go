//go:build !race

package api

import (
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var decodeCapRefusals = map[string][]tourRefusal{
	"PUT /api/v2/asks/{id}/state": {
		{Name: "an answer of a block ask whose document is at the decode cap", Change: refusalAnswerPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"DELETE /api/v2/comments/{id}": {
		{Name: "a comment anchored in a document at the decode cap", Change: refusalDeletePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"PATCH /api/v2/issues/{key}": {
		{Name: "a close that withdraws a block ask whose document is at the decode cap", Change: refusalClosePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/issues/{key}/status-writes": {
		{Name: "a close that withdraws a block ask whose document is at the decode cap", Change: refusalStatusWritePastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
	"POST /api/v2/projects/{key}/legion-outages": {
		{Name: "an end whose close withdraws a block ask whose document is at the decode cap", Change: refusalOutageEndPastTheDecodeCap, Code: apicode.CapExceededTooLarge},
	},
}

// A write of an /api/v2 row into a live document whose history the write would carry past the
// items ygo decodes in one update answers the refusal its row declares (documentPastSizeBoundRefusal).
// Each step of decodeCapRefusals is the first route tour step of its row with a Change that fills
// the document the row writes to the decode cap, and its one answer is held to what the route
// tour's refusals are held to: the code and its listing in the operation's x-refusal-codes and
// responses (holdRefusalAnswer), and no refusal written with a code the row does not declare
// (sendHeld). It runs apart from the route tour, alone and without the race detector, and closes
// each step's room when the step ends.
//
//nolint:paralleltest // each step's document holds about a million CRDT items, in its room and in the write's fork.
func TestAV2WritePastTheDecodeCapAnswersTheRefusalItsRowDeclares(t *testing.T) {
	tour := newRouteTour(t)
	contract := newTourContract(t)
	first := map[string]tourStep{}
	for _, step := range tourSteps() {
		if _, seen := first[step.route()]; !seen {
			first[step.route()] = step
		}
	}
	for _, name := range slices.Sorted(maps.Keys(decodeCapRefusals)) {
		step, stepped := first[name]
		if !stepped {
			t.Errorf("decodeCapRefusals names %s, which no step of the route tour calls", name)
			continue
		}
		for _, refusal := range decodeCapRefusals[name] {
			t.Run(name+": "+refusal.Name, func(t *testing.T) {
				route := tour.stepRoute(t, step)
				request := refusal.Change(t, tour, step.Setup(t, tour))
				contract.holdRefusalAnswer(t, route, sendHeld(t, tour, route, request), refusal.Code)
			})
		}
	}
}
