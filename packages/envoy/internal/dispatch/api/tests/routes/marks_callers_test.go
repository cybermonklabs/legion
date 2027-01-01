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

// marksMove is a request of an old route beside the one of /me/marks that takes its place. wrong is the id of a thing of
// another kind, and each is whether every caller gets a target of its own.
type marksMove struct {
	name, old   string
	gone, wrong string
	each        bool
	target      func() string
	was, is     func(id string) callerSend
}

type marksDifference struct {
	projects, move string
	callers        []string
	was, is        string
}

func marksMoves(t *testing.T, w *callerWorld) []marksMove {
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

	issue := func() string { return w.tour.Issue(t).Key }
	document := func() string { return w.tour.Document(t) }
	thread := func() string { return w.tour.Comment(t, w.tour.Issue(t)) }
	asks := map[string]string{"999999999": uuid.NewString()}
	eventOf := func(ask, kind string) string {
		event := w.strings(t, `select id::text from events where type = $2 and payload->>'id' = $1`, ask, kind)[0]
		asks[event] = ask
		return event
	}
	answered := func() string {
		ask := apitest.CreateAnswerListAsk(t, w.handler, issue(), "Which way does alice go?")
		return apitest.AnswerPartAsk(t, w.handler, ask, "alice", nil, "Left.").ID
	}
	answer := func() string { return eventOf(answered(), "ask.answered") }
	placed := w.tour.Project(t)
	session := func() string {
		name := "ses_marked_" + uuid.NewString()[:8]
		w.placeSession(t, name, placed)
		return name
	}
	comment := testserver.IdOf(t, "the comment", apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue()+"/comments",
		map[string]any{"body": "And then?"}, "alice"))

	return []marksMove{
		{name: "pin an issue", old: "PUT /api/v1/me/issues/{key}/state", gone: placed + "-9999", wrong: document(), target: issue,
			was: put("/api/v1/me/issues/", "/state", map[string]any{"pinned": true}), is: mark("issue", map[string]any{"pinned": true})},
		{name: "pin an agent", old: "PUT /api/v1/me/agents/{session_id}/state", gone: "ses_marked_gone", each: true, target: session,
			was: put("/api/v1/me/agents/", "/state", map[string]any{"pinned": true}), is: mark("agent", map[string]any{"pinned": true})},
		{name: "read a document", old: "PUT /api/v1/me/documents/{id}/read", gone: uuid.NewString(), wrong: comment, target: document,
			was: put("/api/v1/me/documents/", "/read", map[string]any{"version": 1}), is: mark("document", map[string]any{"read_version": 1})},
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
		{name: "ask what was read of a document", old: "GET /api/v1/me/documents/{id}/read", gone: uuid.NewString(), target: document,
			was: func(id string) callerSend {
				return callerSend{method: http.MethodGet, target: "/api/v1/me/documents/" + id + "/read"}
			}, is: get("/api/v2/me/marks?kind=document&ids=")},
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
// and the same events. The differences listed are the ones that are wanted, and each of them occurs. A caller that is answered
// 404 at /me/marks is answered the same, byte for byte, about a thing that does not exist.
func TestEveryCallerIsAnsweredAtTheMarksAsAtTheRouteTheyReplace(t *testing.T) {
	t.Parallel()
	differences := []marksDifference{}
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
			moves, targets := marksMoves(t, w), map[string][2]string{}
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
					was, answer := said(send(move.was(olds), sessionOf(olds))), send(move.is(next), sessionOf(next))
					if answer.Code == http.StatusNotFound {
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
					is := said(answer)
					if was == is {
						return was == "taken"
					}
					at := slices.IndexFunc(differences, func(d marksDifference) bool {
						return d.projects == projects && d.move == move.name && slices.Contains(d.callers, caller.id) && d.was == was && d.is == is
					})
					if at < 0 {
						t.Errorf("%s as %s is answered %s at %s and %s at /me/marks: %s", move.name, caller.id, was, move.old, is, apitest.CutBody(answer.Body.String()))
					}
					wanted[move.name+" "+caller.id] = true
					return false
				}
				for _, caller := range callers {
					if caller.only != nil && !slices.Contains(caller.only, move.old) {
						continue
					}
					target := targets[move.name]
					if move.each {
						target = [2]string{move.target(), move.target()}
					}
					after := w.strings(t, `select coalesce(max(id), 0)::text from events`)[0]
					if !hold(caller, target[0], target[1]) || target[0] == "" || strings.HasPrefix(move.old, http.MethodGet) {
						continue
					}
					if was, is := w.marksLeft(t, target[0], after), w.marksLeft(t, target[1], after); was != is || was == "" {
						t.Errorf("%s as %s left\n%s\nthrough %s, and through /me/marks\n%s", move.name, caller.id, was, move.old, is)
					}
				}
				if move.wrong != "" {
					hold(capturedCaller{id: "cookie-wrong-kind", present: callerCookie("alice")}, move.wrong, move.wrong)
				}
			}
			for _, difference := range differences {
				for _, caller := range difference.callers {
					if difference.projects == projects && !wanted[difference.move+" "+caller] {
						t.Errorf("%s as %s is listed as a wanted difference, and the two answers are the same", difference.move, caller)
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
