package api

import (
	"context"
	"net/http"
	"net/http/httptest"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const SkillScenariosGlue = "WriteHandlerError(w, r, err)"

const maxArtifactBlobSize = core.SkillScenariosMaxArtifactBlobSize

type (
	artifactTarget     = core.ArtifactTarget
	actorInput         = core.ActorInput
	commentInput       = core.CommentInput
	createIssueInput   = core.CreateIssueInput
	createMessageInput = core.CreateMessageInput
	editArtifactInput  = core.EditArtifactInput
	updateIssueInput   = core.UpdateIssueInput
)

var (
	artifactKind                    = core.SkillScenariosArtifactKind
	artifactKindMismatch            = core.SkillScenariosArtifactKindMismatch
	blankWriteToADocumentThatExists = core.SkillScenariosBlankWrite
	createRoleNameRefusal           = core.SkillScenariosCreateRoleName
	decodeJSON                      = core.DecodeJSON
	decodeJSONBody                  = core.DecodeJSONBody
	documentRole                    = core.DocumentRole
	documentTextRefusal             = core.SkillScenariosDocumentText
	errUploadTooLarge               = core.ErrUploadTooLarge
	fileUnderRoleNameRefusal        = core.SkillScenariosRoleNameRefusal
	parseAskListState               = core.ParseAskListState
	parseEventListOptions           = core.ParseEventListOptions
	replaceFieldsRefusal            = core.SkillScenariosReplaceFields
	unstorableText                  = core.UnstorableText
)

func skillScenariosServer() *server {
	return &server{Server: &core.Server{}}
}

func skillScenariosWriteHandlerError(w http.ResponseWriter, err error) {
	skillScenariosServer().WriteHandlerError(w, httptest.NewRequest(http.MethodPost, "/api/v1", nil), err)
}

func skillScenariosRequest(r *http.Request, human bool) *http.Request {
	return core.AdmitCaller(r, core.ResolvedCaller{Human: human})
}

func skillScenariosUploadArtifactFor(w http.ResponseWriter, r *http.Request) {
	skillScenariosServer().UploadArtifactFor(w, r, core.ArtifactTarget{})
}

func skillScenariosReadUpload(w http.ResponseWriter, r *http.Request, _ bool) (*SkillScenariosUpload, string) {
	input, ok := core.SkillScenariosReadUploadInput(w, r)
	if !ok {
		return nil, ""
	}
	return &SkillScenariosUpload{
		Name: input.Name, Content: input.Content, Summary: input.Summary, Actor: input.Actor,
		Precondition: input.Precondition, Blank: input.Blank,
	}, input.ContentType
}

func skillScenariosAnchorBlock(ctx context.Context, held skillScenariosHeldDocument, anchor *model.Anchor) (model.AnchorPosition, error) {
	return (&core.Server{Deps: core.Deps{Docs: held}}).AnchorBlock(ctx, anchor)
}
