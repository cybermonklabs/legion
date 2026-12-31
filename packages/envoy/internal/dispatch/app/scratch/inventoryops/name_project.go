package inventoryops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type NewScratchName struct {
	Name string `json:"name"`
}

type ScratchName struct {
	Project string `json:"project"`
	Name    string `json:"name"`
}

type NameProjectInput = routing.In[struct{}, NewScratchName]

type NameProjectOutput struct {
	Status int
	Body   ScratchName
}

var NameProject = routing.Declare(Operations, routing.Operation[NameProjectInput, NameProjectOutput]{
	Huma: huma.Operation{Method: http.MethodPut, Path: "/projects/{key}/scratch-name", Description: "Name a project."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindSingleton,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject,
		Refusals: []apicode.Refusal{undeclaredKey, projectMissing},
	},
	Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: NewScratchName{}},
	Answers:     routing.AnswerSet{Status: http.StatusOK, Response: ScratchName{}},
	GoingExempt: "no tool of the command bar names a project through the scratch module",
})
