// Package humaconfig builds the one Huma configuration that the server's API and the document's
// Huma part share. It mounts no route of Huma's own, adds nothing to an answer, reads a body by
// routing.ReadJSON and writes JSON exactly as the server's refusal writer and WriteJSON write it.
package humaconfig

import (
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"io"
	"log/slog"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// ErrorConstructor makes the refusal Huma answers an error with. ctx is nil outside a request, as
// when Huma registers an operation.
type ErrorConstructor = func(ctx huma.Context, status int, message string, errs ...error) huma.StatusError

var constructor ErrorConstructor

// SetErrors sets Huma's error constructors, and that Huma matches a body's member in its own case
// alone, as ReadJSON does. They are variables of the whole process that every API reads, so a process
// sets them once, as its package loads. It panics on a second call, which would change the refusals of
// an API that is already built.
func SetErrors(newError ErrorConstructor) {
	if constructor != nil {
		panic("humaconfig.SetErrors: Huma's error constructor is set for this process, and a second one would answer for every API of it")
	}
	constructor = newError
	huma.ValidateStrictCasing = true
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
// application/json alone, so each answer states application/json whatever the request accepts, and
// each refusal the type of its own form (routing.Problem). A body's member is required only where its
// tag says so, and a member that the type does not declare is passed over, as the server's decoder
// does both. Huma refuses no unknown query key: routing refuses one before Huma reads.
func New(registry huma.Registry) huma.Config {
	if constructor == nil {
		panic("humaconfig.New: no error constructor is set, and Huma would answer with refusals of its own: call SetErrors as the process's package loads")
	}
	var config huma.Config
	config.OpenAPI = &huma.OpenAPI{Components: &huma.Components{Schemas: registry}}
	config.Formats = map[string]huma.Format{"application/json": {Marshal: encodeJSON, Unmarshal: routing.ReadJSON}}
	config.FieldsOptionalByDefault = true
	config.AllowAdditionalPropertiesByDefault = true
	return config
}

func encodeJSON(w io.Writer, v any) error {
	if err := jsonv2.MarshalWrite(w, v, json.DefaultOptionsV1()); err != nil {
		return err
	}
	_, err := io.WriteString(w, "\n")
	return err
}

// API is the API of config on mux. Huma looks for the format of application/problem+json under the name
// "json", and would state that name as the type of an answer to a request that accepts it. So the one
// format encodes each answer here, whatever its type, and reads each body, whose type the chain before
// Huma has judged.
//
// The body goes out as it is encoded, since a list with display trees is many times the size of what the
// server read. Its status is sent by then, so where the encoding or a write fails on the way API ends the
// connection, and no client takes the part that it got for the whole. A failure before the first byte is
// logged in place of Huma's panic, as routing.WriteJSON does.
func API(mux humago.Mux, config huma.Config) huma.API {
	return oneFormat{API: humago.New(mux, config), config: config}
}

type oneFormat struct {
	huma.API
	config huma.Config
}

func (api oneFormat) Config() huma.Config { return api.config }

func (oneFormat) Unmarshal(_ string, data []byte, v any) error { return routing.ReadJSON(data, v) }

func (oneFormat) Marshal(w io.Writer, _ string, v any) error {
	sent := &begunBody{Writer: w}
	err := encodeJSON(sent, v)
	if err == nil {
		return nil
	}
	if !sent.begun || !accesslog.NoteCutBody(w.(http.ResponseWriter)) {
		slog.Warn("dispatch: write json failed", "error", err)
	}
	if sent.begun {
		panic(http.ErrAbortHandler)
	}
	return nil
}

type begunBody struct {
	io.Writer
	begun bool
}

func (body *begunBody) Write(part []byte) (int, error) {
	body.begun = true
	return body.Writer.Write(part)
}
