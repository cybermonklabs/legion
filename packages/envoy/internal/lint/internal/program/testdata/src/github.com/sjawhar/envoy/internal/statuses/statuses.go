package statuses // want package:`\Q") internal/statuses (declares 11): statuses.recorder.WriteHeader {status store internal/statuses.recorder.status param 0, status WriteHeader param 0, 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader field internal/statuses.recorder.ResponseWriter}; statuses.Constant {takes writer, status WriteHeader 403, 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader}; statuses.Param {takes writer, status WriteHeader param 1, 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader}; statuses.Either {takes writer, status WriteHeader (either 409 423), 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader}; statuses.Field {takes writer, status WriteHeader field internal/statuses.refusal.status, 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader}; statuses.Result {builds recorder, takes writer, status store internal/statuses.recorder.status 200, status WriteHeader (result 0 of statuses.statusOf - -), 0 statuses.recorder.WriteHeader}; statuses.Named {takes writer, status net/http.Error - - 410, status net/http.Redirect - - - 303, status net/http.Handler.ServeHTTP - -, status net/http.NewResponseController -, status net/http.ResponseController.Flush, status net/http.ResponseController.Hijack, 0 http.Handler.ServeHTTP -> nothing holds 0 as 0}; statuses.Clamped {takes writer, status WriteHeader (either param 1 (result 0 of statuses.clamp - -)), 0 http.ResponseWriter.WriteHeader -> statuses.recorder.WriteHeader}; type statuses.recorder {WriteHeader}}\E$`

// Each call that writes the answer's status is a site, with how it reads that status: a
// WriteHeader call on a ResponseWriter or on a wrapper with its methods, by a constant, a
// parameter, a local of two values, a field and a call's result; a call of net/http that takes
// the writer, by each argument, a ServeHTTP of a handler of net/http, a Hijack and a
// ResponseController's methods; and a store to an int field of a wrapper, which it can write back
// (recorder.WriteHeader's, and Result's literal). A local a call of itself assigns again
// (Clamped's) is read through each value once. A ResponseWriter handed to json.NewEncoder, an
// io.Writer, writes no status, so the summary leaves Encoded out.

import (
	"encoding/json"
	"net/http"
)

type recorder struct {
	http.ResponseWriter
	status int
}

func (rec *recorder) WriteHeader(status int) {
	rec.status = status
	rec.ResponseWriter.WriteHeader(status)
}

type refusal struct{ status int }

func statusOf(word string) int { return len(word) }

func Constant(w http.ResponseWriter) { w.WriteHeader(http.StatusForbidden) }

func Param(w http.ResponseWriter, status int) { w.WriteHeader(status) }

func Either(w http.ResponseWriter, locked bool) {
	status := http.StatusConflict
	if locked {
		status = http.StatusLocked
	}
	w.WriteHeader(status)
}

func Field(w http.ResponseWriter, held refusal) { w.WriteHeader(held.status) }

func Result(w http.ResponseWriter, word string) {
	rec := &recorder{ResponseWriter: w, status: http.StatusOK}
	rec.WriteHeader(statusOf(word))
}

func Named(w http.ResponseWriter, r *http.Request, h http.Handler) {
	http.Error(w, "refused", http.StatusGone)
	http.Redirect(w, r, "/elsewhere", http.StatusSeeOther)
	h.ServeHTTP(w, r)
	controller := http.NewResponseController(w)
	_ = controller.Flush()
	_, _, _ = controller.Hijack()
}

func Encoded(w http.ResponseWriter, body any) { _ = json.NewEncoder(w).Encode(body) }

func clamp(status int) int { return status }

func Clamped(w http.ResponseWriter, status int) {
	held := status
	held = clamp(held)
	w.WriteHeader(held)
}
