//go:build testhooks

package legion_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type addressedRequest struct {
	name   string
	status int
	code   string
	at     func(path string) *http.Request
}

func requireSameAnswers(t *testing.T, serve func(*http.Request) *httptest.ResponseRecorder, public, internal string, requests []addressedRequest) {
	t.Helper()
	for _, sent := range requests {
		first, second := serve(sent.at(public)), serve(sent.at(internal))
		code := ""
		if sent.code != "" {
			code, _ = testserver.RefusalOf(t, first)
		}
		if first.Code != sent.status || code != sent.code {
			t.Errorf("%s at %s answered %d %s, want %d %s", sent.name, public, first.Code, first.Body.String(), sent.status, sent.code)
		}
		if second.Code != first.Code || second.Body.String() != first.Body.String() ||
			second.Header().Get("Content-Type") != first.Header().Get("Content-Type") {
			t.Errorf("%s answered %d %s at %s, want its answer at %s: %d %s",
				sent.name, second.Code, second.Body.String(), internal, public, first.Code, first.Body.String())
		}
	}
}

func TestTheRaiseAnswersTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	const unscopedToken, readOnly = "a-daemon-token-without-legion-status", "a-read-only-token"
	unscoped := testserver.LiveDaemonTokenOf(rig.caller.Jkt, fenceTestProject)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedToken, unscoped)
	rig.Broker.Says(readOnly, apitest.ReadOnlyToken(rig.caller.Jkt))
	daemon := fenceDaemonTokenOf(fenceTestProject)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)

	by := func(token string, epoch any) func(string) *http.Request {
		return func(path string) *http.Request { return rig.raiseAt(t, path, token, epoch, "") }
	}
	requireSameAnswers(t, rig.Serve, "/api/v2/projects/"+fenceTestProject+"/legion/fence", "/api/internal/projects/"+fenceTestProject+"/fence",
		[]addressedRequest{
			{"the project's daemon", http.StatusOK, "", by(daemon, 2)},
			{"another project's daemon", http.StatusForbidden, apicode.FenceWriter.Name(), by(fenceDaemonTokenOf(fenceOtherProject), 3)},
			{"the daemon without legion-status", http.StatusForbidden, apicode.FenceWriter.Name(), by(unscopedToken, 3)},
			{"a read-only token", http.StatusForbidden, apicode.ReadOnlyToken.Name(), by(readOnly, 3)},
			{"a person", http.StatusForbidden, apicode.FenceWriter.Name(), func(path string) *http.Request {
				return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPut, path, map[string]any{"epoch": 3}, "", ""), apitest.BrokerTestPerson)
			}},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), func(path string) *http.Request {
				return apitest.BrokerRequest(t, http.MethodPut, path, map[string]any{"epoch": 3}, "", "")
			}},
			{"an epoch that is no number", http.StatusBadRequest, apicode.FenceInput.Name(), by(daemon, "x")},
			{"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(), func(path string) *http.Request {
				return rig.raiseAt(t, path+"?epoch=3", daemon, 3, "")
			}},
		})
	requireFenceAnswer(t, "the raise to 3 at /api/internal",
		rig.Serve(rig.raiseAt(t, "/api/internal/projects/"+fenceTestProject+"/fence", daemon, 3, "")), fenceTestProject, 3)
	if fence := rig.fence(t, fenceTestProject); fence.Epoch != 3 {
		t.Errorf("the raise at /api/internal left the fence %s, want it at 3", describeFence(fence))
	}
}

func TestARepeatAtTheOtherAddressGetsTheFirstAnswer(t *testing.T) {
	t.Parallel()
	const public, internal = "/api/v2/projects/" + fenceTestProject + "/legion/fence", "/api/internal/projects/" + fenceTestProject + "/fence"
	for _, order := range []struct{ name, first, other string }{
		{"the public address first", public, internal},
		{"the internal address first", internal, public},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			rig := newFenceRig(t)
			rig.Handler = routes.ServiceDescLink(rig.Handler)
			daemon := fenceDaemonTokenOf(fenceTestProject)
			requireLink := func(what, path string, answer *httptest.ResponseRecorder) {
				t.Helper()
				version, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/"), "/")
				want := []string{"</api/" + version + `/openapi>; rel="service-desc"`}
				if links := answer.Header().Values("Link"); !slices.Equal(links, want) {
					t.Errorf("%s at %s carries Link %q, want %q", what, path, links, want)
				}
			}
			repeated := func(what, path, key string, epoch int64, want *httptest.ResponseRecorder) {
				t.Helper()
				repeat := rig.Serve(rig.raiseAt(t, path, daemon, epoch, key))
				if repeat.Code != http.StatusOK || !apitest.Replayed(repeat) || repeat.Body.String() != want.Body.String() {
					t.Errorf("%s answered %d %s (replayed: %t), want the first answer again: %s",
						what, repeat.Code, repeat.Body.String(), apitest.Replayed(repeat), want.Body.String())
				}
				requireLink(what, path, repeat)
			}

			const settled = "a-settled-raise"
			first := rig.Serve(rig.raiseAt(t, order.first, daemon, 1, settled))
			requireFenceAnswer(t, "the raise to 1", first, fenceTestProject, 1)
			requireLink("the raise to 1", order.first, first)
			repeated("the repeat", order.other, settled, 1, first)
			repeated("the repeat at the first address", order.first, settled, 1, first)
			reused := rig.Serve(rig.raiseAt(t, order.other, daemon, 2, settled))
			if code, _ := testserver.RefusalOf(t, reused); code != apicode.KeyReused.Name() {
				t.Errorf("another raise under the key answered %d %s, want %s", reused.Code, reused.Body.String(), apicode.KeyReused.Name())
			}

			const running = "a-running-raise"
			reached, release := rig.raise.arm(t)
			raise := rig.sent(rig.raiseAt(t, order.first, daemon, 2, running))
			testwait.Receive(t, "the raise to hold the gate", reached)
			meanwhile := rig.Serve(rig.raiseAt(t, order.other, daemon, 2, running))
			if code, _ := testserver.RefusalOf(t, meanwhile); code != apicode.KeyInFlight.Name() {
				t.Errorf("the repeat while the first runs answered %d %s, want %s", meanwhile.Code, meanwhile.Body.String(), apicode.KeyInFlight.Name())
			}
			release()
			ended := testwait.Receive(t, "the raise to 2", raise)
			requireFenceAnswer(t, "the raise to 2", ended, fenceTestProject, 2)
			repeated("the repeat of the ended raise", order.other, running, 2, ended)
		})
	}
}

func TestTheWorkflowReadsTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	rig.createProject(t, fencePrivateProject)
	hidden := apitest.CreatedIssue(t, "file an issue of the hidden project", rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": fencePrivateProject, "title": "Work that is hidden", "force": true,
	})).Key
	rig.makePrivate(t, fencePrivateProject)
	get := func(login string) func(string) *http.Request {
		return func(path string) *http.Request {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login == "" {
				return request
			}
			return apitest.WithPerson(request, login)
		}
	}
	for _, read := range []struct {
		issue    string
		requests []addressedRequest
	}{
		{rig.issues[fenceTestProject], []addressedRequest{
			{"a person", http.StatusOK, "", get(apitest.BrokerTestPerson)},
			{"a caller with no credential", http.StatusUnauthorized, apicode.NoIdentity.Name(), get("")},
			{"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(), func(path string) *http.Request {
				return get(apitest.BrokerTestPerson)(path + "?task=implement")
			}},
		}},
		{hidden, []addressedRequest{
			{"the owner of the hidden project", http.StatusOK, "", get(apitest.BrokerTestPerson)},
			{"a person who does not see the project", http.StatusNotFound, apicode.IssueNotFound.Name(), get("mallory")},
		}},
		{fenceTestProject + "-999", []addressedRequest{
			{"a person, of an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(), get(apitest.BrokerTestPerson)},
		}},
	} {
		requireSameAnswers(t, rig.Serve, fmt.Sprintf("/api/v2/issues/%s/workflow", read.issue), fmt.Sprintf("/api/internal/issues/%s/workflow", read.issue), read.requests)
	}
}
