package routes

import (
	"fmt"
	"html"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
)

type refusalPages struct {
	title   string
	reasons map[apicode.Code]string
	other   string
	action  string
	again   func(*http.Request) string
}

var signInRefusalReasons = map[apicode.Code]string{
	apicode.SigninUnconfigured: "Google sign-in is not set up on this server. Ask the person who runs it.",
	apicode.SigninUnavailable:  "The sign-in service does not answer at the moment. Wait a minute, then sign in again.",
	apicode.AuthParamsInvalid:  "The sign-in was cancelled or refused, or its address came back incomplete.",
	apicode.AuthStateInvalid:   "This sign-in is too old, or another browser started it.",
	apicode.SigninFailed:       "Dispatch could not use the answer of the sign-in service.",
	apicode.SigninSuperseded:   "Another Google account signed in with the same email address at the same time.",
	apicode.DatabaseBusy:       "Dispatch is overloaded and could not finish your sign-in, so you are not signed in. Wait a few seconds, then sign in again.",
}

var githubLinkRefusalReasons = map[apicode.Code]string{
	apicode.GitHubLinkUnconfigured:  "GitHub links are not set up on this server. Ask the person who runs it.",
	apicode.GitHubLinkParamsInvalid: "The link was cancelled or refused at GitHub, or its address came back incomplete.",
	apicode.GitHubLinkStateInvalid:  "This link is too old, or it was started at an address that Dispatch does not serve.",
	apicode.NoIdentity:              "You are not signed in to Dispatch.",
	apicode.BrowserSignInRequired:   "Dispatch links a GitHub account only for a person who signed in in this browser.",
	apicode.SigninUnavailable:       "Dispatch cannot check your sign-in at the moment. Wait a minute, then start again.",
	apicode.Overloaded:              "Dispatch is overloaded, and nothing of this request ran. Wait a few seconds, then start again.",
	apicode.DatabaseBusy:            "Dispatch is overloaded and could not start the link. Wait a few seconds, then start again.",
}

func signInRefusalPages(again func(*http.Request) string) refusalPages {
	return refusalPages{
		title:   "Sign-in did not finish",
		reasons: signInRefusalReasons,
		other:   "Dispatch could not complete the sign-in.",
		action:  "Sign in again",
		again:   again,
	}
}

func githubLinkRefusalPages() refusalPages {
	return refusalPages{
		title:   "GitHub was not linked",
		reasons: githubLinkRefusalReasons,
		other:   "Dispatch could not link your GitHub account.",
		action:  "Start again in Settings",
		again:   func(*http.Request) string { return githubLinkSettingsPage },
	}
}

func signInAddress(next string) string {
	return "/auth/start?next=" + url.QueryEscape(next)
}

func signInToAskedPage(req *http.Request) string {
	return signInAddress(signInNext(req.URL.Query().Get("next")))
}

func (r *router) signInToPendingPage(req *http.Request) string {
	next := "/"
	if cookie, err := req.Cookie(oauthStateCookie); err == nil {
		if pending, ok := verifyOAuthState(r.ctx.SigningKey, cookie.Value, time.Now()); ok {
			next = pending.Next
		}
	}
	return signInAddress(next)
}

func (p refusalPages) answering(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		w.Header().Add("Vary", "Accept")
		if asksForPage(req) {
			w = &refusalPageWriter{ResponseWriter: w, pages: p, req: req}
		}
		next(w, req)
	}
}

func asksForPage(req *http.Request) bool {
	return strings.Contains(strings.ToLower(strings.Join(req.Header.Values("Accept"), ",")), "text/html")
}

type refusalPageWriter struct {
	http.ResponseWriter
	pages    refusalPages
	req      *http.Request
	code     apicode.Code
	name     string
	answered bool
}

func (w *refusalPageWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *refusalPageWriter) RecordRefusalCode(code apicode.Code, callStatus int) {
	w.code = code
	w.name, _, _, _ = apirefusal.RenderCode(refusalform.V1, code, callStatus)
	apirefusal.RecordCode(w.ResponseWriter, code, callStatus)
}

func (w *refusalPageWriter) WriteHeader(status int) {
	if w.name == "" {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	reason, ok := w.pages.reasons[w.code]
	if !ok {
		reason = w.pages.other
	}
	w.answered = true
	deadEnd{
		title: w.pages.title, reason: reason, code: w.name, address: w.pages.again(w.req), action: w.pages.action,
	}.write(w.ResponseWriter, w.req.Host, status)
}

func (w *refusalPageWriter) Write(body []byte) (int, error) {
	if w.answered {
		return len(body), nil
	}
	return w.ResponseWriter.Write(body)
}

type deadEnd struct {
	title, reason, code, address, action string
}

func (d deadEnd) write(w http.ResponseWriter, host string, status int) {
	setPageHeaders(w.Header(), host, "", framedByNone)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	setNoStoreNoReferrer(w.Header())
	w.WriteHeader(status)
	code := ""
	if d.code != "" {
		code = "<p><small>Code: " + html.EscapeString(d.code) + "</small></p>\n"
	}
	_, _ = fmt.Fprintf(w, `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Dispatch: %[1]s</title></head>
<body style="font-family:system-ui,sans-serif;max-width:40rem;margin:4rem auto;padding:0 1rem">
<h1>%[1]s</h1>
<p>%[2]s</p>
<p><a href="%[3]s">%[4]s</a></p>
%[5]s</body></html>
`, html.EscapeString(d.title), html.EscapeString(d.reason), html.EscapeString(d.address), html.EscapeString(d.action), code)
}
