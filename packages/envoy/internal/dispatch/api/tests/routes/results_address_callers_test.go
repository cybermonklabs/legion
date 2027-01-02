//go:build testhooks

package routes_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/apptest/callerfixture"
)

func TestEachCallerReadsTheResultsOfAnIssueAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), callerfixture.NewCallerIAP(t)
	for _, server := range []callerfixture.CallerServer{{}, {Public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := callerfixture.NewCallerReads(t, server, service, iap, callerfixture.CallerQuiet)
			issue, missing := w.Drive.Values["issue"], apitest.DriveProject+"-99999"
			target := callerfixture.CallerTarget{Project: apitest.DriveProject, Projects: w.Strings(t, `select key from projects where key <> $1 order by key`, callerfixture.CallerOtherProject), Session: apitest.DriveSession}
			result := w.Strings(t, `select id::text from check_results where check_issue_key = $1 order by id limit 1`, issue)[0]
			reads := map[string]bool{}
			for _, kind := range callerfixture.CapturedCallers() {
				if kind.Only != nil {
					continue
				}
				send := func(address string) (callerfixture.CallerReply, *httptest.ResponseRecorder) {
					answer := httptest.NewRecorder()
					w.Handler.ServeHTTP(answer, kind.Present(t, w, callerfixture.CallerSend{Method: http.MethodGet, Target: address}, target))
					return callerfixture.CallerReplyOf(t, kind.Id+" at "+address, answer.Code, answer.Result().Header, strings.NewReader(answer.Body.String()), ""), answer
				}
				atACut := kind.Id == "read-only-cut"
				for _, key := range []string{issue, missing} {
					oldAddress := "/api/v2/issues/" + key + "/checks"
					if atACut {
						// That address holds no past answer, and its /api/v1 twin does.
						oldAddress = "/api/v1/issues/" + key + "/results"
					}
					oldReply, old := send(oldAddress)
					if atACut {
						// The older version names the codes of its refusals otherwise.
						oldReply = callerfixture.CallerReply{Status: oldReply.Status}
					}
					addresses := []string{"/api/v2/results?issue=" + key, "/api/v2/results?include=standing&issue=" + key}
					if atACut {
						if reply, answer := send(addresses[1]); key == issue && (reply.Status != http.StatusBadRequest || reply.Code != contracts.DispatchAsOfNotServed) {
							t.Errorf("%s: GET %s answers %s\n\t%s\nwant 400 %s", kind.Id, addresses[1], reply, answer.Body, contracts.DispatchAsOfNotServed)
						}
						addresses = addresses[:1]
					}
					for _, address := range addresses {
						reply, answer := send(address)
						if atACut {
							reply = callerfixture.CallerReply{Status: reply.Status}
						}
						if reply != oldReply {
							t.Errorf("%s: GET %s answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.Id, address, reply, answer.Body, oldReply, old.Body)
							continue
						}
						if reply.Status != http.StatusOK {
							if says := "no issue " + key; reply.Status == http.StatusNotFound {
								if apitest.DecodeBody[struct{ Error string }](t, answer).Error != says {
									t.Errorf("%s: GET %s is refused with %s\nwant %q, for an issue that they do not see too", kind.Id, address, answer.Body, says)
								}
							} else if !atACut && answer.Body.String() != old.Body.String() {
								t.Errorf("%s: GET %s is refused with %s\nwant the words of the issue's address, %s", kind.Id, address, answer.Body, old.Body)
							}
							continue
						}
						if listed, held := resultsOfTheList(t, answer), resultsOfTheChecks(t, old); len(held) == 0 || !slices.Equal(listed, held) {
							t.Errorf("%s: GET %s lists the results %v, want those of the issue's address, %v", kind.Id, address, listed, held)
						}
					}
					if one, answer := send("/api/v2/results/" + result); key == issue && one.Status != oldReply.Status {
						t.Errorf("%s: GET /api/v2/results/%s answers %s\n\t%s\nwant the status of the issue's address, %d", kind.Id, result, one, answer.Body, oldReply.Status)
					}
					if key == issue {
						reads[kind.Id] = oldReply.Status == http.StatusOK
					}
				}
			}
			for id, want := range map[string]bool{
				"cookie": true, "shared": server.Public, "job": true, "daemon": true, "session-own": true, "read-only": true, "read-only-cut": true,
				"daemon-other": server.Public, "outsider": server.Public, "restricted": false,
				"results": false, "approve-only": false, "none": false,
			} {
				if got, sent := reads[id]; !sent || got != want {
					t.Errorf("%s reads the results of the issue: %t (sent %t), want %t", id, got, sent, want)
				}
			}
		})
	}
}

func resultsOfTheList(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &list); err != nil {
		t.Fatalf("decode the list of results %s: %v", answer.Body, err)
	}
	var ids []string
	for _, item := range list.Items {
		ids = append(ids, item.ID)
	}
	slices.Sort(ids)
	return ids
}

func resultsOfTheChecks(t *testing.T, answer *httptest.ResponseRecorder) []string {
	t.Helper()
	type check struct {
		Results []struct {
			ID string `json:"id"`
		} `json:"results"`
	}
	var checks struct {
		Items  []check `json:"items"`
		Checks []check `json:"checks"`
	}
	if err := json.Unmarshal(answer.Body.Bytes(), &checks); err != nil {
		t.Fatalf("decode the checks %s: %v", answer.Body, err)
	}
	var ids []string
	for _, check := range append(checks.Items, checks.Checks...) {
		for _, result := range check.Results {
			ids = append(ids, result.ID)
		}
	}
	slices.Sort(ids)
	return ids
}
