package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// specFormQuery is GET /api/v1/artifacts/{id}/spec-form's query.
type specFormQuery struct {
	// Version is the version to read, a whole number of 1 or more. Absent, it is the latest
	// settled version, which an approval request would name.
	Version int `query:"version"`
}

// GET /api/v1/artifacts/{id}/spec-form[?version=N]  (any authenticated caller)
//
// The form of The Spec of one version of a document, with no side effect: where the document
// stands (its scope, its root and the part it plays), the count of each kind of text it holds,
// and its findings, which it lists for a document out of scope too: at most specFormFindingsHeld
// of them, as a refusal's body holds, and the count of all of them. finding_lines are the lines
// that list them (specform.Listing), which `dispatch spec-form` prints as they are, so the words
// of each finding's line are the refusal's own. It also answers the list of terms of its root with
// each approved version that Dispatch could not read as it made the list (specFormList), this
// document's own among them. refuses_approval says whether the form gate refuses an approval
// request or an approval of that version. The judgment runs on the request's context, so a caller
// that hangs up stops it.
func (s *server) getArtifactSpecForm(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	pool := s.deps.Store.Pool
	artifact, err := s.loadArtifactForRequest(r.Context(), pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "only a document holds texts of The Spec")
		return
	}
	version, present, valid := parseQueryInt(r.URL.Query(), "version", 1, maxApprovalVersion)
	if present && !valid {
		writeError(w, r, apicode.InvalidQuery, "version must be a whole number of 1 or more")
		return
	}
	if !present {
		if version, err = settledVersionNumber(r.Context(), pool, artifact.ID); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if version == 0 {
			writeError(w, r, apicode.NoVersion, "the document has no settled version to read yet")
			return
		}
	}
	result, err := s.deps.SpecForm.specFormOf(r.Context(), pool, []model.AskApprovalDocument{{ArtifactID: artifact.ID, Name: artifact.Name, Version: version}}, actRead)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	document := result.documents[0]
	plays := ""
	switch {
	case isSpecDocument(artifact):
		plays = "spec"
	case documentPlays(artifact, model.ArtifactRoleVerification):
		plays = model.ArtifactRoleVerification
	}
	// The judgment is every reader's; what this reader is told is held to it (specFormAnswerFor):
	// a root it may not read is named to nobody, the list keeps no term or unread version of an
	// issue it may not read, and a finding of a document it may not read, or whose words name such
	// an issue, is no finding of its answer.
	root, held, list, err := specFormAnswerFor(r.Context(), pool, artifact.ID, document.root, document.findings, document.list)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	findings := held[:min(len(held), specFormFindingsHeld)]
	// Whether the gate refuses an approval is the judgment's, which is every reader's, so it stands
	// whole even where the hold keeps none of its findings from this reader.
	refuses := document.inScope() && len(document.findings) > 0
	WriteJSON(w, http.StatusOK, specFormRead{
		ArtifactID:      artifact.ID,
		Name:            artifact.Name,
		Version:         version,
		InScope:         document.inScope(),
		Scope:           document.scope,
		Plays:           plays,
		Root:            root,
		Texts:           document.texts,
		Findings:        findings,
		FindingsTotal:   len(held),
		FindingLines:    specform.Listing(artifact.Name, version, refuses, plainFindings(findings), len(held)),
		specFormList:    list,
		RefusesApproval: refuses,
	})
}
