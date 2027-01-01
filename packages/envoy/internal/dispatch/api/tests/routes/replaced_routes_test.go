//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type replacedRoute struct {
	replaced, final string
	renamed         map[string]string
	why             string
}

var replacedRoutes = []replacedRoute{
	{replaced: "GET /api/v2/me/definitions", final: "GET /api/v2/definitions"},
	{replaced: "GET /api/v2/agents/{session_id}/stream/history", final: "GET /api/v2/agents/{session_id}/transcript"},
	{replaced: "GET /api/v2/definitions/{id}/stream", final: "GET /api/v2/definitions/{id}"},
	replacedRewrite("POST /api/v2/asks/{id}/rewrites", "PUT /api/v2/asks/{id}/rewrite"),
	replacedRewrite("POST /api/v2/asks/{id}/instructed-rewrites", "PUT /api/v2/asks/{id}/rewrite"),
	replacedRewrite("GET /api/v2/asks/{id}/rewrites/stream", "GET /api/v2/asks/{id}/rewrite"),
}

func replacedRewrite(replaced, final string) replacedRoute {
	return replacedRoute{replaced: replaced, final: final, renamed: map[string]string{"NOT_FOUND": "ASK_NOT_FOUND"},
		why: "the rewrite is a part of the ask, and GET /asks/{id} names an ask that is not there ASK_NOT_FOUND"}
}

func (route replacedRoute) wants(code string) string {
	if renamed, ok := route.renamed[code]; ok {
		return renamed
	}
	return code
}

// The table of callers holds one answer, a status and a code, for a caller at a replaced route and
// at the route that takes its place, in private projects and in public ones. A code of renamed
// differs, for the reason in why.
func TestEachCallerIsAnsweredAtTheFinalRouteAsAtTheReplacedOne(t *testing.T) {
	t.Parallel()
	rows := readCallerAnswers(t).byRow(t)
	for _, route := range replacedRoutes {
		compared := map[string]int{}
		for row, replaced := range rows {
			if row.method+" "+row.pattern != route.replaced {
				continue
			}
			at := row
			at.method, at.pattern, _ = strings.Cut(route.final, " ")
			final, held := rows[at]
			if want := route.wants(replaced.Code); !held || final.Status != replaced.Status || final.Code != want {
				t.Errorf("%s answers %s, and %s answered %s: want %d %s", final.where(), final.Reply(), route.replaced, replaced.Reply(), replaced.Status, want)
			}
			compared[row.projects]++
		}
		if len(compared) != 2 {
			t.Errorf("%s answered callers in the projects %v, want private and public ones", route.replaced, compared)
		}
	}
}

// A stream at its final address answers each caller as the address it replaces did. An item that
// a caller may not see and one that does not exist get one answer, to the byte, in JSON and as a
// stream, and the access log names the final route.
func TestAFinalRouteStreamsAndHidesAsTheReplacedOne(t *testing.T) {
	t.Parallel()
	for _, server := range []callerServer{{}, {public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			w := newCallerReads(t, server, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), logger)
			mounts := map[string]callerMount{}
			for _, mount := range callerMounts(t) {
				mounts[mount.Name()] = mount
			}
			send := func(t *testing.T, kind capturedCaller, name, id, accept string) *httptest.ResponseRecorder {
				t.Helper()
				mount := mounts[name]
				built := w.readsBuild(mount, func(*testing.T) callerSend {
					return callerSend{method: mount.method, target: strings.Replace(mount.pattern, "{id}", id, 1), header: http.Header{"Accept": {accept}}}
				})(t)
				response := httptest.NewRecorder()
				request := kind.present(t, w, built.send, built.target)
				before := len(apitest.AccessLines(t, logged))
				w.handler.ServeHTTP(response, request)
				apitest.RequestLineSince(t, logged, before, mount.method, mount.pattern)
				return response
			}
			hidden := map[string]int{}
			hides := func(t *testing.T, kind capturedCaller, name, id, accept string) {
				t.Helper()
				held := send(t, kind, name, id, accept)
				if held.Code != http.StatusNotFound {
					return
				}
				hidden[name]++
				missing := uuid.NewString()
				none := send(t, kind, name, missing, accept)
				if body := strings.ReplaceAll(held.Body.String(), id, missing); none.Code != held.Code || body != none.Body.String() ||
					!maps.EqualFunc(held.Header(), none.Header(), slices.Equal) {
					t.Errorf("%s as %s accepting %s: a hidden one answers %d %v %s, and one that does not exist %d %v %s", name, kind.id, accept,
						held.Code, held.Header(), held.Body, none.Code, none.Header(), none.Body)
				}
			}
			ids := map[string]string{"/api/v2/asks/{id}/rewrite": w.drive.Values["ask"], "/api/v2/definitions/{id}": w.drive.Values["definition"]}
			table := readCallerAnswers(t).byRow(t)
			for _, kind := range capturedCallers() {
				if kind.only != nil {
					continue
				}
				t.Run(kind.id, func(t *testing.T) {
					for _, route := range replacedRoutes {
						method, pattern, _ := strings.Cut(route.final, " ")
						id, one := ids[pattern]
						if !one {
							continue
						}
						if method == http.MethodGet {
							before, now := send(t, kind, route.replaced, id, apitest.EventStream), send(t, kind, route.final, id, apitest.EventStream)
							body := before.Body.String()
							was, is := callerReplyOf(t, route.replaced, before.Code, before.Header(), before.Body, ""), callerReplyOf(t, route.final, now.Code, now.Header(), strings.NewReader(now.Body.String()), "")
							if was.code = route.wants(was.code); was != is || is.status == http.StatusOK && body != now.Body.String() {
								t.Errorf("the stream at %s answers %s %s, and %s answers %s %s", route.final, is, now.Body, route.replaced, was, body)
							}
							hides(t, kind, route.final, id, apitest.EventStream)
							hides(t, kind, route.final, id, "application/json")
						} else if table[callerRow{pattern: pattern, method: method, hooks: callerSetting(server.hooks), projects: server.projectsSetting(), caller: kind.id}].Status == http.StatusNotFound {
							hides(t, kind, route.final, id, "application/json")
						}
					}
				})
			}
			for _, route := range replacedRoutes {
				if _, pattern, _ := strings.Cut(route.final, " "); ids[pattern] != "" && hidden[route.final] == 0 {
					t.Errorf("%s hid its item from no caller", route.final)
				}
			}
			if !server.public {
				elsewhere := capturedCaller{id: "person-elsewhere", present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
					return w.personSessionToken(callerElsewhere, "alice", []string{callerOtherProject}, false)
				})}
				id := w.drive.Values["ask"]
				route := replacedRewrite("POST /api/v2/asks/{id}/rewrites", "PUT /api/v2/asks/{id}/rewrite")
				before, now := send(t, elsewhere, route.replaced, id, "application/json"), send(t, elsewhere, route.final, id, "application/json")
				was := callerReplyOf(t, route.replaced, before.Code, before.Header(), before.Body, "")
				is := callerReplyOf(t, route.final, now.Code, now.Header(), now.Body, "")
				if was.code = route.wants(was.code); is.status < http.StatusBadRequest || is != was {
					t.Errorf("a token of another project's Rewrite: PUT answers %s, and POST answered %s: want one refusal", is, was)
				}
			}
		})
	}
}
