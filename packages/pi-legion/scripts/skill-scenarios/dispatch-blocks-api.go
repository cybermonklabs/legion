package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func SkillScenariosRefusal(err error) (int, []byte) {
	answer := httptest.NewRecorder()
	skillScenariosWriteHandlerError(answer, err)
	return answer.Code, answer.Body.Bytes()
}

func SkillScenariosKindMismatch(name string, artifact model.Artifact, kind string) error {
	return artifactKindMismatch(name, artifact, kind)
}

func SkillScenariosDocumentRole(key, kind, slug string) *string {
	return documentRole(artifactTarget{IssueKey: &key}, kind, slug)
}

type skillScenariosMarkdownRoundTrip interface {
	postMarkdownRoundTrip(w http.ResponseWriter, r *http.Request)
}

type skillScenariosFileRoundTrip interface {
	postFileRoundTrip(w http.ResponseWriter, r *http.Request)
}

// SkillScenariosRoundTrip is the status, the headers and the body route, one of Dispatch's two
// round trips named by its method and pattern, answers body with: its own handler
// (postMarkdownRoundTrip, postFileRoundTrip) given body as a JSON request whose caller the keyed
// layer resolved (keyedWrites, resolvedCallerKey), as every write route's is before its handler
// runs, so the handler decodes body within its route's limit, makes each refusal its route makes
// of the text, and answers what the store would hold. Its server's document service answers the
// seed's and the replacement's renderings (skillScenariosRenderings). A zero status means the
// route has no handler in this commit; the program then asks the router's fallback. Its error
// names an unknown route.
func SkillScenariosRoundTrip(route string, body []byte) (int, http.Header, []byte, error) {
	var handler http.HandlerFunc
	trips := &server{deps: Deps{Docs: skillScenariosRenderings{}}}
	switch route {
	case "POST /api/v1/markdown/round-trip":
		if trip, ok := any(trips).(skillScenariosMarkdownRoundTrip); ok {
			handler = trip.postMarkdownRoundTrip
		}
	case "POST /api/v1/markdown/file-round-trip":
		if trip, ok := any(trips).(skillScenariosFileRoundTrip); ok {
			handler = trip.postFileRoundTrip
		}
	default:
		return 0, nil, nil, fmt.Errorf("the stand-in answers no round trip %s", route)
	}
	if handler == nil {
		return 0, nil, nil, nil
	}
	_, pattern, _ := strings.Cut(route, " ")
	request := httptest.NewRequest(http.MethodPost, pattern, bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request = request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{}))
	answer := httptest.NewRecorder()
	handler(answer, request)
	return answer.Code, answer.Header(), answer.Body.Bytes(), nil
}

// skillScenariosRenderings is the document service of a round trip's server: its SeedRendering and
// ReplacementRendering are the docs glue's form's (docs.SkillScenariosSeed and
// docs.SkillScenariosReplacement), which a commit whose round trip reads them through its server's
// document service calls, and a commit that calls the docs package's functions itself does not.
// Every other method is the nil docs.API's, which a round trip does not call.
type skillScenariosRenderings struct {
	docs.API
}

func (skillScenariosRenderings) SeedRendering(_ context.Context, markdown string) (string, error) {
	return docs.SkillScenariosSeed(markdown)
}

func (skillScenariosRenderings) ReplacementRendering(_ context.Context, markdown string) (string, error) {
	return docs.SkillScenariosReplacement(markdown)
}

func SkillScenariosEditInput(body []byte) ([]model.EditOp, *model.EditPrecondition, bool, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return skillScenariosEditInput(request)
}

func SkillScenariosReadBody(route string, body []byte) (int, []byte, bool, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	var err error
	untyped := false
	switch route {
	case "POST /api/v1/issues/{key}/messages":
		err = decodeJSON(request, new(createMessageInput))
	case "POST /api/v1/issues/{key}/comments":
		err = decodeJSON(request, new(commentInput))
	case "POST /api/v1/artifacts/{id}/approval-requests":
		if len(body) == 0 {
			return 0, nil, false, nil
		}
		fallthrough
	default:
		var known bool
		if known, untyped, err = skillScenariosReadInput(route, request); !known {
			return 0, nil, false, fmt.Errorf("the stand-in reads no JSON body of %s", route)
		}
	}
	if err != nil {
		status, refusal := SkillScenariosRefusal(err)
		return status, refusal, untyped, nil
	}
	return 0, nil, untyped, nil
}

type SkillScenariosUpload struct {
	Name         string                  `json:"name"`
	Content      []byte                  `json:"content"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
	Blank        bool                    `json:"blank"`
	SizeRefusal  *skillScenariosRefused  `json:"sizeRefusal"`
	Stored       *skillScenariosStored   `json:"stored"`
	TextRefusal  *skillScenariosRefused  `json:"textRefusal"`
}

type skillScenariosStored struct {
	Kind string `json:"kind"`
	Type string `json:"type"`
}

type skillScenariosRefused struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

func SkillScenariosReadUpload(contentType string, body []byte, query string) (*SkillScenariosUpload, bool, int, []byte) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1?"+query, bytes.NewReader(body))
	request.Header.Set("Content-Type", contentType)
	answer := httptest.NewRecorder()
	request.Body = http.MaxBytesReader(answer, request.Body, maxArtifactBlobSize+(1<<20))
	var input artifactUploadInput
	read, multipart := false, false
	switch requestType, _, err := mime.ParseMediaType(contentType); {
	case err == nil && requestType == "application/json":
		input, read = (&server{}).jsonArtifactUpload(answer, request)
	case err == nil && requestType == "multipart/form-data":
		multipart = true
		input, read = (&server{}).multipartArtifactUpload(answer, request)
	default:
		(&server{}).uploadArtifactFor(answer, request, artifactTarget{})
	}
	if !read {
		return nil, multipart, answer.Code, answer.Body.Bytes()
	}
	upload := &SkillScenariosUpload{
		Name: input.name, Content: input.content, Summary: input.summary, Actor: input.supplied,
		Precondition: skillScenariosUploadPrecondition(input), Blank: input.blank,
	}
	if len(input.content) > maxArtifactBlobSize {
		status, answered := SkillScenariosRefusal(errUploadTooLarge)
		upload.SizeRefusal = &skillScenariosRefused{Status: status, Body: answered}
	}
	if mediaType, _, err := mime.ParseMediaType(input.contentType); err == nil {
		kind, storedType := artifactKind(mediaType, input.contentType, input.content)
		upload.Stored = &skillScenariosStored{Kind: kind, Type: storedType}
		var refused error
		if kind == "doc" {
			inHandler, refusal := skillScenariosDocumentText(input.content, multipart)
			refused = refusal
			if inHandler {
				retry := httptest.NewRequest(http.MethodPost, "/api/v1?"+query, bytes.NewReader(body))
				retry.Header.Set("Content-Type", contentType)
				retry = retry.WithContext(context.WithValue(retry.Context(), resolvedCallerKey{}, resolvedCaller{human: true}))
				answer := httptest.NewRecorder()
				(&server{}).uploadArtifactFor(answer, retry, artifactTarget{})
				upload.TextRefusal = &skillScenariosRefused{Status: answer.Code, Body: answer.Body.Bytes()}
			}
		} else if refusal := unstorableText("file Content-Type", input.contentType); refusal != nil {
			refused = refusal
		}
		if refused != nil {
			status, answered := SkillScenariosRefusal(refused)
			upload.TextRefusal = &skillScenariosRefused{Status: status, Body: answered}
		}
	}
	if upload.SizeRefusal != nil || upload.Stored == nil || upload.TextRefusal != nil {
		upload.Content = nil
	}
	return upload, multipart, 0, nil
}

func SkillScenariosEventQuery(query string) error {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/key/events", nil)
	request.URL.RawQuery = query
	_, err := parseEventListOptions(request)
	return err
}

func SkillScenariosAskState(query string) (string, error) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/key/asks", nil)
	request.URL.RawQuery = query
	return parseAskListState(request)
}

type skillScenariosHeldDocument struct {
	docs.API
	tree *pmdoc.Node
}

func (held skillScenariosHeldDocument) BlockPath(_ context.Context, _, blockID string) (model.BlockPath, error) {
	return docs.SkillScenariosBlockPath(held.tree, blockID)
}

func SkillScenariosAnchorPosition(live *pmdoc.Node, anchor *model.Anchor) (model.AnchorPosition, error) {
	return (&server{deps: Deps{Docs: skillScenariosHeldDocument{tree: live}}}).anchorBlock(context.Background(), anchor)
}
