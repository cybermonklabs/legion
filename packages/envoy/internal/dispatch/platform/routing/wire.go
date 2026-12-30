package routing

import (
	"encoding/json"
	"log/slog"
	"net/http"
)

type UploadFile struct {
	Name        string
	ContentType string
	Content     []byte
}

type ErrorBody struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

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
