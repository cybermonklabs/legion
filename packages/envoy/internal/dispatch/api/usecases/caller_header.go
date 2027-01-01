package usecases

import (
	"context"

	"bufio"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"io"
	"net"
	"net/http"
	"strings"
)

// WithHeldCaller is ctx with held as the place its resolved caller is kept, or none where held is nil.
func WithHeldCaller(ctx context.Context, held *core.HeldCaller) context.Context {
	return context.WithValue(ctx, core.HeldCallerKey{}, held)
}

func callerHeaderOf(r *http.Request, held *core.HeldCaller) (string, bool) {
	actor, human, resolved := held.Caller()
	if !resolved {
		return "", false
	}
	return callerHeaderValue(apiaccess.MeOf(r, actor, human)), true
}

// NameCaller names the request's resolved caller without changing response bodies.
// It must wrap all response writers so cached bodies and refusals use the current resolution.
// Its cache policy must revalidate caller metadata even when the same credential's scopes change.
// A refused read is not stored, so none is served again under its own ETag. A refused write is only
// revalidated: a cache answers no later read from it, and a browser test that reads a refused
// write's body lost it in some runs with no-store and in none without.
// An answer that the handler leaves to net/http or to the answer boundary names the caller too: the
// 200 of a handler that wrote nothing, and the fixed 500 of one that panicked.
func NameCaller(handler http.Handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &callerWriter{ResponseWriter: w, request: r}
		defer answer.name(http.StatusInternalServerError)
		handler.ServeHTTP(answer, r.WithContext(WithHeldCaller(r.Context(), &answer.held)))
		answer.name(http.StatusOK)
	}
}

type callerWriter struct {
	http.ResponseWriter
	request *http.Request
	held    core.HeldCaller
	named   bool
}

func (w *callerWriter) name(status int) {
	if w.named {
		return
	}
	w.named = true
	header := w.Header()
	fields := [...]string{"Authorization", "Cookie", identity.UserHeader, identity.IAPAssertionHeader}
	var varied [len(fields)]bool
	for _, line := range header.Values("Vary") {
		for member := range strings.SplitSeq(line, ",") {
			member = strings.TrimSpace(member)
			for index, field := range fields {
				if strings.EqualFold(member, field) {
					varied[index] = true
				}
			}
		}
	}
	for index, field := range fields {
		if !varied[index] {
			header.Add("Vary", field)
		}
	}
	value, resolved := callerHeaderOf(w.request, &w.held)
	if !resolved {
		delete(header, requestkit.CallerHeader)
		return
	}
	header[requestkit.CallerHeader] = []string{value}
	for _, line := range header.Values("Cache-Control") {
		for directive := range strings.SplitSeq(line, ",") {
			name, _, _ := strings.Cut(directive, "=")
			if strings.EqualFold(strings.TrimSpace(name), "no-store") {
				return
			}
		}
	}
	policy := documentkit.TaggedAnswerCacheControl
	if status >= http.StatusBadRequest && (w.request.Method == http.MethodGet || w.request.Method == http.MethodHead) {
		policy = "private, no-store"
	}
	header.Set("Cache-Control", policy)
}

func (w *callerWriter) WriteHeader(status int) {
	if status >= http.StatusOK {
		w.name(status)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *callerWriter) Write(body []byte) (int, error) {
	w.name(http.StatusOK)
	return w.ResponseWriter.Write(body)
}

func (w *callerWriter) ReadFrom(body io.Reader) (int64, error) {
	w.name(http.StatusOK)
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(w.ResponseWriter, body)
}

func (w *callerWriter) FlushError() error {
	w.name(http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *callerWriter) Flush() {
	_ = w.FlushError()
}

// Hijack serves a socket's upgrade. The upgrader (gorilla/websocket, which the live socket and the
// document service's ygo both use) takes the connection and writes its 101 answer on it in one
// write, reading no header of the writer's, so the connection this hands out adds the caller's
// line to that write (docs.UpgradeLineConn), as docs' upgradeHeaderWriter adds the process's. A
// connection taken for a request that resolved no caller is handed out as it is.
func (w *callerWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	conn, buffered, err := hijacker.Hijack()
	if err != nil || w.named {
		return conn, buffered, err
	}
	w.named = true
	value, resolved := callerHeaderOf(w.request, &w.held)
	if !resolved {
		return conn, buffered, nil
	}
	return docs.UpgradeLineConn(conn, []byte(requestkit.CallerHeader+": "+value+"\r\n")), buffered, nil
}

// Unwrap gives http.ResponseController the writer beneath, so a handler that moves its
// connection's deadlines reaches it through this wrapper.
func (w *callerWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func callerHeaderValue(me apiaccess.MeV2) string {
	field := requestkit.AppendSFText(append(make([]byte, 0, 160), "kind="...), me.Kind)
	for _, member := range [...]struct {
		key   string
		value *string
	}{
		{"person", me.Person}, {"session", me.Session}, {"service", me.Service},
		{"project", me.Project}, {"project_scope", me.ProjectScope},
	} {
		if member.value != nil {
			field = requestkit.AppendSFText(append(append(append(field, ", "...), member.key...), '='), *member.value)
		}
	}
	field = append(field, ", scopes=("...)
	for index, scope := range me.Scopes {
		if index > 0 {
			field = append(field, ' ')
		}
		field = requestkit.AppendSFText(field, scope)
	}
	field = append(field, ')')
	if me.Cut != nil {
		field = requestkit.AppendSFText(append(field, ", cut="...), *me.Cut)
	}
	field = append(field, ", sign_in_required"...)
	if !me.SignInRequired {
		field = append(field, "=?0"...)
	}
	return string(field)
}
