package scratchops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// LabelPaint is a typed write to the project its path names, which has a second address under
// /api/internal, of another method and other words.
var LabelPaint = routing.Declare(Operations, routing.Operation[CreatePaintInput, PaintOutput]{
	Huma: huma.Operation{
		Method: http.MethodPost, Path: "/projects/{key}/scratch-labels", Description: "Label a project's paint.",
		RequestBody: &huma.RequestBody{Content: map[string]*huma.MediaType{
			"application/json": {Schema: requestSchemaWithFinish(NewPaint{})},
		}},
	},
	Policy: routing.Policy{
		Caller: projectWrite.Caller, Sight: projectWrite.Sight, Kind: projectWrite.Kind, Scope: projectWrite.Scope, ProjectOf: projectWrite.ProjectOf,
		Internal: routing.InternalAddress{
			Programs: []routing.Program{routing.LegionDaemon, routing.Worker}, Method: http.MethodPut, Pattern: "/scratch/labels/{key}",
		},
	},
	Body:    routing.RequestBody{Kind: routing.BodyJSON, Type: NewPaint{}},
	Answers: routing.AnswerSet{Status: http.StatusCreated, Response: Paint{}},
})
