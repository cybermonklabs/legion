//go:build testhooks

package routes_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

func TestEachCallerWritesAHandoffAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerWrites(t, server, service, iap, callerfixture.CallerQuiet)
			issue := w.Tour.Issue(t).Key
			project := core.LegionProjectOfForTest(issue)
			w.Privatize(t)
			target := callerfixture.CallerTarget{Project: project, Projects: []string{project}, Session: w.Session}
			written := map[string]bool{}
			for _, sent := range []struct {
				name string
				body map[string]any
			}{
				{"naming no writer", map[string]any{}},
				{"naming a session as its writer", map[string]any{"actor": map[string]any{"kind": "session", "id": w.Session}}},
				{"naming the session of a step", map[string]any{"step_session": "ses_caller_step0001"}},
			} {
				for _, kind := range callerfixture.CapturedCallers() {
					if kind.Only != nil {
						continue
					}
					write := func(inBody bool) (callerfixture.CallerReply, string, string) {
						body := maps.Clone(sent.body)
						body["phase"], body["body"] = "plan", `{"plan":"a caller's"}`
						pattern, path := "/api/v2/issues/{key}/handoffs", "/api/v2/issues/"+issue+"/handoffs"
						if inBody {
							pattern, path, body["issue"] = "/api/v2/handoffs", "/api/v2/handoffs", issue
						}
						request := kind.Present(t, w, callerfixture.CallerSend{Method: http.MethodPost, Target: path, Body: body,
							Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}, target)
						answer := httptest.NewRecorder()
						w.Handler.ServeHTTP(answer, request)
						said := ""
						if answer.Code >= http.StatusBadRequest {
							said = strings.ReplaceAll(answer.Body.String(), request.Header.Get(contracts.IdempotencyKeyHeader), "the key")
						}
						return callerfixture.CallerReplyOf(t, http.MethodPost+" "+pattern, answer.Code, answer.Result().Header, answer.Body, request.Header.Get(contracts.IdempotencyKeyHeader)),
							said, strings.Join(w.Strings(t, `
								delete from handoffs where issue_key = $1
								returning concat_ws(' ', phase, version, body, author::text, step_session)`, issue), "\n")
					}
					write(false)
					oldReply, oldSaid, oldRow := write(false)
					oldSaid = strings.ReplaceAll(oldSaid, "POST /api/v2/issues/{key}/handoffs", "POST /api/v2/handoffs")
					reply, said, row := write(true)
					if reply != oldReply || said != oldSaid {
						t.Errorf("%s, %s: /handoffs answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.Id, sent.name, reply, said, oldReply, oldSaid)
					}
					if row != oldRow {
						t.Errorf("%s, %s: /handoffs stores %q, want what the issue's address stores, %q", kind.Id, sent.name, row, oldRow)
					}
					if (oldRow != "") != (oldReply.Status == http.StatusCreated) {
						t.Errorf("%s, %s: the issue's address answers %s and stores %q", kind.Id, sent.name, oldReply, oldRow)
					}
					written[kind.Id+", "+sent.name] = oldRow != ""
				}
			}
			for call, want := range map[string]bool{
				"daemon, naming no writer":                     true,
				"daemon, naming the session of a step":         true,
				"session-own, naming no writer":                true,
				"shared, naming a session as its writer":       server.Public,
				"session-own, naming the session of a step":    false,
				"daemon-other, naming the session of a step":   false,
				"cookie, naming no writer":                     false,
				"none, naming a session as its writer":         false,
				"approve-only, naming a session as its writer": false,
			} {
				if stored, asked := written[call]; !asked || stored != want {
					t.Errorf("%s: asked %t, a handoff was stored: %t, want %t", call, asked, stored, want)
				}
			}
		})
	}
}
