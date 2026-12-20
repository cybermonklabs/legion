package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// decodeBody is the decoder judgeStep judges a step's body through, a walk stop. readBody, the
// route layer that runs it, refuses a foreign session itself, a rule of routeLayers judgeStep does
// not reach; refuseForeignProject, in the same file and stopped by nothing, is a rule of a handler
// its judge does not reach; and previewBody is a caller of decodeBody Census.Held does not pin.

func (s *server) readBody(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Dispatch-Session") == "foreign" {
			writeError(w, r, apicode.ActorSessionMismatch, "this write belongs to another session")
			return
		}
		if _, err := decodeBody(r.Method); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		next(w, r)
	}
}

func decodeBody(body string) (string, error) {
	if body == "" {
		return "", errorf(apicode.InvalidBody, "the body is empty")
	}
	if len(body) > 64 {
		return "", errorf(apicode.RequestTooLarge, "the body runs past the route's limit")
	}
	return body, nil
}

func (s *server) judgeStep(input string) error {
	_, err := decodeBody(input)
	return err
}

func refuseForeignProject(project string) error {
	if project == "foreign" {
		return errorf(apicode.ProjectScope, "the write names another project")
	}
	return nil
}

func previewBody(body string) bool {
	_, err := decodeBody(body)
	return err == nil
}
