//go:build testhooks

package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// storedVersionInput is the body of POST /api/v1/artifacts/{id}/_test/stored-version and of POST
// /api/v2/_test/artifacts/{id}/stored-version.
type storedVersionInput struct {
	// Markdown is the text the version stores, byte for byte.
	Markdown *string `json:"markdown" required:"true"`
	// YjsUpdateV1 is the whole state of a document a browser wrote, one Yjs V1 update in base64,
	// as the corpus's yjs_update_v1_b64 holds it: its tree is seeded into the document's empty live
	// tree before the version is written. Absent or empty, the hook writes the version alone.
	YjsUpdateV1 []byte `json:"yjs_update_v1_b64,omitempty"`
	// TaskProgress is what the hook does with the issue's task count (docs.SeedTaskProgress):
	// "counted", the default where it is absent, records this build's count of the markdown, and
	// "uncounted" counts nothing, clearing the issue's count and leaving its stamp as it stood, so
	// the version stands uncounted until a reconciliation of some build counts it.
	TaskProgress *string `json:"task_progress,omitempty" enum:"counted,uncounted"`
}

// storedVersionAnswer is what the stored-version hook answers: the version it wrote.
type storedVersionAnswer struct {
	Version model.Version `json:"version"`
}

// seedStoredVersion is POST /api/v1/artifacts/{id}/_test/stored-version and POST
// /api/v2/_test/artifacts/{id}/stored-version: it appends to the document, with no event, a
// version whose stored markdown is the body's markdown byte for byte and records the issue's task
// count from the tree it is seeded from (the browser's tree, else the markdown's rendering), or
// under "task_progress": "uncounted" clears that count, after seeding the
// browser's tree the body carries into the document's empty live tree
// (docs.Service.SeedStoredVersionForTest), and answers 200 {version}. It is a fixture writer: no
// write guard reads the markdown, so a version it stores says nothing of what a writer accepts.
// The document is read before the body, so an id that names none is answered 404 as on every
// route of a document. Markdown sent with no tree that renders none where the hook counts it, a
// task_progress it does not take and a tree the hook refuses are 400 INVALID_BODY, naming
// the refusal, and a document whose live tree holds anything is 409 PRECONDITION_FAILED; none of
// them stores anything. Test-only: mounted only under Deps.TestHooks.Enabled.
func (s *server) seedStoredVersion(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	artifact, err := s.loadArtifactForRequest(r.Context(), s.deps.Store.Pool, r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if artifact.Kind != "doc" {
		writeError(w, r, apicode.NotDocument, "artifact is not a document")
		return
	}
	var input storedVersionInput
	if err := decodeJSONTestHook(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Markdown == nil {
		writeError(w, r, apicode.InvalidBody,
			`want {markdown: the text the version stores, yjs_update_v1_b64: a document's whole Yjs state in base64, or absent, task_progress: "counted", "uncounted", or absent}`)
		return
	}
	progress := docs.SeedCounted
	if input.TaskProgress != nil {
		progress = docs.SeedTaskProgress(*input.TaskProgress)
	}
	version, err := s.deps.Docs.SeedStoredVersionForTest(r.Context(), artifact.ID, *input.Markdown, input.YjsUpdateV1, progress)
	switch {
	case errors.Is(err, docs.ErrSeedMarkdownUncounted), errors.Is(err, docs.ErrSeedTreeRefused), errors.Is(err, docs.ErrSeedTaskProgress):
		writeError(w, r, apicode.InvalidBody, err.Error())
	case errors.Is(err, docs.ErrSeedTreeOverContent):
		writeError(w, r, apicode.PreconditionFailed, err.Error())
	case err != nil:
		s.writeHandlerError(w, r, err)
	default:
		WriteJSON(w, http.StatusOK, storedVersionAnswer{Version: version})
	}
}
