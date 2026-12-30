package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// RecallQuery is the query of the read at a past time.
type RecallQuery struct {
	AsOf string `query:"as_of"`
}

// Recall is what the read at a past time answers: At is the time it read at, and empty for the
// present, and Viewers is left out of an answer at a past time.
type Recall struct {
	Name    string `json:"name"`
	At      string `json:"at"`
	Viewers int    `json:"viewers"`
}

// RecallPaintInput is that read's input.
type RecallPaintInput = routing.In[RecallQuery, struct{}]

// RecallOutput is that read's output.
type RecallOutput struct {
	Status int
	Body   Recall
}

// RecallPaint is a typed read that answers a past time.
var RecallPaint = routing.Declare(Operations, routing.Operation[RecallPaintInput, RecallOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-recall", Description: "Read a project's paint, now or at a past time."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind:         routing.KindReport,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the read answers the paint as it was then."},
		AbsentFields: []absent.Field{{Pointer: "/viewers", Reason: "no record says who looked at a paint at a past time"}},
		Refusals:     []apicode.Refusal{{Condition: apicode.AsOfUnreadable, Code: apicode.InvalidAsOf}},
	},
	Query:   RecallQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: Recall{}},
})
