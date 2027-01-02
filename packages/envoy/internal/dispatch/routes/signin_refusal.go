package routes

import (
	"fmt"
	"html"
	"log/slog"
	"net/http"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func init() { apirefusal.Forwards(refuseWait, refuseFailure) }

type waitRefuser func(w http.ResponseWriter, req *http.Request, err error) bool

func refuseWait(w http.ResponseWriter, req *http.Request, err error) bool {
	return apirefusal.WriteWaitRefusal(w, req, routing.FormOfPath(req), err)
}

func refuseFailure(w http.ResponseWriter, req *http.Request, refuse waitRefuser, err error, code apicode.Code, message, line string, fields ...any) {
	if refuse(w, req, err) {
		return
	}
	if !core.AnswersConflict(req, err) && !accesslog.ClosedByClient(w, err) {
		slog.Error(line, append(fields, apirefusal.LogFields(err)...)...)
	}
	apirefusal.Write(w, req, routing.FormOfPath(req), code, message)
}

func signInBusyPage(next string) waitRefuser {
	return func(w http.ResponseWriter, req *http.Request, err error) bool {
		refusal, refused := apirefusal.WaitRefusalOf(req, err)
		if !refused {
			return false
		}
		refusal = refusal.Busy()
		refusal.Announce(w, req, apirefusal.V1)
		name, status, _, _ := apirefusal.RenderCode(apirefusal.V1, refusal.Code, 0)
		accesslog.NoteRefusal(w, name)
		setPageHeaders(w.Header(), req.Host, "", framedByNone)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><title>Dispatch: sign-in not finished</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>Sign-in not finished</h1>
<p>Dispatch is overloaded and could not finish your sign-in, so you are not signed in. Wait a few seconds, then sign in again.</p>
<p><a href="%s">Sign in again</a></p>
</body></html>
`, html.EscapeString("/auth/start?next="+url.QueryEscape(next)))
		return true
	}
}
