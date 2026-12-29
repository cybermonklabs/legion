package routing

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// JSONWriter is a response writer that answers in WriteJSON's place, as the layer that names a
// write's recipients in the answer does. WriteJSON finds one by its method, so a type that has to
// be found asserts this interface where it is declared: without it, a method of another name
// compiles and is passed over.
type JSONWriter interface {
	WriteJSON(status int, body any)
}

// WriteJSON writes body as the JSON answer with the given status: the one JSON writer of the
// server. A JSONWriter answers in its place.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	if writer, ok := w.(JSONWriter); ok {
		writer.WriteJSON(status, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}

// WriteError answers err as the server's error writer does (Request.ErrorWriter), for a handler
// outside package api that writes its own answers. A request that reached its handler outside the
// server's chain has no such writer: its error is answered 500 INTERNAL, whatever it is, and logged
// by its type alone, since its text can hold a document's.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	if request, ok := RequestOf(r.Context()); ok && request.ErrorWriter != nil {
		request.ErrorWriter(w, r, err)
		return
	}
	slog.Error("dispatch: a handler's error reached no error writer of its server",
		"method", r.Method, "route", r.Pattern, "error_type", fmt.Sprintf("%T", err), "site", refusalSite())
	name, status := RenderCode(1, apicode.InternalError, 0)
	WriteJSON(w, status, ErrorBody{Code: name, Error: "internal server error"})
}

// ErrorBody is the body of every refusal that gives no richer one.
type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}
