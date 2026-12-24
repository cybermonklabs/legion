//go:build testhooks

package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type storedVersionInput struct {
	Markdown     *string `json:"markdown" required:"true"`
	YjsUpdateV1  []byte  `json:"yjs_update_v1_b64,omitempty"`
	TaskProgress *string `json:"task_progress,omitempty" enum:"counted,uncounted"`
}

type storedVersionAnswer struct {
	Version model.Version `json:"version"`
}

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
