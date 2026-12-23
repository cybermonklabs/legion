package api

import "net/http"

func replayStoredAnswer(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status) // allowed: replay of bytes from the original Dispatch writer
	_, _ = w.Write(body)
}

func (s *server) writeRefreshed(w http.ResponseWriter, status int, fresh any) {
	WriteJSON(w, status, fresh) // allowed: a kept post read again, at the status its key kept
}
