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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

var definitionAndRewriteRoutes = []string{"GET /api/v2/definitions/{id}", "PUT /api/v2/asks/{id}/rewrite", "GET /api/v2/asks/{id}/rewrite"}

// The stream of a definition's or a rewrite's draft answers each caller with the status and the code of
// the JSON read, which the table of callers holds. An item that a caller may not see and one that does
// not exist get one answer, to the byte, in JSON and as a stream, and the access log names the route.
func TestADefinitionAndARewriteStreamAndHideAsTheirReadsDo(t *testing.T) {
	t.Parallel()
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			logged, logger := apitest.ServerLog()
			w := callerfixture.NewCallerReads(t, server, apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t), logger)
			mounts := map[string]callerfixture.CallerMount{}
			for _, mount := range callerfixture.CallerMounts(t) {
				mounts[mount.Name()] = mount
			}
			send := func(t *testing.T, kind callerfixture.CapturedCaller, name, id, accept string) *httptest.ResponseRecorder {
				t.Helper()
				mount := mounts[name]
				built := w.ReadsBuild(mount, func(*testing.T) callerfixture.CallerSend {
					return callerfixture.CallerSend{Method: mount.Method, Target: strings.Replace(mount.Pattern, "{id}", id, 1), Header: http.Header{"Accept": {accept}}}
				})(t)
				response := httptest.NewRecorder()
				request := kind.Present(t, w, built.Send, built.Target)
				before := len(apitest.AccessLines(t, logged))
				w.Handler.ServeHTTP(response, request)
				apitest.RequestLineSince(t, logged, before, mount.Method, mount.Pattern)
				return response
			}
			hidden, compared := map[string]int{}, map[string]int{}
			hides := func(t *testing.T, kind callerfixture.CapturedCaller, name, id, accept string) {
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
					t.Errorf("%s as %s accepting %s: a hidden one answers %d %v %s, and one that does not exist %d %v %s", name, kind.Id, accept,
						held.Code, held.Header(), held.Body, none.Code, none.Header(), none.Body)
				}
			}
			ids := map[string]string{"/api/v2/asks/{id}/rewrite": w.Drive.Values["ask"], "/api/v2/definitions/{id}": w.Drive.Values["definition"]}
			table := readCallerAnswers(t).byRow(t)
			for _, kind := range callerfixture.CapturedCallers() {
				if kind.Only != nil {
					continue
				}
				t.Run(kind.Id, func(t *testing.T) {
					for _, route := range definitionAndRewriteRoutes {
						method, pattern, _ := strings.Cut(route, " ")
						id := ids[pattern]
						read, held := table[callerRow{pattern: pattern, method: method, hooks: callerfixture.CallerSetting(server.Hooks), projects: callerServerProjectsSetting(server), caller: kind.Id}]
						if method == http.MethodGet {
							if held {
								compared[route]++
								stream := send(t, kind, route, id, apitest.EventStream)
								streamed := callerfixture.CallerReplyOf(t, route, stream.Code, stream.Header(), strings.NewReader(stream.Body.String()), "")
								if streamed.Status != read.Status || streamed.Code != read.Code {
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
			if !server.Public {
				elsewhere := callerfixture.CapturedCaller{Id: "person-elsewhere", Present: callerfixture.CallerBrokered(func(_ *testing.T, w *callerfixture.CallerWorld, _ callerfixture.CallerTarget) string {
					return w.PersonSessionToken(callerfixture.CallerElsewhere, "alice", []string{callerfixture.CallerOtherProject}, false)
				})}
				const route = "PUT /api/v2/asks/{id}/rewrite"
				refused := send(t, elsewhere, route, w.Drive.Values["ask"], "application/json")
				if reply := callerfixture.CallerReplyOf(t, route, refused.Code, refused.Header(), refused.Body, ""); reply.Status != http.StatusNotFound || reply.Code != "ASK_NOT_FOUND" {
					t.Errorf("a token of another project's Rewrite answers %s, want 404 ASK_NOT_FOUND", reply)
				}
			}
		})
	}
}
