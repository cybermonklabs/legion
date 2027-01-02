// Package priorityacts declares the acts of one of Dispatch's priorities: what was stated about it, by whom
// and when.
package priorityacts

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// Operations is the module's set.
var Operations = routing.NewSet("priority-acts", routing.Policy{})

var List = routing.Declare(Operations, routing.Operation[ListInput, ListAnswer]{
	Huma: huma.Operation{
		Method: http.MethodGet,
		Path:   "/priorities/{id}/acts",
		Description: "One priority's own acts. " +
			"field is what was stated - title, description, owner and rank, state (live when " +
			"it was made, gone when it was deleted) and visibility; advances is the relation an issue states on it. " +
			"value is what an attribute write wrote and is empty on an advances act; issue is the issue at the other end " +
			"of an advances act and is empty on an attribute write; asserted is false on the act that retracted an " +
			"advances and true on the others. sort=-at, the default, lists the newest first, and sort=at the oldest. A " +
			"deleted priority still answers its acts, the delete its newest. limit 1 to 200 (default 50) and offset. " +
			"404 PRIORITY_NOT_FOUND for an id no priority carries.",
	},
	Policy: routing.Policy{
		Resource: "acts",
		Kind:     routing.KindCollection,
		Versions: routing.OnlyV2,
		Caller:   routing.Caller{Kind: routing.CallerSignedIn},
		Sight:    routing.SightOpenOnly,
		Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
		IDs:      &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals: []apicode.Refusal{
			{Condition: apicode.LimitOutOfBounds, Code: apicode.InvalidLimit},
			{Condition: apicode.OffsetOutOfBounds, Code: apicode.InvalidOffset},
			{Condition: apicode.PriorityMissing, Code: apicode.PriorityNotFound},
		},
	},
})

type ListInput struct {
	routing.Chain
	ID     string `path:"id"`
	Limit  int    `query:"limit" minimum:"1" maximum:"200" default:"50"`
	Offset int    `query:"offset" minimum:"0" default:"0"`
	Sort   string `query:"sort" enum:"at,-at" default:"-at"`
}

type ListAnswer struct {
	Body dispatchwire.Page[displaymodel.PriorityAct]
}
