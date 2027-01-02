//go:build testhooks

package routes_test

import (
	"encoding/json"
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

func TestEachCallerRecordsAResultAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerWrites(t, server, service, iap, callerfixture.CallerQuiet)
			made := w.Tour.Issue(t)
			w.Tour.Result(t, made)
			issue := made.Key
			check := w.Strings(t, `select check_id from check_results where issue_key = $1`, issue)[0]
			project := core.LegionProjectOfForTest(issue)
			w.Privatize(t)
			target := callerfixture.CallerTarget{Project: project, Projects: []string{project}, Session: w.Session}
			recorded := map[string]bool{}
			for _, sent := range []struct {
				name string
				body map[string]any
			}{
				{"naming no writer", nil},
				{"naming a session as its writer", map[string]any{"actor": map[string]any{"kind": "session", "id": w.Session}}},
			} {
				for _, kind := range callerfixture.CapturedCallers() {
					if kind.Only != nil {
						continue
					}
					write := func(inBody bool) (callerfixture.CallerReply, string, string) {
						body := apitest.ResultBody(check, "pass", apitest.HeadCommit, sent.body)
						pattern, path := "/api/v2/issues/{key}/results", "/api/v2/issues/"+issue+"/results"
						if inBody {
							body = maps.Clone(body)
							pattern, path, body["issue"] = "/api/v2/results", "/api/v2/results", issue
						}
						request := kind.Present(t, w, callerfixture.CallerSend{Method: http.MethodPost, Target: path, Body: body,
							Header: http.Header{contracts.IdempotencyKeyHeader: {uuid.NewString()}}}, target)
						answer := httptest.NewRecorder()
						w.Handler.ServeHTTP(answer, request)
						key, said, stored := request.Header.Get(contracts.IdempotencyKeyHeader), "", ""
						if answer.Code >= http.StatusBadRequest {
							said = strings.ReplaceAll(answer.Body.String(), key, "the key")
						} else {
							var written apitest.RecordedResult
							if err := json.Unmarshal(answer.Body.Bytes(), &written); err != nil {
								t.Fatalf("%s, %s: read %s: %v", kind.Id, sent.name, answer.Body, err)
							}
							stored = strings.Join(w.Strings(t, `
								select concat_ws(' ', check_id, commit_sha, verdict, negative_control, role, actor::text)
								from check_results where id = $1 and issue_key = $2`, written.Result.ID, issue), "\n")
						}
						return callerfixture.CallerReplyOf(t, http.MethodPost+" "+pattern, answer.Code, answer.Result().Header, answer.Body, key), said, stored
					}
					write(false)
					oldReply, oldSaid, oldRow := write(false)
					oldSaid = strings.ReplaceAll(oldSaid, "POST /api/v2/issues/{key}/results", "POST /api/v2/results")
					reply, said, row := write(true)
					if reply != oldReply || said != oldSaid {
						t.Errorf("%s, %s: /results answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.Id, sent.name, reply, said, oldReply, oldSaid)
					}
					if row != oldRow {
						t.Errorf("%s, %s: /results stores %q, want what the issue's address stores, %q", kind.Id, sent.name, row, oldRow)
					}
					if (oldRow != "") != (oldReply.Status == http.StatusCreated) {
						t.Errorf("%s, %s: the issue's address answers %s and stores %q", kind.Id, sent.name, oldReply, oldRow)
					}
					recorded[kind.Id+", "+sent.name] = oldRow != ""
				}
			}
			for call, want := range map[string]bool{
				"daemon, naming no writer":                     true,
				"session-own, naming no writer":                true,
				"cookie, naming no writer":                     true,
				"shared, naming a session as its writer":       server.Public,
				"none, naming a session as its writer":         false,
				"approve-only, naming a session as its writer": false,
			} {
				if stored, asked := recorded[call]; !asked || stored != want {
					t.Errorf("%s: asked %t, a result was stored: %t, want %t", call, asked, stored, want)
				}
			}
		})
	}
}
