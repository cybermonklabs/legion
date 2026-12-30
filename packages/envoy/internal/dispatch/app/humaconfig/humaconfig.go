// Package humaconfig builds the one Huma configuration that the server's API and the document's
// Huma part share. Dispatch's decoder reads each request and the server's refusal writer writes
// each refusal, so the configuration mounts no route of Huma's own, adds nothing to an answer and
// writes JSON exactly as the refusal writer and WriteJSON write it.
package humaconfig

import (
	"encoding/json"
	"io"

	"github.com/danielgtaylor/huma/v2"
)

// ErrorConstructor makes the refusal Huma answers an error with. ctx is nil outside a request, as
// when Huma registers an operation.
type ErrorConstructor = func(ctx huma.Context, status int, message string, errs ...error) huma.StatusError

var constructor ErrorConstructor

// SetErrors sets Huma's error constructors, two variables of the whole process that every API
// reads, so a process sets them once, as its package loads. It panics on a second call, which
// would change the refusals of an API that is already built.
func SetErrors(newError ErrorConstructor) {
	if constructor != nil {
		panic("humaconfig.SetErrors: Huma's error constructor is set for this process, and a second one would answer for every API of it")
	}
	constructor = newError
	huma.NewErrorWithContext = newError
	huma.NewError = func(status int, message string, errs ...error) huma.StatusError {
		return newError(nil, status, message, errs...)
	}
}

// New is the configuration of an API whose component schemas go to registry, the registry that
// routing.NewRegistry makes. It panics where no error constructor is set (SetErrors), since the API
// would answer with Huma's own refusals.
//
// Its one format marshals as WriteJSON does, with Go's default HTML escaping, under
// application/json alone, so each answer and each refusal states application/json whatever the
// request accepts. It holds no Unmarshal: no served operation states a request body, so Huma reads
// none. Huma refuses no unknown query key, since it knows none: the decoder refuses one first.
func New(registry huma.Registry) huma.Config {
	if constructor == nil {
		panic("humaconfig.New: no error constructor is set, and Huma would answer with refusals of its own: call SetErrors as the process's package loads")
	}
	var config huma.Config
	config.OpenAPI = &huma.OpenAPI{Components: &huma.Components{Schemas: registry}}
	config.Formats = map[string]huma.Format{"application/json": {Marshal: encodeJSON}}
	return config
}

func encodeJSON(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }
