package api

import (
	"net/http"

	documentwire "github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/specform"
)

type specFormQuery struct {
	Version int `query:"version"`
}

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
	case documentPlays(artifact, documentwire.ArtifactRoleVerification):
		plays = documentwire.ArtifactRoleVerification
	}
	root, held, list, err := specFormAnswerFor(r.Context(), pool, artifact.ID, document.root, document.findings, document.list)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	findings := held[:min(len(held), specFormFindingsHeld)]
	refuses := document.inScope() && len(held) > 0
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
