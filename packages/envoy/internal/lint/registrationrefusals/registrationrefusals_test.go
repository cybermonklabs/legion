package registrationrefusals_test

import (
	"path/filepath"
	"testing"

	"golang.org/x/tools/go/analysis/analysistest"

	"github.com/sjawhar/envoy/internal/lint/registrationrefusals"
)

const listener = "github.com/sjawhar/envoy/cmd/listener"

// A listener whose registration route reaches its refusals only through registrationRefusals is
// not reported: its /v1/ middleware (startingGate.ahead, apiAuth, a recorder that wraps the writer)
// hands the request on through each middleware's next http.Handler, the gate dispatches through
// its ServeMux, the server serves the mux, a body is read through http.MaxBytesReader, an answer
// follows the count of its cause in its block or hands the writer a 2xx status of net/http, the
// branch the route's path cannot take writes, the webhook patterns are fields written with
// constants, a wildcard pattern does not match the route, and every refusal cause is a constant of
// registrationRefusalCauses. Controls: the same listener with each bypass of the rule added
// reports each, as its want says: a bare writeJSONError at the start of the route's handler, in
// the ServeHTTP of middleware mounted as a struct literal and in a handler a local function value
// of main holds (and the refusal written through registrationRefusals.writeError beside the first
// is not), http.Error handed the writer through a local function value, WriteHeader taken as a
// method value of the writer, http.NotFoundHandler().ServeHTTP, a middleware's next.ServeHTTP
// whose call hands it http.NotFoundHandler(), WriteHeader on the writer beginMessageRoute returns
// to a two-value assignment and Write on an io.Writer a function's second result holds, the writer
// stored into a slice, a map and a struct field, the writer handed to fmt.Fprintln, an interface
// method and a function-valued field, the route's handler handed to http.TimeoutHandler,
// http.StripPrefix and http.MaxBytesHandler, the server's mux handed to http.TimeoutHandler, a
// mount whose handler net/http makes, a pattern from a loop, a pattern field written with a value
// that is no constant, a wildcard pattern that can serve the route, a cause constant left out of
// registrationRefusalCauses, an element of the list that is no constant, a cause written as a
// literal and a cause made from a value that is no constant; a listener whose /v1/ middleware is
// off the route and whose route makes no call of registrationRefusals reports each, and one that
// declares neither middleware and serves no registration route reports that.
func TestEachBypassOfTheRegistrationRefusalWriterIsReported(t *testing.T) {
	t.Parallel()
	for _, listenerCase := range []string{"clean", "bypasses", "unguarded", "unmounted"} {
		t.Run(listenerCase, func(t *testing.T) {
			t.Parallel()
			analysistest.Run(t, filepath.Join(analysistest.TestData(), listenerCase), registrationrefusals.Analyzer, listener)
		})
	}
}
