//go:build testhooks

package apirefusal

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Render is the status and the bytes Write would answer in the form V1 or V2, without a response
// writer, and with no trailing newline: json.Marshal's bytes, for a body that travels inside
// another message, where no request exists. It records and checks nothing, and notes nothing on
// an access-log line, since no request carries a route's policy or a line, and a code the form
// does not answer is rendered as RenderCode renders it.
func Render(form Form, code apicode.Code, message string) (int, []byte) {
	name, status, _, _ := RenderCode(form, code, 0)
	body, _ := json.Marshal(newBody(name, message))
	return status, body
}

// Relay answers with a body another process rendered (Render) and the status it rendered it with,
// as it is: the bytes are written unchanged under a JSON Content-Type. It takes no code, so no
// declared set can check what it writes. The access-log line of the request w answers names the
// body's top-level code string, read once and ignored when the body holds none.
func Relay(w http.ResponseWriter, status int, body []byte) {
	NoteBodyCode(w, body)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(body); err != nil {
		slog.Warn("dispatch: write json failed", LogFields(err)...)
	}
}

// WithViolationReport is ctx with report as the receiver of each violation a write for the
// request it belongs to makes, which the writer calls beside its route's Report. The route's
// Report hears every request the route serves at once; this hears the one request, so a test that
// sends it learns of that request's violations alone.
func WithViolationReport(ctx context.Context, report func(Violation)) context.Context {
	return context.WithValue(ctx, violationReportKey{}, report)
}

type violationReportKey struct{}

func init() {
	requestReport = func(ctx context.Context, violation Violation) {
		if receive, _ := ctx.Value(violationReportKey{}).(func(Violation)); receive != nil {
			receive(violation)
		}
	}
}
