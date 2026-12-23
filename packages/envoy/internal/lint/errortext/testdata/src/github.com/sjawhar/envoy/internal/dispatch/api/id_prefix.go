package api

import (
	"errors"
	"net/http"
)

const IDAmbiguous = "ID_AMBIGUOUS"

var errAmbiguous = errors.New("the prefix names more than one item")

// writeBody names its code in its third argument, where the allow list reads it.
func writeAmbiguousID(w http.ResponseWriter, r *http.Request, candidates []string) {
	writeBody(w, r, IDAmbiguous, 0, func(name string) any { // allowed: Dispatch-authored sentinel at the allowed site
		return map[string]any{"code": name, "error": errAmbiguous.Error(), "candidates": candidates}
	})
	writeBody(w, r, code, 0, func(name string) any { // want `error text in a refusal body`
		return map[string]any{"code": name, "error": errAmbiguous.Error(), "candidates": candidates}
	})
}
