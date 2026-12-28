package routing

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
)

// WriteJSON writes body as the JSON answer with the given status: the one JSON writer of the
// server. A writer that has a WriteJSON method answers in its place, as the layer that names a
// write's recipients in the answer does.
func WriteJSON(w http.ResponseWriter, status int, body any) {
	if writer, ok := w.(interface{ WriteJSON(status int, body any) }); ok {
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
// outside package api that writes its own answers. It panics for a request with no request value,
// which only a handler called outside the server's chain gets.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	request, ok := RequestOf(r.Context())
	if !ok {
		panic(fmt.Sprintf("routing.WriteError: %s %s reached its handler with no request value, and its error is: %v", r.Method, r.URL.Path, err))
	}
	request.ErrorWriter(w, r, err)
}
