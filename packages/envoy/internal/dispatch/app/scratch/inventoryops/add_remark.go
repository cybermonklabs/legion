package inventoryops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type NewRemark struct {
	Body string `json:"body"`
}

type Remark struct {
	ID    string `json:"id"`
	Issue string `json:"issue"`
	Body  string `json:"body"`
	By    string `json:"by"`
}

type AddRemarkInput = routing.In[struct{}, NewRemark]

type AddRemarkOutput struct {
	Status int
	Body   Remark
}

var AddRemark = routing.Declare(Operations, routing.Operation[AddRemarkInput, AddRemarkOutput]{
	Huma: huma.Operation{Method: http.MethodPost, Path: "/issues/{key}/scratch-remarks", Description: "Add a remark to an issue."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, Kind: routing.KindCollection,
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		Refusals: []apicode.Refusal{undeclaredKey, issueMissing},
	},
	Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: NewRemark{}},
	Answers:     routing.AnswerSet{Status: http.StatusCreated, Response: Remark{}},
	GoingExempt: "no tool of the command bar adds a scratch remark",
})
