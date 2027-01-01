package api

import (
	"net/http"
	"net/http/httptest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	apidocuments "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
	apigraph "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	apiissues "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

const SkillScenariosGlue = "WriteHandlerError(w, r, err)"

const maxArtifactBlobSize = core.MaxArtifactBlobSize

type (
	artifactTarget       = core.ArtifactTarget
	actorInput           = core.ActorInput
	approvalRequestInput = apidocuments.ApprovalRequestInput
	claimIssueInput      = apiissues.ClaimIssueInput
	commentInput         = core.CommentInput
	createIssueInput     = issuekit.CreateIssueInput
	createMessageInput   = core.CreateMessageInput
	editArtifactInput    = documentkit.EditArtifactInput
	updateIssueInput     = core.UpdateIssueInput
)

var (
	artifactKind                    = apidocuments.SkillScenariosArtifactKind
	artifactKindMismatch            = documentkit.ArtifactKindMismatch
	blankWriteToADocumentThatExists = documentkit.SkillScenariosBlankWrite
	createRoleNameRefusal           = documentkit.SkillScenariosCreateRoleName
	decodeJSON                      = core.DecodeJSON
	decodeJSONBody                  = core.DecodeJSONBody
	documentRole                    = documentkit.DocumentRole
	documentTextRefusal             = documentkit.DocumentTextRefusal[[]byte]
	errUploadTooLarge               = core.ErrUploadTooLarge
	fileUnderRoleNameRefusal        = documentkit.FileUnderRoleNameRefusal
	parseEventListOptions           = core.ParseEventListOptions
	replaceFieldsRefusal            = documentkit.ReplaceFieldsRefusal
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
	(&apidocuments.Server{Server: &core.Server{}}).UploadArtifactFor(w, r, core.ArtifactTarget{})
}

func skillScenariosReadUpload(w http.ResponseWriter, r *http.Request, _ bool) (*SkillScenariosUpload, string) {
	input, ok := apidocuments.SkillScenariosReadUploadInput(w, r)
	if !ok {
		return nil, ""
	}
	return &SkillScenariosUpload{
		Name: input.Name, Content: input.Content, Summary: input.Summary, Actor: input.Supplied,
		Precondition: input.Precondition, Blank: input.Blank,
	}, input.ContentType
}

// SkillScenariosRoundTrip looks for the two round trips on *server. They are private methods of
// api/graph's Server, so these answer as graph's do, through its exported answers.

func (s *server) postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input apigraph.MarkdownRoundTripInput
	if !s.skillScenariosDecodeRoundTrip(w, r, apigraph.MarkdownRoundTripLimit, apigraph.ErrMarkdownRoundTripTooLarge, &input) {
		return
	}
	(&apigraph.Server{Server: s.Server}).AnswerMarkdownRoundTrip(w, r, input)
}

func (s *server) postFileRoundTrip(w http.ResponseWriter, r *http.Request) {
	var input apigraph.FileRoundTripInput
	if !s.skillScenariosDecodeRoundTrip(w, r, apigraph.FileRoundTripLimit, apigraph.ErrFileRoundTripTooLarge, &input) {
		return
	}
	(&apigraph.Server{Server: s.Server}).AnswerFileRoundTrip(w, r, input)
}

func (s *server) skillScenariosDecodeRoundTrip(w http.ResponseWriter, r *http.Request, limit int64, tooLarge *apicode.Refused, input any) bool {
	body, err := core.ReadJSONBodyAllowingNUL(r, input, limit, tooLarge)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	core.LogUndeclaredMembers(r, input, body)
	return true
}
