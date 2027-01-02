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

type NameProjectInput struct {
	Project string `path:"key"`
	Body    NewScratchName
}

type NameProjectOutput struct{ Body ScratchName }

var NameProject = routing.Declare(Operations, routing.Operation[NameProjectInput, NameProjectOutput]{
	Huma: huma.Operation{Method: http.MethodPut, Path: "/projects/{key}/scratch-name", Description: "Name a project."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindSingleton,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathProject, Versions: routing.OnlyV2,
		Refusals: []apicode.Refusal{undeclaredKey, projectMissing},
	},
})
