package filestest

import (
	"encoding/json"
	"net/http"
)

func gcsError(w http.ResponseWriter, status int, message string) {
	w.WriteHeader(status) // allowed: this fake speaks GCS's JSON protocol, not Dispatch's
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": status, "message": message}})
}
