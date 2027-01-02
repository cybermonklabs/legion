//go:build testhooks

package routes_test

import (
	"encoding/json"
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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

type marksMove struct {
	name, old                   string
	gone, wrong, holds          string
	agent, alices, swept, named bool
	target                      func() string
	was, is                     func(id string) callerfixture.CallerSend
}

type marksSent struct {
	answer     *httptest.ResponseRecorder
	said, left string
	changed    bool
}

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
	marksRestrictedLogin = "restricted@example.com"
	marksOutsiderLogin   = "outsider@example.com"

	marksNaming    = " of the project that names them"
	marksNoLimited = "R3: a member who sees only the projects that name them marks nothing at /me/marks"
	marksNamesKind = "the code names the kind of the thing that is missing"
	marksNotSilent = "the old route takes it and writes nothing, and a mark is refused where its caller reads no such thread"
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
	{"put a thread away", "taken", "404 THREAD_NOT_FOUND", marksHidden, marksUnseen, marksNotSilent},
	{"put a thread away", "taken", "404 THREAD_NOT_FOUND", marksInEach, marksWrong, marksNotSilent},
	{"agree with an answer", "404 NOT_FOUND", "404 ANSWER_NOT_FOUND", marksHidden, marksUnseen, marksNamesKind},
	{"agree with an answer", "409 ANSWER_NOT_FOUND", "404 ANSWER_NOT_FOUND", marksInEach, marksWrong, "an answer that is not there is 404, as each other thing is"},
	{"pin an issue", "404 NOT_FOUND", "404 ISSUE_NOT_FOUND", []string{"public"}, marksWrong, marksNamesKind},
	{"ask what was read of a document", "404 ARTIFACT_NOT_FOUND", "taken", marksHidden, marksUnseen, "a list leaves out an id that its caller does not read"},
	{"pin an agent", "taken", "403 SESSION_SCOPE", marksInEach, []string{"session-other"}, "R3: an item of the kind agent is refused to an agent's own token for another session, as in /api/v2 today"},
}

func marksCookie() callerfixture.CapturedCaller {
	callers := callerfixture.CapturedCallers()
	return callers[slices.IndexFunc(callers, func(caller callerfixture.CapturedCaller) bool { return caller.Id == "cookie" })]
}

func marksMoves(t *testing.T, w *callerfixture.CallerWorld, placed string) []marksMove {
	t.Helper()
	now := func() string { return testserver.DatabaseNow(t, w.Database.Pool).Format(time.RFC3339Nano) }
	patch := func(body map[string]any) callerfixture.CallerSend {
		return callerfixture.CallerSend{Method: http.MethodPatch, Target: "/api/v2/me/marks", Body: body, Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
	}
	mark := func(kind string, fields map[string]any) func(string) callerfixture.CallerSend {
		return func(id string) callerfixture.CallerSend {
			item := maps.Clone(fields)
			item["kind"], item["id"] = kind, id
			return patch(map[string]any{"items": []map[string]any{item}})
		}
	}
	put := func(before, after string, body map[string]any) func(string) callerfixture.CallerSend {
		return func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodPut, Target: before + id + after, Body: body}
		}
	}
	get := func(target string) func(string) callerfixture.CallerSend {
		return func(id string) callerfixture.CallerSend {
			return callerfixture.CallerSend{Method: http.MethodGet, Target: target + id}
		}
	}
	post := func(path string, body map[string]any) callerfixture.CallerSend {
		return callerfixture.CallerSend{Method: http.MethodPost, Target: path, Body: body, Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}
	}
	set := func(path, through, kinds string) func(string) callerfixture.CallerSend {
		return func(string) callerfixture.CallerSend {
			return post(path, map[string]any{kinds: []string{"agent"}, through: now()})
		}
	}
	filter := func(query, through string, named map[string]any) func(string) callerfixture.CallerSend {
		return func(string) callerfixture.CallerSend {
			body := map[string]any{"set": map[string]any{through: now()}}
			if named != nil {
				body["filter"] = named
			}
			send := patch(body)
			send.Target += query
			return send
		}
	}
	agents := map[string]any{"kind": []string{"agent"}}
	none := func() string { return "" }

	issue := func() string {
		created := apitest.DispatchRequest(t, w.Handler, http.MethodPost, "/api/v2/issues",
			map[string]any{"project": placed, "title": "A marked issue", "spec": "# Spec\n\nA passage.", "force": true}, "alice")
		apitest.RequireTaken(t, "create an issue of "+placed, created, http.StatusCreated)
		made := apitest.DecodeBody[apitest.TourIssue](t, created)
		testserver.AwaitSettled(t, w.Database, made.Document)
		return made.Key
	}
	document := func() string {
		id := testserver.CreateProjectDocument(t, w.Handler, placed, "notes-"+uuid.NewString()[:8]+".md", "# Notes\n\nA passage.").ID
		testserver.AwaitSettled(t, w.Database, id)
		return id
	}
	home := issue()
	thread := func() string {
		id := w.Tour.Comment(t, apitest.TourIssue{Key: home})
		apitest.SeedExec(t, w.Database, "reply as bob", `insert into comments (issue_key, author, body, reply_to) values ($1, '{"kind":"user","id":"bob"}', 'Seen.', $2)`, home, id)
		return id
	}
	version := func(id string) json.RawMessage {
		return json.RawMessage(w.Strings(t, `select coalesce(max(version), 1)::text from user_threads where login = 'alice' and thread_id::text = $1`, id)[0])
	}
	asks := map[string]string{"999999999": uuid.NewString()}
	eventOf := func(ask, kind string) string {
		event := w.Strings(t, `select id::text from events where type = $2 and payload->>'id' = $1`, ask, kind)[0]
		asks[event] = ask
		return event
	}
	read := func() string {
		id := document()
		for _, login := range []string{"alice", marksRestrictedLogin, marksOutsiderLogin} {
			storeMarks(t, w, login, marksOnProject{document: id})
		}
		return id
	}
	answered := func() string {
		return answeredByAlice(t, w, home, "Which way does alice go?")
	}
	answer := func() string { return eventOf(answered(), "ask.answered") }
	session := func() string {
		name := "ses_marked_" + uuid.NewString()[:8]
		w.PlaceSession(t, name, placed)
		return name
	}
	conversation := func() string {
		name := session()
		root := w.Strings(t, `insert into comments (author, body, direct_session_id) values ('{"kind":"user","id":"alice"}', 'Which way?', $1) returning id::text`, name)[0]
		apitest.SeedExec(t, w.Database, "reply as the agent", `insert into comments (author, body, direct_session_id, reply_to, answers)
			values (jsonb_build_object('kind', 'session', 'id', $1::text), 'Left.', $1, $2::uuid, $2::uuid)`, name, root)
		apitest.SeedExec(t, w.Database, "the conversation's nodes", `insert into graph_nodes (kind, id, supertag, visibility, state, made_at, made_by, source_event, parties)
			select 'comment', id::text, 'comment', 'project', 'live', created_at, author, 0, array['person:alice', 'session:' || $1::text] from comments where direct_session_id = $1::text`, name)
		return name
	}

	return []marksMove{
		{name: "pin an issue", old: "PUT /api/v1/me/issues/{key}/state", gone: placed + "-9999", wrong: document(), target: issue,
			was: put("/api/v1/me/issues/", "/state", map[string]any{"pinned": true}), is: mark("issue", map[string]any{"pinned": true})},
		{name: "pin an agent", old: "PUT /api/v1/me/agents/{session_id}/state", gone: "ses_marked_gone", agent: true, target: session,
			was: put("/api/v1/me/agents/", "/state", map[string]any{"pinned": true}), is: mark("agent", map[string]any{"pinned": true})},
		{name: "read a document", old: "PUT /api/v1/me/documents/{id}/read", gone: uuid.NewString(), wrong: thread(), target: document,
			was: put("/api/v1/me/documents/", "/read", map[string]any{"version": 1}), is: mark("artifact", map[string]any{"read_version": 1})},
		{name: "read a thread", old: "PUT /api/v1/me/threads/{id}/read", gone: uuid.NewString(), wrong: document(), alices: true, target: thread,
			was: func(id string) callerfixture.CallerSend {
				return put("/api/v1/me/threads/", "/read", map[string]any{"read_through": now()})(id)
			}, is: func(id string) callerfixture.CallerSend {
				return mark("thread", map[string]any{"read_through": now()})(id)
			}},
		{name: "put a thread away", old: "POST /api/v1/me/inbox/dismiss", gone: uuid.NewString(), wrong: document(), alices: true, target: thread,
			was: func(id string) callerfixture.CallerSend {
				return post("/api/v1/me/inbox/dismiss", map[string]any{"threads": []string{"reply:" + id},
					"seen_replies": map[string]any{"reply:" + id: map[string]any{"version": version(id)}}})
			}, is: func(id string) callerfixture.CallerSend {
				return mark("thread", map[string]any{"dismissed": true, "version": version(id)})(id)
			}},
		{name: "agree with an answer", old: "PUT /api/v1/asks/{id}/agreement", gone: "999999999", wrong: eventOf(answered(), "ask.opened"), target: answer,
			was: func(event string) callerfixture.CallerSend {
				return callerfixture.CallerSend{Method: http.MethodPut, Target: "/api/v1/asks/" + asks[event] + "/agreement",
					Raw: []byte(`{"answer_event_id":` + event + `,"agreed":true}`), ContentType: "application/json"}
			}, is: mark("answer", map[string]any{"agreed": true})},
		{name: "mark every agent thread read", old: "POST /api/v1/me/inbox/read", gone: "ses_marked_gone", alices: true, swept: true, target: conversation,
			was: set("/api/v1/me/inbox/read", "read_through", "kind"), is: filter("", "read_through", agents)},
		{name: "mark one type read", old: "POST /api/v1/me/inbox/read-by-type", gone: "ses_marked_gone", alices: true, swept: true, target: conversation,
			was: set("/api/v1/me/inbox/read-by-type", "read_through", "type"), is: filter("?type=agent", "read_through", nil)},
		{name: "put every agent thread away", old: "POST /api/v1/me/inbox/dismiss", gone: "ses_marked_gone", alices: true, swept: true, target: conversation,
			was: set("/api/v1/me/inbox/dismiss", "dismiss_through", "kind"), is: filter("", "dismissed_through", agents)},
		{name: "put one type away", old: "POST /api/v1/me/inbox/dismiss-by-type", gone: "ses_marked_gone", alices: true, swept: true, target: conversation,
			was: set("/api/v1/me/inbox/dismiss-by-type", "dismiss_through", "type"), is: filter("?type=agent", "dismissed_through", nil)},
		{name: "list the issue marks", old: "GET /api/v1/me/state", target: none, was: get("/api/v1/me/state"), is: get("/api/v2/me/marks?kind=issue")},
		{name: "list the agent marks", old: "GET /api/v1/me/agents/state", target: none, was: get("/api/v1/me/agents/state"), is: get("/api/v2/me/marks?kind=agent")},
		{name: "list the agreements", old: "GET /api/v1/me/agreements", target: none, was: get("/api/v1/me/agreements"), is: get("/api/v2/me/marks?kind=answer")},
		{name: "ask what was read of a document", old: "GET /api/v1/me/documents/{id}/read", gone: uuid.NewString(), holds: `"version":1`, target: read,
			was: func(id string) callerfixture.CallerSend {
				return callerfixture.CallerSend{Method: http.MethodGet, Target: "/api/v1/me/documents/" + id + "/read"}
			}, is: get("/api/v2/me/marks?kind=artifact&ids=")},
	}
}

var (
	marksVolatile = regexp.MustCompile(`"\d{4}-\d\d-\d\dT[^"]*"|"(seq|ask_id|answer_event_id|last_reply_id|comment_id|reply_id|token_id)": ("[^"]*"|\d+)`)
	marksTables   = []string{"user_threads", "user_agent_comment_thread_dismissed", "user_document_reads", "user_issue_state", "user_agent_state",
		"user_agent_read", "user_agent_reply_read", "user_agent_pin", "agreements"}
)

func marksStored(t *testing.T, w *callerfixture.CallerWorld, id string) []string {
	t.Helper()
	tables := make([]string, 0, len(marksTables))
	for _, table := range marksTables {
		tables = append(tables, `select '`+table+`' as place, m.login, (to_jsonb(m) - 'id')::text as held from `+table+` m
			where exists (select from jsonb_each_text(to_jsonb(m)) field where field.value in (select id from named))`)
	}
	return w.Strings(t, `with named as (select $1::text as id union select id::text from comments where direct_session_id = $1::text)
		select place || ' ' || held from (`+strings.Join(tables, " union all ")+`) marks order by place, login, held`, id)
}

func marksWrittenBy(t *testing.T, w *callerfixture.CallerWorld, id string, send func() *httptest.ResponseRecorder) marksSent {
	t.Helper()
	after, before := w.Strings(t, `select coalesce(max(id), 0)::text from events`)[0], marksStored(t, w, id)
	sent := marksSent{answer: send(), said: "taken"}
	if sent.answer.Code >= http.StatusBadRequest {
		sent.said = fmt.Sprint(sent.answer.Code, " ", apitest.GateRefusalOf(sent.answer).Code)
	}
	stored := marksStored(t, w, id)
	sent.changed = !slices.Equal(stored, before)
	left := append(stored, w.Strings(t, `select jsonb_build_array(type, actor, payload, notify, issue_key)::text from events
		where id > $2::bigint and (issue_key = $1 or payload::text like '%"' || $1 || '"%') order by id`, id, after)...)
	sent.left = strings.ReplaceAll(marksVolatile.ReplaceAllString(strings.Join(left, "\n"), "$1"), `"`+id+`"`, `"the target"`)
	return sent
}

// TestEveryCallerIsAnsweredAtTheMarksAsAtTheRouteTheyReplace sends each of callerfixture.CapturedCallers to each old route of a
// person's marks, and the request that takes its place to /me/marks, in a world whose projects are private and in one whose
// projects are public. Both are taken, or both are refused with one status and one code, and what both wrote is the same row
// and the same events. marksDifferences are the ones that are wanted, and each of them occurs. A caller that is answered 404 at
// /me/marks, or a list where the old route refused them, is answered the same, byte for byte, about a thing that does not
// exist, and such a list is empty. The member whom only one project names marks the things of that project at the old routes,
// and /me/marks refuses them and stores nothing. Each write that is taken changes what is stored of its target, which is new
// for it. A write that is refused changes nothing, and neither does one on a thread of alice by a caller who acts for somebody
// else, or who does not read the thread.
func TestEveryCallerIsAnsweredAtTheMarksAsAtTheRouteTheyReplace(t *testing.T) {
	t.Parallel()
	headed := func(name, header, value string) callerfixture.CapturedCaller {
		return callerfixture.CapturedCaller{Id: name, Present: func(t *testing.T, w *callerfixture.CallerWorld, send callerfixture.CallerSend, target callerfixture.CallerTarget) *http.Request {
			request := marksCookie().Present(t, w, send, target)
			request.Header.Set(header, value)
			return request
		}}
	}
	callers := append(slices.Clone(callerfixture.CapturedCallers()), headed("cookie-if-match", "If-Match", `"another"`), headed("cookie-run", contracts.GoingRunHeader, uuid.NewString()))
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for projects, server := range map[string]callerfixture.CallerServer{"private": {}, "public": {Public: true}} {
		t.Run(projects, func(t *testing.T) {
			t.Parallel()
			logged, logs := apitest.ServerLog()
			w := callerfixture.NewCallerWrites(t, server, service, iap, logs)
			moves := marksMoves(t, w, w.Tour.Project(t))
			for _, move := range marksMoves(t, w, callerfixture.CallerOtherProject) {
				if slices.Contains([]string{"pin an issue", "read a document", "agree with an answer", "ask what was read of a document"}, move.name) {
					move.name, move.wrong, move.named = move.name+marksNaming, "", true
					moves = append(moves, move)
				}
			}
			w.Privatize(t)
			made := w.Strings(t, `select key from projects where key <> $1 order by key`, callerfixture.CallerOtherProject)
			wanted, sent := map[string]bool{}, map[string]int{}
			for _, move := range moves {
				hold := func(caller callerfixture.CapturedCaller, olds, next string) (took bool) {
					t.Helper()
					send := func(send callerfixture.CallerSend, session string) *httptest.ResponseRecorder {
						response := httptest.NewRecorder()
						request := caller.Present(t, w, send, callerfixture.CallerTarget{Project: made[0], Projects: made, Session: session, Person: true})
						sent[request.Method+" "+request.URL.Path]++
						w.Handler.ServeHTTP(response, request)
						return response
					}
					write := func(build func(string) callerfixture.CallerSend, id string) marksSent {
						return marksWrittenBy(t, w, id, func() *httptest.ResponseRecorder {
							if move.agent {
								return send(build(id), id)
							}
							return send(build(id), "")
						})
					}
					old := write(move.was, olds)
					if move.swept && old.said == "taken" {
						next = move.target()
					}
					marked := write(move.is, next)
					was, is, answer := old.said, marked.said, marked.answer
					if was == "taken" && !strings.Contains(old.answer.Body.String(), move.holds) {
						t.Errorf("%s as %s is answered %s at %s, want %s in it", move.name, caller.Id, old.answer.Body, move.old, move.holds)
					}
					writes := !strings.HasPrefix(move.old, http.MethodGet) && !slices.Contains(marksWrong, caller.Id) &&
						!(move.alices && (slices.Contains([]string{"outsider", "restricted"}, caller.Id) || projects == "private" && slices.Contains(marksUnseen, caller.Id)))
					for address, sent := range map[string]marksSent{move.old: old, "/me/marks": marked} {
						if want := writes && sent.said == "taken"; sent.changed != want {
							t.Errorf("%s as %s is answered %s at %s, and what is stored of its target changed: %t, want %t; it is\n%s", move.name, caller.Id, sent.said, address, sent.changed, want, sent.left)
						}
					}
					if was == "taken" && is == "taken" && old.left != marked.left {
						t.Errorf("%s as %s left\n%s\nthrough %s, and through /me/marks\n%s", move.name, caller.Id, old.left, move.old, marked.left)
					}
					listed := is == "taken" && was != "taken"
					if listed && !strings.HasPrefix(answer.Body.String(), `{"items":[],"total":0,`) {
						t.Errorf("%s as %s is refused with %s at %s and gets %s at /me/marks, want an empty list", move.name, caller.Id, was, move.old, answer.Body)
					}
					if listed || answer.Code == http.StatusNotFound {
						missing := send(move.is(move.gone), "")
						for _, response := range []*httptest.ResponseRecorder{answer, missing} {
							response.Header().Del("Date")
							response.Header().Del(contracts.IdempotencyKeyHeader)
						}
						if got, want := strings.ReplaceAll(answer.Body.String(), next, "the id"), strings.ReplaceAll(missing.Body.String(), move.gone, "the id"); got != want ||
							!maps.EqualFunc(answer.Header(), missing.Header(), slices.Equal) {
							t.Errorf("%s as %s is answered %v %s, and of a thing that does not exist %v %s, want the same", move.name, caller.Id, answer.Header(), got, missing.Header(), want)
						}
					}
					took = was == "taken" || is == "taken"
					if was == is {
						return took
					}
					at := slices.IndexFunc(marksDifferences, func(d marksDifference) bool {
						return slices.Contains(d.projects, projects) && d.move == move.name && slices.Contains(d.callers, caller.Id) && d.was == was && d.is == is
					})
					if at >= 0 {
						t.Logf("%s as %s is answered %s at %s and %s at /me/marks: %s", move.name, caller.Id, was, move.old, is, marksDifferences[at].reason)
					} else {
						t.Errorf("%s as %s is answered %s at %s and %s at /me/marks: %s", move.name, caller.Id, was, move.old, is, apitest.CutBody(answer.Body.String()))
					}
					wanted[move.name+" "+caller.Id] = true
					return took
				}
				var target [2]string
				spent := true
				for _, caller := range callers {
					if caller.Only != nil && !slices.Contains(caller.Only, move.old) || move.named && caller.Id != "restricted" {
						continue
					}
					if spent {
						target = [2]string{move.target(), move.target()}
					}
					spent = hold(caller, target[0], target[1]) && !strings.HasPrefix(move.old, http.MethodGet)
				}
				if move.wrong != "" {
					hold(callerfixture.CapturedCaller{Id: "cookie-wrong-kind", Present: marksCookie().Present}, move.wrong, move.wrong)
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
