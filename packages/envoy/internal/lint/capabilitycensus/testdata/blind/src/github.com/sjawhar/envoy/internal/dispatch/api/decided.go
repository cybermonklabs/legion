package api

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/plantdeep"
)

func deepCode(err error) (apicode.Code, bool) {
	if errors.Is(err, plantdeep.ErrDeep) {
		return apicode.ParentInput, true
	}
	return apicode.AlreadyActioned, false
}

// writeDeepError refuses only on a branch that tests deepCode's results, which decide on err, so
// its fallback, a 500, answers no refusal, whatever codes deepCode names.
func (s *server) writeDeepError(w http.ResponseWriter, r *http.Request, err error) {
	code, deep := deepCode(err)
	if deep && code == apicode.ParentInput {
		writeError(w, r, apicode.ParentInput, err.Error())
		return
	}
	writeError(w, r, apicode.InternalError, "internal server error")
}

func init() {
	for _, writer := range []any{(*server).writeDeepError} {
		handlerErrorWriters[fmt.Sprintf("%p", writer)] = true
	}
}
