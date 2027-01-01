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
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

func TestEachCallerListsHandoffsAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerWrites(t, server, service, iap, callerfixture.CallerQuiet)
			issue := w.Tour.Issue(t)
			w.Tour.Handoff(t, issue)
			project := core.LegionProjectOfForTest(issue.Key)
			w.Privatize(t)
			target := callerfixture.CallerTarget{Project: project, Projects: []string{project}, Session: w.Session}
			listed := map[string]bool{}
			for _, kind := range callerfixture.CapturedCallers() {
				if kind.Only != nil {
					continue
				}
				read := func(path string) (callerfixture.CallerReply, string, []any) {
					answer := httptest.NewRecorder()
					w.Handler.ServeHTTP(answer, kind.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: path}, target))
					text := answer.Body.String()
					reply := callerfixture.CallerReplyOf(t, "GET "+path, answer.Code, answer.Result().Header, answer.Body, "")
					if answer.Code >= http.StatusBadRequest {
						return reply, text, nil
					}
					var page struct {
						Items []any `json:"items"`
					}
					if err := json.Unmarshal([]byte(text), &page); err != nil {
						t.Fatalf("%s: decode %s: %v", kind.Id, text, err)
					}
					return reply, "", page.Items
				}
				oldReply, oldSaid, oldItems := read("/api/v2/issues/" + issue.Key + "/handoffs?include=body")
				reply, said, items := read("/api/v2/handoffs?include=body&issue=" + issue.Key)
				oldSaid = strings.ReplaceAll(oldSaid, "GET /api/v2/issues/{key}/handoffs", "GET /api/v2/handoffs")
				if reply != oldReply || said != oldSaid {
					t.Errorf("%s: /handoffs answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.Id, reply, said, oldReply, oldSaid)
				}
				if !reflect.DeepEqual(items, oldItems) {
					t.Errorf("%s: /handoffs lists %v, want what the issue's address lists, %v", kind.Id, items, oldItems)
				}
				listed[kind.Id] = len(items) == 1
			}
			for caller, want := range map[string]bool{"cookie": true, "daemon": true, "session-own": true, "none": false, "outsider": server.Public, "daemon-other": server.Public, "restricted": false} {
				if listed[caller] != want {
					t.Errorf("%s reads the handoff: %t, want %t", caller, listed[caller], want)
				}
			}
		})
	}
}
