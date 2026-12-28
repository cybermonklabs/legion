// Package humaconfig builds the one Huma configuration that the server's API and the document's
// Huma part share. Dispatch's decoder reads each request and the server's refusal writer writes
// each refusal, so the configuration mounts no route of Huma's own, adds nothing to an answer and
// writes JSON exactly as the refusal writer and WriteJSON write it.
package humaconfig

import (
	"encoding/json"
	"io"
	"sync"

	"github.com/danielgtaylor/huma/v2"
)

var setErrors sync.Once

// New is the configuration of an API whose component schemas go to registry, the registry that
// routing.NewRegistry makes. It sets Huma's two process-wide error constructors to newError once,
// on the first call, since Huma reads them when it registers an operation and every API of the
// process answers through one refusal writer; huma.NewError, which Huma calls outside a request,
// passes newError a nil context.
//
// Its one format marshals as WriteJSON does, with Go's default HTML escaping, under
// application/json alone, so each answer and each refusal states application/json whatever the
// request accepts. It holds no Unmarshal: no served operation states a request body, so Huma reads
// none. Huma refuses no unknown query key, since it knows none: the decoder refuses one first.
func New(registry huma.Registry, newError func(ctx huma.Context, status int, message string, errs ...error) huma.StatusError) huma.Config {
	setErrors.Do(func() {
		huma.NewErrorWithContext = newError
		huma.NewError = func(status int, message string, errs ...error) huma.StatusError {
			return newError(nil, status, message, errs...)
		}
	})
	var config huma.Config
	config.OpenAPI = &huma.OpenAPI{Components: &huma.Components{Schemas: registry}}
	config.Formats = map[string]huma.Format{"application/json": {Marshal: encodeJSON}}
	return config
}

func encodeJSON(w io.Writer, v any) error { return json.NewEncoder(w).Encode(v) }
