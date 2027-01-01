//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func TestEachCallerListsHandoffsAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for _, server := range []callerServer{{}, {public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := newCallerWrites(t, server, service, iap, callerQuiet)
			issue := w.tour.Issue(t)
			w.tour.Handoff(t, issue)
			project := core.LegionProjectOfForTest(issue.Key)
			w.privatize(t)
			target := callerTarget{project: project, projects: []string{project}, session: w.session}
			listed := map[string]bool{}
			for _, kind := range capturedCallers() {
				if kind.only != nil {
					continue
				}
				read := func(path string) (callerReply, string, []any) {
					answer := httptest.NewRecorder()
					w.handler.ServeHTTP(answer, kind.present(t, w, callerSend{method: http.MethodGet, target: path}, target))
					text := answer.Body.String()
					reply := callerReplyOf(t, "GET "+path, answer.Code, answer.Result().Header, answer.Body, "")
					if answer.Code >= http.StatusBadRequest {
						return reply, text, nil
					}
					var page struct {
						Items []any `json:"items"`
					}
					if err := json.Unmarshal([]byte(text), &page); err != nil {
						t.Fatalf("%s: decode %s: %v", kind.id, text, err)
					}
					return reply, "", page.Items
				}
				oldReply, oldSaid, oldItems := read("/api/v2/issues/" + issue.Key + "/handoffs?include=body")
				reply, said, items := read("/api/v2/handoffs?include=body&issue=" + issue.Key)
				oldSaid = strings.ReplaceAll(oldSaid, "GET /api/v2/issues/{key}/handoffs", "GET /api/v2/handoffs")
				if reply != oldReply || said != oldSaid {
					t.Errorf("%s: /handoffs answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.id, reply, said, oldReply, oldSaid)
				}
				if !reflect.DeepEqual(items, oldItems) {
					t.Errorf("%s: /handoffs lists %v, want what the issue's address lists, %v", kind.id, items, oldItems)
				}
				listed[kind.id] = len(items) == 1
			}
			for caller, want := range map[string]bool{"cookie": true, "daemon": true, "session-own": true, "none": false, "outsider": server.public, "daemon-other": server.public, "restricted": false} {
				if listed[caller] != want {
					t.Errorf("%s reads the handoff: %t, want %t", caller, listed[caller], want)
				}
			}
		})
	}
}
