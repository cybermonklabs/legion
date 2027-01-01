//go:build testhooks

package apirefusal

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/refusalform"
)

// Violation is a refusal the writer wrote, or would not send, that its route's policy does not
// allow: the route, the scope the write was made in, the code and the reason in words.
type Violation struct {
	Route  string
	Scope  Scope
	Code   apicode.Code
	Detail string
}

// PolicyHooks is what a test hears of a route's violations. Where Report is set it takes each
// one, and the writer logs no line for an undeclared code; where it is nil the writer logs as it
// does in production. Beside Report, the writer hands the violation to the receiver of the request
// it belongs to, where its context carries one (WithViolationReport).
type PolicyHooks struct {
	Report func(Violation)
}

type violationReportKey struct{}

// WithViolationReport is ctx with report as the receiver of each violation a write for the
// request it belongs to makes, which the writer calls beside its route's Report. The route's
// Report hears every request the route serves at once; this hears the one request, so a test that
// sends it learns of that request's violations alone.
func WithViolationReport(ctx context.Context, report func(Violation)) context.Context {
	return context.WithValue(ctx, violationReportKey{}, report)
}

func (h PolicyHooks) aroundUndeclaredLog(r *http.Request, route string, scope Scope, code apicode.Code, log func()) func() {
	if h.report(r, Violation{Route: route, Scope: scope, Code: code, Detail: "the code is not declared by its route"}) {
		return func() {}
	}
	return log
}

func (h PolicyHooks) afterUnsentBody(r *http.Request, route string, scope Scope, code apicode.Code, problem string) {
	h.report(r, Violation{Route: route, Scope: scope, Code: code, Detail: problem})
}

func (h PolicyHooks) report(r *http.Request, violation Violation) bool {
	if receive, _ := r.Context().Value(violationReportKey{}).(func(Violation)); receive != nil {
		receive(violation)
	}
	if h.Report == nil {
		return false
	}
	h.Report(violation)
	return true
}

// Render is the status and the bytes Write would answer in the form V1 or V2, without a response
// writer, and with no trailing newline: json.Marshal's bytes, for a body that travels inside
// another message, where no request exists. It records and checks nothing, and notes nothing on
// an access-log line, since no request carries a route's policy or a line, and a code the form
// does not answer is rendered as RenderCode renders it.
func Render(form refusalform.Form, code apicode.Code, message string) (int, []byte) {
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
