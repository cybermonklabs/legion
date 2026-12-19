package api

import (
	"context"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

// specFormQuery is GET /api/v1/artifacts/{id}/spec-form's query.
type specFormQuery struct {
	// Version is the version to read, a whole number from 1 to 2147483647. Absent, it is the
	// latest settled version, which an approval request would name.
	Version int `query:"version"`
}

// specFormV2Query is GET /api/v2/artifacts/{id}/spec-form's query: the version to read, a version
// number a document can have, 1 to maxIntegerColumn, the largest version the store holds. The
// decoder holds it to those bounds (400 INVALID_QUERY), which GET
// /api/v1/artifacts/{id}/spec-form holds its version to as well. Nil where the query leaves it
// out, which reads the latest settled version.
type specFormV2Query struct {
	Version *int `query:"version" min:"1" max:"2147483647"`
}

// specFormReadText is what both versions' descriptions of the read say after the version it reads.
const specFormReadText = "The answer names the scope, the root, the part the document plays, the count of each kind of text " +
	"and the findings: findings holds at most 500 of them, and findings_total counts them all. " +
	"finding_lines are the lines that list those findings, as dispatch spec-form prints them: a head that" +
	" counts the texts that break the form when Dispatch refuses the approval, then one line for each " +
	"finding, as the refusal of an approval request writes it, then a line that says how many it lists " +
	"when it lists fewer than findings_total. It also names the list of terms of the root. The scope is " +
	"covered, list, no_root, root, outside or not_spec. It lists the findings of a document out of scope " +
	"too. refuses_approval says if Dispatch refuses an approval request or an approval of that version. A" +
	" version that the document does not have is 404 VERSION_NOT_FOUND. The response fields are " +
	"artifact_id, name, version, in_scope, scope, plays, root, texts, findings, findings_total, " +
	"finding_lines, terms, unread and refuses_approval. The scope is covered for a descendant issue's " +
	"spec or Verification document, or list for the root's terms.md. Only these two are in_scope. no_root" +
	" means that no root is configured. root means another document of the root issue. outside means the " +
	"document has no issue or has no named root. not_spec means the document is under a root but plays " +
	"neither role. The plays field is spec, verification or the empty string. The root field names the " +
	"nearest configured root or is null if there is none. The refuses_approval field is true only if the " +
	"document is in scope and has a finding. Dispatch checks the document even if no root is configured. " +
	"It stops the check when the client cancels the request. Each term entry contains term, definition, " +
	"document, version and issue. Dispatch sorts the list by term and returns an empty list when the " +
	"document has no root. unread lists each approved version under the root that Dispatch could not read" +
	" while it made the term list. This can include a version of the document this route checks. An " +
	"unreadable latest approved version supplies no terms. An unreadable older approved version affects " +
	"only the order of competing definitions from readable latest versions. The version parameter must be" +
	" an integer from 1 to 2147483647. An invalid version parameter returns 400 INVALID_QUERY. Without a " +
	"version parameter, a document with no settled version returns 409 NO_VERSION."

// GET /api/v1/artifacts/{id}/spec-form[?version=N]  (any authenticated caller)
//
// The form of The Spec of one version of a document (readSpecForm), with no side effect. The
// document is read before the query, so an id that names no artifact is 404, a deleted document
// 410 ARTIFACT_DELETED and a file 400 NOT_DOCUMENT whatever version names, and a version that is
// not a whole number from 1 to 2147483647 is 400 INVALID_QUERY.
func (s *server) getArtifactSpecForm(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	document, err := s.loadSpecFormDocument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	var version *int
	number, present, valid := parseQueryInt(r.URL.Query(), "version", 1, maxIntegerColumn)
	if present && !valid {
		writeError(w, r, apicode.InvalidQuery, "version must be a whole number of 1 or more")
		return
	}
	if present {
		version = &number
	}
	s.writeSpecForm(w, r, document, version)
}

// getArtifactSpecFormV2 answers GET /api/v2/artifacts/{id}/spec-form: the read GET
// /api/v1/artifacts/{id}/spec-form answers (readSpecForm), at the decoded query's version.
func (s *server) getArtifactSpecFormV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	document, err := s.loadSpecFormDocument(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.writeSpecForm(w, r, document, v2Query[specFormV2Query](r).Version)
}

// writeSpecForm answers the form of version of document (readSpecForm), or its refusal.
func (s *server) writeSpecForm(w http.ResponseWriter, r *http.Request, document model.Artifact, version *int) {
	read, err := s.readSpecForm(r.Context(), document, version)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

// loadSpecFormDocument is the document a read of the form names by its path's id, with its
// versions and its approval (loadArtifactForRequest): an id that names no artifact is the 404 of
// that read, a deleted document 410 ARTIFACT_DELETED, and a file or an image 400 NOT_DOCUMENT,
// each an error writeHandlerError answers.
func (s *server) loadSpecFormDocument(r *http.Request) (model.Artifact, error) {
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		return model.Artifact{}, err
	}
	if artifact.Kind != "doc" {
		return model.Artifact{}, errorf(apicode.NotDocument, "only a document holds texts of The Spec")
	}
	return artifact, nil
}

// readSpecForm is the form of The Spec of one version of document, the read both versions' routes
// answer: where the document stands (its scope, its root and the part it plays), the count of each
// kind of text it holds, and its findings, which it lists for a document out of scope too: at most
// specFormFindingsHeld of them, as a refusal's body holds, and the count of all of them.
// finding_lines are the lines that list them (specform.Listing), which `dispatch spec-form` prints
// as they are, so the words of each finding's line are the refusal's own. It also answers the list
// of terms of its root with each approved version that Dispatch could not read as it made the list
// (specFormList), this document's own among them. refuses_approval says whether the form gate
// refuses an approval request or an approval of that version.
//
// A nil version reads the latest settled version, which an approval request would name, and a
// document with none is 409 NO_VERSION; a version the document does not have is 404
// VERSION_NOT_FOUND (specFormOf). Each is an error writeHandlerError answers. The judgment runs on
// ctx, the request's context, so a caller that hangs up stops it.
func (s *server) readSpecForm(ctx context.Context, document model.Artifact, version *int) (specFormRead, error) {
	pool := s.deps.Store.Pool
	var number int
	if version != nil {
		number = *version
	} else {
		settled, err := settledVersionNumber(ctx, pool, document.ID)
		if err != nil {
			return specFormRead{}, err
		}
		if settled == 0 {
			return specFormRead{}, errorf(apicode.NoVersion, "the document has no settled version to read yet")
		}
		number = settled
	}
	result, err := s.deps.SpecForm.specFormOf(ctx, pool, []model.AskApprovalDocument{{ArtifactID: document.ID, Name: document.Name, Version: number}}, actRead)
	if err != nil {
		return specFormRead{}, err
	}
	judged := result.documents[0]
	plays := ""
	switch {
	case isSpecDocument(document):
		plays = "spec"
	case documentPlays(document, model.ArtifactRoleVerification):
		plays = model.ArtifactRoleVerification
	}
	findings := judged.findings[:min(len(judged.findings), specFormFindingsHeld)]
	refuses := judged.inScope() && len(judged.findings) > 0
	return specFormRead{
		ArtifactID:      document.ID,
		Name:            document.Name,
		Version:         number,
		InScope:         judged.inScope(),
		Scope:           judged.scope,
		Plays:           plays,
		Root:            judged.root,
		Texts:           judged.texts,
		Findings:        findings,
		FindingsTotal:   len(judged.findings),
		FindingLines:    specform.Listing(document.Name, number, refuses, plainFindings(findings), len(judged.findings)),
		specFormList:    judged.list,
		RefusesApproval: refuses,
	}, nil
}
