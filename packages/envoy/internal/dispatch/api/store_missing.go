package api

import (
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
)

// writeDatabaseUnavailable answers 503 DATABASE_UNAVAILABLE, the one answer of a server built with
// no store (errDatabaseUnavailable). It is the one place the non-test files of this package name
// the code, besides the layer policy that lists it (apiRoute.layerRefusalCodes), and it is only
// ever called from outside a route's handler: from answerStoreMissing, and from writeHandlerError
// for a layer that met the error (TestOnlyTheStoreHelperMakesDatabaseUnavailable). No route's row
// declares the code, so a handler that wrote it would be held to the declared set and fail.
func writeDatabaseUnavailable(w http.ResponseWriter, r *http.Request) {
	writeError(w, r, apicode.DatabaseUnavailable, "database unavailable")
}

// answerStoreMissing is the layer just outside the mark of a route's handler scope
// (apirefusal.WithHandlerScopeSlot), which routeHandler wraps around route.Handler: it runs
// handler with that mark, which carries the slot for the store the handler did not find. A handler
// that returns errDatabaseUnavailable to writeHandlerError writes nothing there and notes the
// missing store on the slot, and once the handler has returned having written nothing, this layer
// answers in its stead (writeDatabaseUnavailable) for the request it was given, which carries no
// handler mark, so the answer is a layer's write.
//
// It sits inside the keyed layer, so a keyed write that met the missing store is answered 503
// through that layer, which releases the key it claimed on a 5xx as it does for any answer.
func answerStoreMissing(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, missing := apirefusal.WithHandlerScopeSlot(r.Context())
		answered := &answeredWriter{ResponseWriter: w}
		handler(answered, r.WithContext(ctx))
		if *missing && !answered.wrote {
			writeDatabaseUnavailable(w, r)
		}
	}
}

// answeredWriter is the writer the handler under answerStoreMissing is given: the layer's own,
// noting whether anything was written to it, a status or a byte. It unwraps to the writer it wraps,
// so accesslog.MarkClosedByClient and http.ResponseController still reach the layers below it.
type answeredWriter struct {
	http.ResponseWriter
	wrote bool
}

func (w *answeredWriter) WriteHeader(status int) {
	w.wrote = true
	w.ResponseWriter.WriteHeader(status)
}

func (w *answeredWriter) Write(body []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(body)
}

// ReadFrom keeps the server's own copy for a body written as it goes (a document version's bytes
// by io.Copy), so a download still streams as it did, with no 32 KiB buffer of its own.
func (w *answeredWriter) ReadFrom(body io.Reader) (int64, error) {
	w.wrote = true
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(writeOnly{w.ResponseWriter}, body)
}

// writeJSON hands a JSON answer whole to the writer below, as WriteJSON would have handed it, so
// a layer that adds members to such an answer (writeRecipientWriter) still sees it whole.
func (w *answeredWriter) writeJSON(status int, body any) {
	w.wrote = true
	WriteJSON(w.ResponseWriter, status, body)
}

// Unwrap is the writer this one wraps (http.ResponseController's convention).
func (w *answeredWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
