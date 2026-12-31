package inventoryops

import (
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/absent"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RemarksQuery struct {
	AsOf string `query:"as_of"`
}

type RemarkCount struct {
	Project string `json:"project"`
	Remarks int    `json:"remarks"`
}

type ReadRemarksInput = routing.In[RemarksQuery, struct{}]

type ReadRemarksOutput struct {
	Status int
	Body   RemarkCount
}

var ReadRemarks = routing.Declare(Operations, routing.Operation[ReadRemarksInput, ReadRemarksOutput]{
	Huma: huma.Operation{Method: http.MethodGet, Path: "/projects/{key}/scratch-remarks", Description: "Count a project's remarks, now or at a past time."},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSignedIn}, Sight: routing.SightPath, ProjectOf: routing.ProjectPathProject,
		Kind:         routing.KindReport,
		Read:         routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the read counts the remarks made by then, with those deleted since."},
		AbsentFields: []absent.Field{},
		Refusals:     []apicode.Refusal{undeclaredKey, projectMissing},
	},
	Query:   RemarksQuery{},
	Answers: routing.AnswerSet{Status: http.StatusOK, Response: RemarkCount{}},
})
