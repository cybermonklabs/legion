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
)

func TestEachCallerReadsTheResultsOfAnIssueAtBothAddressesAlike(t *testing.T) {
	t.Parallel()
	service, iap := apitest.NewServiceTokenIssuer(t), newCallerIAP(t)
	for _, server := range []callerServer{{}, {public: true}} {
		t.Run(server.String(), func(t *testing.T) {
			t.Parallel()
			w := newCallerReads(t, server, service, iap, callerQuiet)
			issue, missing := w.drive.Values["issue"], apitest.DriveProject+"-99999"
			target := callerTarget{project: apitest.DriveProject, projects: w.projectsOf(t), session: apitest.DriveSession}
			reads := map[string]bool{}
			for _, kind := range capturedCallers {
				if kind.only != nil {
					continue
				}
				send := func(address string) (callerReply, *httptest.ResponseRecorder) {
					answer := httptest.NewRecorder()
					w.handler.ServeHTTP(answer, kind.present(t, w, callerSend{method: http.MethodGet, target: address}, target))
					return callerReplyOf(t, kind.id+" at "+address, answer.Code, answer.Result().Header, strings.NewReader(answer.Body.String()), ""), answer
				}
				atACut := kind.id == "read-only-cut"
				for _, key := range []string{issue, missing} {
					oldAddress := "/api/v2/issues/" + key + "/checks"
					if atACut {
						// That address holds no past answer, and its /api/v1 twin does.
						oldAddress = "/api/v1/issues/" + key + "/results"
					}
					oldReply, old := send(oldAddress)
					if atACut {
						// The older version names the codes of its refusals otherwise.
						oldReply = callerReply{status: oldReply.status}
					}
					addresses := []string{"/api/v2/results?issue=" + key, "/api/v2/results?include=standing&issue=" + key}
					if atACut {
						if reply, answer := send(addresses[1]); key == issue && (reply.status != http.StatusBadRequest || reply.code != contracts.DispatchAsOfNotServed) {
							t.Errorf("%s: GET %s answers %s\n\t%s\nwant 400 %s", kind.id, addresses[1], reply, answer.Body, contracts.DispatchAsOfNotServed)
						}
						addresses = addresses[:1]
					}
					for _, address := range addresses {
						reply, answer := send(address)
						if atACut {
							reply = callerReply{status: reply.status}
						}
						if reply != oldReply {
							t.Errorf("%s: GET %s answers %s\n\t%s\nwant the answer of the issue's address, %s\n\t%s", kind.id, address, reply, answer.Body, oldReply, old.Body)
							continue
						}
						if reply.status != http.StatusOK {
							if !atACut && answer.Body.String() != old.Body.String() {
								t.Errorf("%s: GET %s is refused with %s\nwant the words of the issue's address, %s", kind.id, address, answer.Body, old.Body)
							}
							continue
						}
						if listed, held := resultsOfTheList(t, answer), resultsOfTheChecks(t, old); len(held) == 0 || !slices.Equal(listed, held) {
							t.Errorf("%s: GET %s lists the results %v, want those of the issue's address, %v", kind.id, address, listed, held)
						}
					}
					if key == issue {
						reads[kind.id] = oldReply.status == http.StatusOK
					}
				}
			}
			for id, want := range map[string]bool{
				"cookie": true, "shared": server.public, "job": true, "daemon": true, "session-own": true, "read-only": true, "read-only-cut": true,
				"daemon-other": server.public, "outsider": server.public, "restricted": false,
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
