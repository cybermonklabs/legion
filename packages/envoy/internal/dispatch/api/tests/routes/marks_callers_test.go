//go:build testhooks

package routes_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog/accesslogtest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// marksMove is a request of an old route beside the one of /me/marks that takes its place, on two targets in one project.
// wrong is the id of a thing of another kind, and holds is what the old route's answer carries where it is taken. each is
// whether every caller gets a target of its own, and named is whether the restricted member alone is sent, in the project that
// names them.
type marksMove struct {
	name, old          string
	gone, wrong, holds string
	each, named        bool
	target             func() string
	was, is            func(id string) callerSend
}

// marksDifference is an answer of /me/marks that is not the one of the old route, and why it is wanted.
type marksDifference struct {
	move, was, is     string
	projects, callers []string
	reason            string
}

var (
	marksInEach  = []string{"private", "public"}
	marksHidden  = []string{"private"}
	marksUnseen  = []string{"personal-person", "personal-person-login", "personal-person-approve", "outsider"}
	marksLimited = []string{"restricted"}
	marksWrong   = []string{"cookie-wrong-kind"}
)

const (
	marksNaming    = " of the project that names them"
	marksNoLimited = "R3: a member who sees only the projects that name them marks nothing at /me/marks"
	marksNamesKind = "the code names the kind of the thing that is missing"
	marksNotSilent = "the old route answers 204 whatever it wrote, and a mark is refused where its caller reads no such thread"
)

var marksDifferences = []marksDifference{
	{"pin an issue", "404 ISSUE_NOT_FOUND", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"read a document", "404 ARTIFACT_NOT_FOUND", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"agree with an answer", "404 NOT_FOUND", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"ask what was read of a document", "404 ARTIFACT_NOT_FOUND", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"pin an issue" + marksNaming, "taken", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"read a document" + marksNaming, "taken", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"agree with an answer" + marksNaming, "taken", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"ask what was read of a document" + marksNaming, "taken", "403 RESTRICTED_MEMBER", marksInEach, marksLimited, marksNoLimited},
	{"read a thread", "taken", "404 THREAD_NOT_FOUND", marksHidden, marksUnseen, marksNotSilent},
	{"read a thread", "taken", "404 THREAD_NOT_FOUND", marksInEach, marksWrong, marksNotSilent},
	{"agree with an answer", "404 NOT_FOUND", "404 ANSWER_NOT_FOUND", marksHidden, marksUnseen, marksNamesKind},
	{"agree with an answer", "409 ANSWER_NOT_FOUND", "404 ANSWER_NOT_FOUND", marksInEach, marksWrong, "an answer that is not there is 404, as each other thing is"},
	{"pin an issue", "404 NOT_FOUND", "404 ISSUE_NOT_FOUND", []string{"public"}, marksWrong, marksNamesKind},
	{"ask what was read of a document", "404 ARTIFACT_NOT_FOUND", "taken", marksHidden, marksUnseen, "a list leaves out an id that its caller does not read"},
	{"pin an agent", "taken", "403 SESSION_SCOPE", marksInEach, []string{"session-other"}, "R3: an item of the kind agent is refused to an agent's own token for another session, as in /api/v2 today"},
}

func marksMoves(t *testing.T, w *callerWorld, placed string) []marksMove {
	t.Helper()
	now := apitest.DriveClock(0, time.RFC3339Nano)
	patch := func(body map[string]any) callerSend {
		return callerSend{method: http.MethodPatch, target: "/api/v2/me/marks", body: body, header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
	}
	mark := func(kind string, fields map[string]any) func(string) callerSend {
		return func(id string) callerSend {
			item := maps.Clone(fields)
			item["kind"], item["id"] = kind, id
			return patch(map[string]any{"items": []map[string]any{item}})
		}
	}
	put := func(before, after string, body map[string]any) func(string) callerSend {
		return func(id string) callerSend {
			return callerSend{method: http.MethodPut, target: before + id + after, body: body}
		}
	}
	get := func(target string) func(string) callerSend {
		return func(id string) callerSend { return callerSend{method: http.MethodGet, target: target + id} }
	}
	set := func(path, through string, kinds string) func(string) callerSend {
		return func(string) callerSend {
			return callerSend{method: http.MethodPost, target: path, body: map[string]any{kinds: []string{"agent"}, through: now},
				header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
		}
	}
	filter := func(query string, body map[string]any) func(string) callerSend {
		return func(string) callerSend {
			send := patch(body)
			send.target += query
			return send
		}
	}
	none := func() string { return "" }

	issue := func() string {
		created := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": placed, "title": "A marked issue", "spec": "# Spec\n\nA passage.", "force": true}, "alice")
		apitest.RequireTaken(t, "create an issue of "+placed, created, http.StatusCreated)
		made := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, w.database, made.Document)
		return made.Key
	}
	document := func() string {
		id := testserver.CreateProjectDocument(t, w.handler, placed, "notes-"+uuid.NewString()[:8]+".md", "# Notes\n\nA passage.").ID
		testserver.AwaitSettled(t, w.database, id)
		return id
	}
	home := issue()
	thread := func() string { return w.tour.Comment(t, apitest.TourIssue{Key: home}) }
	asks := map[string]string{"999999999": uuid.NewString()}
	eventOf := func(ask, kind string) string {
		event := w.strings(t, `select id::text from events where type = $2 and payload->>'id' = $1`, ask, kind)[0]
		asks[event] = ask
		return event
	}
	var read []string
	readable := func() string {
		read = append(read, document())
		return read[len(read)-1]
	}
	answered := func() string {
		return w.answeredByAlice(t, home, "Which way does alice go?")
	}
	answer := func() string { return eventOf(answered(), "ask.answered") }
	session := func() string {
		name := "ses_marked_" + uuid.NewString()[:8]
		w.placeSession(t, name, placed)
		return name
	}

	return []marksMove{
		{name: "pin an issue", old: "PUT /api/v1/me/issues/{key}/state", gone: placed + "-9999", wrong: document(), target: issue,
			was: put("/api/v1/me/issues/", "/state", map[string]any{"pinned": true}), is: mark("issue", map[string]any{"pinned": true})},
		{name: "pin an agent", old: "PUT /api/v1/me/agents/{session_id}/state", gone: "ses_marked_gone", each: true, target: session,
			was: put("/api/v1/me/agents/", "/state", map[string]any{"pinned": true}), is: mark("agent", map[string]any{"pinned": true})},
		{name: "read a document", old: "PUT /api/v1/me/documents/{id}/read", gone: uuid.NewString(), wrong: thread(), target: readable,
			was: put("/api/v1/me/documents/", "/read", map[string]any{"version": 1}), is: mark("artifact", map[string]any{"read_version": 1})},
		{name: "read a thread", old: "PUT /api/v1/me/threads/{id}/read", gone: uuid.NewString(), wrong: document(), target: thread,
			was: put("/api/v1/me/threads/", "/read", map[string]any{"read_through": now}), is: mark("thread", map[string]any{"read_through": now})},
		{name: "agree with an answer", old: "PUT /api/v1/asks/{id}/agreement", gone: "999999999", wrong: eventOf(answered(), "ask.opened"), target: answer,
			was: func(event string) callerSend {
				return callerSend{method: http.MethodPut, target: "/api/v1/asks/" + asks[event] + "/agreement",
					raw: []byte(`{"answer_event_id":` + event + `,"agreed":true}`), contentType: "application/json"}
			}, is: mark("answer", map[string]any{"agreed": true})},
		{name: "mark every agent thread read", old: "POST /api/v1/me/inbox/read", target: none,
			was: set("/api/v1/me/inbox/read", "read_through", "kind"),
			is:  filter("", map[string]any{"filter": map[string]any{"kind": []string{"agent"}}, "set": map[string]any{"read_through": now}})},
		{name: "mark one type read", old: "POST /api/v1/me/inbox/read-by-type", target: none,
			was: set("/api/v1/me/inbox/read-by-type", "read_through", "type"), is: filter("?type=agent", map[string]any{"set": map[string]any{"read_through": now}})},
		{name: "put every agent thread away", old: "POST /api/v1/me/inbox/dismiss", target: none,
			was: set("/api/v1/me/inbox/dismiss", "dismiss_through", "kind"),
			is:  filter("", map[string]any{"filter": map[string]any{"kind": []string{"agent"}}, "set": map[string]any{"dismissed_through": now}})},
		{name: "put one type away", old: "POST /api/v1/me/inbox/dismiss-by-type", target: none,
			was: set("/api/v1/me/inbox/dismiss-by-type", "dismiss_through", "type"), is: filter("?type=agent", map[string]any{"set": map[string]any{"dismissed_through": now}})},
		{name: "list the issue marks", old: "GET /api/v1/me/state", target: none, was: get("/api/v1/me/state"), is: get("/api/v2/me/marks?kind=issue")},
		{name: "list the agent marks", old: "GET /api/v1/me/agents/state", target: none, was: get("/api/v1/me/agents/state"), is: get("/api/v2/me/marks?kind=agent")},
		{name: "list the agreements", old: "GET /api/v1/me/agreements", target: none, was: get("/api/v1/me/agreements"), is: get("/api/v2/me/marks?kind=answer")},
		{name: "ask what was read of a document", old: "GET /api/v1/me/documents/{id}/read", gone: uuid.NewString(), holds: `"version":1`, target: func() string { return read[0] },
			was: func(id string) callerSend {
				return callerSend{method: http.MethodGet, target: "/api/v1/me/documents/" + id + "/read"}
			}, is: get("/api/v2/me/marks?kind=artifact&ids=")},
	}
}

var marksVolatile = regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]*"|"(seq|ask_id|answer_event_id)": ("[^"]*"|\d+)`)

func (w *callerWorld) marksLeft(t *testing.T, id, after string) string {
	t.Helper()
	var left []string
	for _, table := range []string{"user_threads", "user_document_reads", "user_issue_state", "user_agent_state", "user_agent_read", "user_agent_pin", "answer_agreements"} {
		for _, row := range w.strings(t, `select to_jsonb(m)::text from `+table+` m
			where exists (select from jsonb_each_text(to_jsonb(m)) field where field.value = $1) order by m.login`, id) {
			left = append(left, table+" "+row)
		}
	}
	left = append(left, w.strings(t, `select jsonb_build_array(type, actor, payload, notify, issue_key)::text from events
		where id > $2::bigint and (issue_key = $1 or payload::text like '%"' || $1 || '"%') order by id`, id, after)...)
	return strings.ReplaceAll(marksVolatile.ReplaceAllString(strings.Join(left, "\n"), "$1"), `"`+id+`"`, `"the target"`)
}

// TestEveryCallerIsAnsweredAtTheMarksAsAtTheRouteTheyReplace sends each kind of caller (capturedCallers) to each old route of a
// person's marks, and the request that takes its place to /me/marks, in a world whose projects are private and in one whose
// projects are public. Both are taken, or both are refused with one status and one code, and what both wrote is the same row
// and the same events. marksDifferences are the ones that are wanted, and each of them occurs. A caller that is answered 404 at
// /me/marks, or a list where the old route refused them, is answered the same, byte for byte, about a thing that does not
// exist, and such a list is empty. The member whom only one project names marks the things of that project at the old routes,
// and /me/marks refuses them and stores nothing.
func TestEveryCallerIsAnsweredAtTheMarksAsAtTheRouteTheyReplace(t *testing.T) {
	t.Parallel()
	headed := func(name, header, value string) capturedCaller {
		return capturedCaller{id: name, present: func(t *testing.T, w *callerWorld, send callerSend, target callerTarget) *http.Request {
			request := callerCookie("alice")(t, w, send, target)
			request.Header.Set(header, value)
			return request
		}}
	}
	callers := append(slices.Clone(capturedCallers), headed("cookie-if-match", "If-Match", `"another"`), headed("cookie-run", contracts.GoingRunHeader, uuid.NewString()))
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for projects, server := range map[string]callerServer{"private": {}, "public": {public: true}} {
		t.Run(projects, func(t *testing.T) {
			t.Parallel()
			logged, logs := apitest.ServerLog()
			w := newCallerWrites(t, server, service, iap, logs)
			moves, targets := marksMoves(t, w, w.tour.Project(t)), map[string][2]string{}
			for _, move := range marksMoves(t, w, callerOtherProject) {
				if slices.Contains([]string{"pin an issue", "read a document", "agree with an answer", "ask what was read of a document"}, move.name) {
					move.name, move.wrong, move.named = move.name+marksNaming, "", true
					moves = append(moves, move)
				}
			}
			for _, move := range moves {
				if !move.each {
					targets[move.name] = [2]string{move.target(), move.target()}
				}
			}
			w.privatize(t)
			made := w.strings(t, `select key from projects where key <> $1 order by key`, callerOtherProject)
			wanted, sent := map[string]bool{}, map[string]int{}
			for _, move := range moves {
				hold := func(caller capturedCaller, olds, next string) (took bool) {
					t.Helper()
					send := func(send callerSend, session string) *httptest.ResponseRecorder {
						response := httptest.NewRecorder()
						request := caller.present(t, w, send, callerTarget{project: made[0], projects: made, session: session, person: true})
						sent[request.Method+" "+request.URL.Path]++
						w.handler.ServeHTTP(response, request)
						return response
					}
					said := func(response *httptest.ResponseRecorder) string {
						if response.Code < http.StatusBadRequest {
							return "taken"
						}
						return fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code)
					}
					sessionOf := func(id string) string {
						if move.each {
							return id
						}
						return ""
					}
					old := send(move.was(olds), sessionOf(olds))
					was, answer := said(old), send(move.is(next), sessionOf(next))
					if was == "taken" && !strings.Contains(old.Body.String(), move.holds) {
						t.Errorf("%s as %s is answered %s at %s, want %s in it", move.name, caller.id, old.Body, move.old, move.holds)
					}
					is := said(answer)
					listed := is == "taken" && was != "taken"
					if listed && !strings.HasPrefix(answer.Body.String(), `{"items":[],"total":0,`) {
						t.Errorf("%s as %s is refused with %s at %s and gets %s at /me/marks, want an empty list", move.name, caller.id, was, move.old, answer.Body)
					}
					if listed || answer.Code == http.StatusNotFound {
						missing := send(move.is(move.gone), "")
						for _, response := range []*httptest.ResponseRecorder{answer, missing} {
							response.Header().Del("Date")
							response.Header().Del(contracts.IdempotencyKeyHeader)
						}
						if got, want := strings.ReplaceAll(answer.Body.String(), next, "the id"), strings.ReplaceAll(missing.Body.String(), move.gone, "the id"); got != want ||
							!maps.EqualFunc(answer.Header(), missing.Header(), slices.Equal) {
							t.Errorf("%s as %s is answered %v %s, and of a thing that does not exist %v %s, want the same", move.name, caller.id, answer.Header(), got, missing.Header(), want)
						}
					}
					if was == is {
						return was == "taken"
					}
					at := slices.IndexFunc(marksDifferences, func(d marksDifference) bool {
						return slices.Contains(d.projects, projects) && d.move == move.name && slices.Contains(d.callers, caller.id) && d.was == was && d.is == is
					})
					if at >= 0 {
						t.Logf("%s as %s is answered %s at %s and %s at /me/marks: %s", move.name, caller.id, was, move.old, is, marksDifferences[at].reason)
					} else {
						t.Errorf("%s as %s is answered %s at %s and %s at /me/marks: %s", move.name, caller.id, was, move.old, is, apitest.CutBody(answer.Body.String()))
					}
					wanted[move.name+" "+caller.id] = true
					return false
				}
				for _, caller := range callers {
					if caller.only != nil && !slices.Contains(caller.only, move.old) || move.named && caller.id != "restricted" {
						continue
					}
					target := targets[move.name]
					if move.each {
						target = [2]string{move.target(), move.target()}
					}
					after := w.strings(t, `select coalesce(max(id), 0)::text from events`)[0]
					took := hold(caller, target[0], target[1])
					if !took && !move.named || target[0] == "" || strings.HasPrefix(move.old, http.MethodGet) {
						continue
					}
					was, is := w.marksLeft(t, target[0], after), w.marksLeft(t, target[1], after)
					if move.named && (was == "" || is != "") {
						t.Errorf("%s as %s left %q through %s, want a mark, and %q through /me/marks, want none", move.name, caller.id, was, move.old, is)
					}
					if took && (was != is || was == "") {
						t.Errorf("%s as %s left\n%s\nthrough %s, and through /me/marks\n%s", move.name, caller.id, was, move.old, is)
					}
				}
				if move.wrong != "" {
					hold(capturedCaller{id: "cookie-wrong-kind", present: callerCookie("alice")}, move.wrong, move.wrong)
				}
			}
			for _, difference := range marksDifferences {
				for _, caller := range difference.callers {
					if slices.Contains(difference.projects, projects) && !wanted[difference.move+" "+caller] {
						t.Errorf("%s as %s is listed as a wanted difference (%s), and the two answers are the same", difference.move, caller, difference.reason)
					}
				}
			}
			lines := map[string]int{}
			for _, line := range apitest.AccessLines(t, logged) {
				lines[accesslogtest.Field(line, "method")+" "+accesslogtest.Field(line, "route")]++
			}
			for _, route := range []string{"GET /api/v2/me/marks", "PATCH /api/v2/me/marks"} {
				if sent[route] == 0 || lines[route] != sent[route] {
					t.Errorf("the access log names %s on %d lines, want one for each of the %d requests", route, lines[route], sent[route])
				}
			}
		})
	}
}
