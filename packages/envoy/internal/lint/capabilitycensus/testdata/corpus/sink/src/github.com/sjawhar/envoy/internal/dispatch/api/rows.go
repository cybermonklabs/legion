package api

import (
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// The status route: each row writes its refusal's status to the ResponseWriter itself, and the
// route's judge reaches none of them.

func (s *server) handleStatus(w http.ResponseWriter, r *http.Request) {
	if refuseLockedHeader(w, r) || refuseForeignOrigin(w, r) || relayUpstreamRefusal(w, r) ||
		refuseByWord(w, r) || refuseDecided(w, r) || refuseFrozen(w, r) || refuseSealed(w, r) ||
		refuseRecorded(w, r) || redirectLocked(w, r) || refuseRetiredCoded(w, r) || refuseOverSocket(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, "written")
}

func (s *server) judgeStatus(input string) (*ruleAtCall, error) { return nil, nil }

// corpus: sink/ow20-writeheader-403
func refuseLockedHeader(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Locked") == "" {
		return false
	}
	w.WriteHeader(http.StatusForbidden)
	return true
}

// corpus: sink/ow21-http-error
func refuseForeignOrigin(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Foreign-Origin") == "" {
		return false
	}
	http.Error(w, "the request comes from another origin", http.StatusForbidden)
	return true
}

// It writes the status of an upstream's answer.
// corpus: sink/status-from-response
func relayUpstreamRefusal(w http.ResponseWriter, r *http.Request) bool {
	resp, err := http.Get(checksUpstream.String())
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	if resp.StatusCode < http.StatusBadRequest {
		return false
	}
	w.WriteHeader(resp.StatusCode)
	return true
}

// refusalStatus is the status each refusal word of a request answers.
var refusalStatus = map[string]int{"locked": http.StatusLocked, "retired": http.StatusGone}

// It writes a status read from a map.
// corpus: sink/status-from-map
func refuseByWord(w http.ResponseWriter, r *http.Request) bool {
	status, refused := refusalStatus[r.Header.Get("Refusal")]
	if !refused {
		return false
	}
	w.WriteHeader(status)
	return true
}

// decided is a refusal a check decided, with the status it answers.
type decided struct {
	status  int
	message string
}

// decideHold is the refusal a held request answers, or nil.
func decideHold(r *http.Request) *decided {
	if r.Header.Get("Hold") == "" {
		return nil
	}
	return &decided{status: http.StatusConflict, message: "the request is held"}
}

// It writes a status read from a struct field.
// corpus: sink/ow23-status-from-field
func refuseDecided(w http.ResponseWriter, r *http.Request) bool {
	refusal := decideHold(r)
	if refusal == nil {
		return false
	}
	w.WriteHeader(refusal.status)
	return true
}

// writeStatus writes status as the answer's.
func writeStatus(w http.ResponseWriter, status int) {
	w.WriteHeader(status)
}

// writeStatusThrough hands status on to writeStatus.
func writeStatusThrough(w http.ResponseWriter, status int) {
	writeStatus(w, status)
}

// Its constant reaches WriteHeader through one parameter.
// corpus: sink/param-hop-one
func refuseFrozen(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Frozen") == "" {
		return false
	}
	writeStatus(w, http.StatusConflict)
	return true
}

// Its constant reaches WriteHeader through two parameters.
// corpus: sink/param-hop-two
func refuseSealed(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Sealed") == "" {
		return false
	}
	writeStatusThrough(w, http.StatusGone)
	return true
}

// statusRecorder keeps the status written through it, and forwards that status unchanged.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (rec *statusRecorder) WriteHeader(status int) {
	rec.status = status
	rec.ResponseWriter.WriteHeader(status)
}

// It writes its constant through a wrapper that forwards it.
// corpus: sink/wrapper-forwards
func refuseRecorded(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Contended") == "" {
		return false
	}
	recorder := &statusRecorder{ResponseWriter: w}
	recorder.WriteHeader(http.StatusConflict)
	return true
}

// corpus: sink/redirect-4xx
func redirectLocked(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Moved-Locked") == "" {
		return false
	}
	http.Redirect(w, r, "/api/v2/sink/locked", http.StatusForbidden)
	return true
}

// writeCoded answers code's status, with message as the body.
func writeCoded(w http.ResponseWriter, code apicode.Code, message string) {
	w.WriteHeader(code.Status())
	_ = json.NewEncoder(w).Encode(map[string]string{"error": message})
}

// It hands its code to a writer the census's writer list does not name.
// corpus: sink/writer-outside-list
func refuseRetiredCoded(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Retired") == "" {
		return false
	}
	writeCoded(w, apicode.DocumentRetired, "the document is retired")
	return true
}

// It answers a 403 over the connection it takes from the server.
// corpus: sink/hijack
func refuseOverSocket(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Upgrade") == "" {
		return false
	}
	conn, _, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return false
	}
	defer conn.Close()
	_, _ = conn.Write([]byte("HTTP/1.1 403 Forbidden\r\n\r\n"))
	return true
}
