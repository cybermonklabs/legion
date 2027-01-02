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

type busyPage struct{ title, heading, text, address, action string }

func (page busyPage) refuse(w http.ResponseWriter, req *http.Request, err error) bool {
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
<html lang="en"><head><meta charset="utf-8"><title>Dispatch: %s</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>%s</h1>
<p>%s</p>
<p><a href="%s">%s</a></p>
</body></html>
`, page.title, page.heading, page.text, html.EscapeString(page.address), page.action)
	return true
}

func signInBusyPage(next string) waitRefuser {
	return busyPage{
		title: "sign-in not finished", heading: "Sign-in not finished",
		text:    "Dispatch is overloaded and could not finish your sign-in, so you are not signed in. Wait a few seconds, then sign in again.",
		address: "/auth/start?next=" + url.QueryEscape(next), action: "Sign in again",
	}.refuse
}

func githubLinkBusyPage(w http.ResponseWriter, req *http.Request, err error) bool {
	return busyPage{
		title: "GitHub link not started", heading: "GitHub link not started",
		text:    "Dispatch is overloaded and could not start the link to your GitHub account. Wait a few seconds, then start again in Settings.",
		address: githubLinkSettingsPage, action: "Back to Settings",
	}.refuse(w, req, err)
}
