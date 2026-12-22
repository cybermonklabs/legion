package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// refusalPair is a code's name and status, as the version a request was mounted at answers it.
func refusalPair(code apicode.Code) (string, int) { return code.Name(), http.StatusConflict }

// refuseOwn writes refusals with bodies of their own through WriteJSON: the code named through
// refusalPair, and through the code's own name.
func refuseOwn(w http.ResponseWriter) {
	name, status := refusalPair(apicode.NoRoute)
	WriteJSON(w, status, map[string]string{"code": name})                                // allowed: a body of its own, its code named through refusalPair
	WriteJSON(w, http.StatusConflict, map[string]string{"code": apicode.NoRoute.Name()}) // allowed: a body of its own, its code named through the code's own name
}

// leftOut holds a code whose type its literal leaves out.
var leftOut = []apicode.Code{{}} // allowed: an element whose type is left out names no type the rule reads
