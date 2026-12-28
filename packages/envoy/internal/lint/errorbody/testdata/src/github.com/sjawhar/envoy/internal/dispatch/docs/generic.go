package docs

import "net/http"

func WriteJSON[K comparable, V any](w http.ResponseWriter, status int, m map[K]V) {}

func refuseThroughAnInstance(w http.ResponseWriter, m map[string]string) {
	WriteJSON[string, string](w, 502, m) // want "a write of the error status 502 outside apirefusal"
	WriteJSON[string, string](w, http.StatusOK, m)
}
