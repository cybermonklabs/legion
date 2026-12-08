// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the api
// package of the checkout it builds dispatch-blocks.go in (`go build -overlay`), so that program
// reads a write's body as its route reads it, through this package's own functions, which it
// keeps unexported, answers a refusal with the status and the body Dispatch's routes answer it
// with (SkillScenariosRefusal), through skillScenariosWriteHandlerError, which the form of the
// glue that calls writeHandlerError as the checkout declares it defines
// (dispatch-blocks-api-with-request.go, dispatch-blocks-api-without-request.go), added beside
// this file, makes the upload route's refusal of a different artifact kind
// (SkillScenariosKindMismatch), gives the role a document at a slug takes
// (SkillScenariosDocumentRole), answers Dispatch's two round trips through their own handlers
// (SkillScenariosRoundTrip), reads an event list's query as its route reads it
// (SkillScenariosEventQuery) and the state an issue's asks list lists by as its route reads it
// (SkillScenariosAskState), and answers the position a single comment read gives its anchor's
// block through that read's own step (SkillScenariosAnchorPosition).
//
// Three steps a commit's api package declares in more than one way are each a glue of its own,
// whose form dispatch-blocks.ts adds beside this file as the checkout's declarations choose
// (dispatch-blocks-glue.ts). The input glue reads the bodies of the routes whose input type a
// commit may not name: dispatch-blocks-api-with-input-types.go, into each route's own type, or
// dispatch-blocks-api-without-input-types.go, into a map of the body's members, for a commit whose
// handlers read them into types declared inside themselves; each defines skillScenariosReadInput,
// which SkillScenariosReadBody calls, and skillScenariosEditInput, which SkillScenariosEditInput
// calls. The JSON-body glue holds the edit route's reader and its rule of a replace's members:
// dispatch-blocks-api-with-json-body.go (decodeJSONBody, replaceFieldsRefusal) or
// dispatch-blocks-api-without-json-body.go (decodeJSON, and no such rule); each defines
// skillScenariosDecodeEditBody and skillScenariosReplaceFields, which the input glue's forms call.
// The blank-upload glue holds the upload route's refusals of a write with no content:
// dispatch-blocks-api-with-blank-refusals.go (createRoleNameRefusal,
// blankWriteToADocumentThatExists) or dispatch-blocks-api-without-blank-refusals.go (neither);
// each defines SkillScenariosCreateRoleName and SkillScenariosBlankWrite.

package api

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosRefusal is the status and the body every /api/v1 route answers err with
// (writeHandlerError, called by the glue's form).
func SkillScenariosRefusal(err error) (int, []byte) {
	answer := httptest.NewRecorder()
	skillScenariosWriteHandlerError(answer, err)
	return answer.Code, answer.Body.Bytes()
}

// SkillScenariosKindMismatch is the upload route's own refusal of a different artifact kind.
func SkillScenariosKindMismatch(name string, artifact model.Artifact, kind string) error {
	return artifactKindMismatch(name, artifact, kind)
}

// SkillScenariosDocumentRole is the role a document of kind at slug on issue key takes, as the
// upload route reads it (documentRole), or nil where it takes none: a role file's conversion and
// the role repair of a held document (storeArtifact) ask it. Its target names the issue alone: of
// artifactTarget, documentRole reads IssueKey and no other member.
func SkillScenariosDocumentRole(key, kind, slug string) *string {
	return documentRole(artifactTarget{IssueKey: &key}, kind, slug)
}

// skillScenariosMarkdownRoundTrip and skillScenariosFileRoundTrip are the server's handlers of
// Dispatch's two round trips (markdown_round_trip.go), each the method of its route: a server
// holds the method where the api package of its commit declares it, and not where that package
// declares none, which SkillScenariosRoundTrip reads when it is called rather than when it is
// built.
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
// of the text, and answers what the store would hold. A zero status means the route has no handler
// in this commit; the program then asks the router's fallback. Its error names an unknown route.
func SkillScenariosRoundTrip(route string, body []byte) (int, http.Header, []byte, error) {
	var handler http.HandlerFunc
	switch route {
	case "POST /api/v1/markdown/round-trip":
		if trip, ok := any(&server{}).(skillScenariosMarkdownRoundTrip); ok {
			handler = trip.postMarkdownRoundTrip
		}
	case "POST /api/v1/markdown/file-round-trip":
		if trip, ok := any(&server{}).(skillScenariosFileRoundTrip); ok {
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

// SkillScenariosEditInput is the ops and the precondition body holds, as POST
// /api/v1/artifacts/{id}/edits reads its body before it reads the document, through the input
// glue's form (skillScenariosEditInput), whether that form read it without the route's own input
// type (untyped), and that read's refusal.
func SkillScenariosEditInput(body []byte) ([]model.EditOp, *model.EditPrecondition, bool, error) {
	request := httptest.NewRequest(http.MethodPost, "/api/v1/artifacts/document/edits", bytes.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	return skillScenariosEditInput(request)
}

// SkillScenariosReadBody is the refusal route, one of the stand-in's write routes with a JSON body
// named by its method and pattern, makes of body as it reads it, each route with its own reader:
// the status and the body it answers, or 0 and no body where it reads body, and whether the input
// glue's form read it without the route's own input type (untyped). A route whose input type a
// commit may not name is read by that glue's form (skillScenariosReadInput). Its error names a
// route the stand-in reads no JSON body of.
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
	case "POST /api/v1/issues/{key}/artifacts":
		answer := httptest.NewRecorder()
		if _, read := (&server{}).jsonArtifactUpload(answer, request); !read {
			return answer.Code, answer.Body.Bytes(), false, nil
		}
		return 0, nil, false, nil
	case "POST /api/v1/artifacts/{id}/approval-requests":
		// decodeOptionalJSON: a request with no body reads as none.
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

// SkillScenariosEventQuery is the refusal GET /api/v1/issues/{key}/events makes of query, its
// raw query, as that route reads it before it reads the issue (listIssueEvents'
// parseEventListOptions), or nil where the route reads it.
func SkillScenariosEventQuery(query string) error {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/key/events", nil)
	request.URL.RawQuery = query
	_, err := parseEventListOptions(request)
	return err
}

// SkillScenariosAskState is the state GET /api/v1/issues/{key}/asks lists by for query, its raw
// query, as that route reads it before it reads the issue (listIssueAsks' parseAskListState), or
// that read's refusal.
func SkillScenariosAskState(query string) (string, error) {
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/key/asks", nil)
	request.URL.RawQuery = query
	return parseAskListState(request)
}

// skillScenariosHeldDocument is the document service of a server whose one document is tree, a
// document the stand-in holds: its BlockPath is docs.SkillScenariosBlockPath over tree. Every
// other method is the nil docs.API's, which anchorBlock does not call.
type skillScenariosHeldDocument struct {
	docs.API
	tree *pmdoc.Node
}

func (held skillScenariosHeldDocument) BlockPath(_ context.Context, _, blockID string) (model.BlockPath, error) {
	return docs.SkillScenariosBlockPath(held.tree, blockID)
}

// SkillScenariosAnchorPosition is the position GET /api/v1/comments/{id} gives anchor's block in
// live, the anchored document's live tree: anchorBlock's own answer, from a server whose document
// service holds live (skillScenariosHeldDocument): no position for no anchor or an anchor naming no
// block, none for a block live no longer holds, else the block's path, or the code anchorBlock
// names an error of the read by. Its error is anchorBlock's, a request gone away, which a
// background context never is.
func SkillScenariosAnchorPosition(live *pmdoc.Node, anchor *model.Anchor) (model.AnchorPosition, error) {
	return (&server{deps: Deps{Docs: skillScenariosHeldDocument{tree: live}}}).anchorBlock(context.Background(), anchor)
}
