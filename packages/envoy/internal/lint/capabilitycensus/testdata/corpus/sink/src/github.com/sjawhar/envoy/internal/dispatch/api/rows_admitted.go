package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The wrapped and upload routes: a ResponseWriter wrapper that changes the status it is given, a
// forwarding error writer, and the admitted shapes, which write no refusal.

// lockedWriter answers every status of a locked request as a refusal.
type lockedWriter struct {
	http.ResponseWriter
	locked bool
}

// It writes another status than the one it is given.
// corpus: sink/wrapper-changes-status
func (lw *lockedWriter) WriteHeader(status int) {
	if lw.locked {
		status = http.StatusForbidden
	}
	lw.ResponseWriter.WriteHeader(status)
}

func (s *server) handleWrapped(w http.ResponseWriter, r *http.Request) {
	answerAccepted(&lockedWriter{ResponseWriter: w, locked: r.Header.Get("Locked") != ""}, "accepted")
}

func (s *server) judgeWrapped(input string) (*ruleAtCall, error) { return nil, nil }

// It writes a 2xx through WriteHeader and its body through an io.Writer.
// corpus: sink/admitted
func answerAccepted(w http.ResponseWriter, body any) {
	w.WriteHeader(http.StatusNoContent)
	_ = json.NewEncoder(w).Encode(body)
}

func (s *server) handleUpload(w http.ResponseWriter, r *http.Request) {
	if _, err := boundedBody(w, r); err != nil {
		s.writeUploadError(w, r, err)
		return
	}
	if err := flushAnswer(w); err != nil {
		s.writeHandlerError(w, r, err)
	}
}

func (s *server) judgeUpload(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: sink/admitted-maxbytes
func boundedBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	return io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
}

// corpus: sink/admitted-controller
func flushAnswer(w http.ResponseWriter) error {
	return http.NewResponseController(w).Flush()
}

// It maps net/http's *MaxBytesError to a 413 it writes itself, and no census table names that
// mapping.
// corpus: sink/forwarding-writer-unnamed-mapping
func (s *server) writeUploadError(w http.ResponseWriter, r *http.Request, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		writeError(w, r, apicode.RequestTooLarge, "the upload is past its bound")
		return
	}
	s.writeHandlerError(w, r, err)
}
