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

var definitionAndRewriteRoutes = []string{"GET /api/v2/definitions/{id}", "PUT /api/v2/asks/{id}/rewrite", "GET /api/v2/asks/{id}/rewrite"}

// The stream of a definition's or a rewrite's draft answers each caller with the status and the code of
// the JSON read, which the table of callers holds. An item that a caller may not see and one that does
// not exist get one answer, to the byte, in JSON and as a stream, and the access log names the route.
func TestADefinitionAndARewriteStreamAndHideAsTheirReadsDo(t *testing.T) {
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
			hidden, compared := map[string]int{}, map[string]int{}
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
					for _, route := range definitionAndRewriteRoutes {
						method, pattern, _ := strings.Cut(route, " ")
						id := ids[pattern]
						read, held := table[callerRow{pattern: pattern, method: method, hooks: callerSetting(server.hooks), projects: server.projectsSetting(), caller: kind.id}]
						if method == http.MethodGet {
							if held {
								compared[route]++
								stream := send(t, kind, route, id, apitest.EventStream)
								streamed := callerReplyOf(t, route, stream.Code, stream.Header(), strings.NewReader(stream.Body.String()), "")
								if streamed.status != read.Status || streamed.code != read.Code {
									t.Errorf("the stream at %s answers %s %s, and its JSON read %s", route, streamed, stream.Body, read.Reply())
								}
							}
							hides(t, kind, route, id, apitest.EventStream)
							hides(t, kind, route, id, "application/json")
						} else if read.Status == http.StatusNotFound {
							hides(t, kind, route, id, "application/json")
						}
					}
				})
			}
			for _, route := range definitionAndRewriteRoutes {
				if hidden[route] == 0 {
					t.Errorf("%s hid its item from no caller", route)
				}
				if strings.HasPrefix(route, http.MethodGet) && compared[route] == 0 {
					t.Errorf("the table of callers holds no answer of %s to compare its stream with", route)
				}
			}
			if !server.public {
				elsewhere := capturedCaller{id: "person-elsewhere", present: callerBrokered(func(_ *testing.T, w *callerWorld, _ callerTarget) string {
					return w.personSessionToken(callerElsewhere, "alice", []string{callerOtherProject}, false)
				})}
				const route = "PUT /api/v2/asks/{id}/rewrite"
				refused := send(t, elsewhere, route, w.drive.Values["ask"], "application/json")
				if reply := callerReplyOf(t, route, refused.Code, refused.Header(), refused.Body, ""); reply.status != http.StatusForbidden || reply.code != "PROJECT_SCOPE" {
					t.Errorf("a token of another project's Rewrite answers %s, want 403 PROJECT_SCOPE", reply)
				}
			}
		})
	}
}
