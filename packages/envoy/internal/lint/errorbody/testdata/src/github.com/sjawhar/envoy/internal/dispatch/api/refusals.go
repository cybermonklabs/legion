package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// refusalPair is a code's name and status, as the version a request was mounted at answers it.
func refusalPair(code apicode.Code) (string, int) { return code.Name(), http.StatusConflict }

// refuseOwn writes refusals with bodies of their own through WriteJSON, which the rule refuses
// whatever names the body's code: the code named through refusalPair, and through the code's own
// name.
func refuseOwn(w http.ResponseWriter) {
	name, status := refusalPair(apicode.NoRoute)
	WriteJSON(w, status, map[string]string{"code": name})                                // want `WriteJSON with an error or non-constant status: use the shared refusal writer`
	WriteJSON(w, http.StatusConflict, map[string]string{"code": apicode.NoRoute.Name()}) // want `WriteJSON with an error or non-constant status: use the shared refusal writer`
}

// leftOut holds a code literal whose element leaves its type out, which the rule refuses as it
// refuses any apicode.Code literal outside apicode.
var leftOut = []apicode.Code{{}} // want `an apicode.Code literal outside apicode: use a declared code or condition`
