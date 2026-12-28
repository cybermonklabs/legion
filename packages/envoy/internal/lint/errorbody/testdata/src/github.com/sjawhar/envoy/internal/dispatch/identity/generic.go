package identity

import "net/http"

func WriteJSON[T any](w http.ResponseWriter, status int, v T) {}

func refuseThroughAnInstance(w http.ResponseWriter, v map[string]string) {
	WriteJSON[map[string]string](w, 500, v)                                                                      // want "a write of the error status 500 outside apirefusal"
	WriteJSON[map[string]string](w, http.StatusOK, map[string]string{"code": "FORBIDDEN", "error": "not yours"}) // want "a refusal map passed to a JSON write"
	WriteJSON[map[string]string](w, http.StatusOK, v)
}
