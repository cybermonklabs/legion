//go:build testhooks

package legion_test

import (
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
	daemon := fenceDaemonTokenOf(fenceTestProject)
	const unscopedToken = "a-daemon-token-without-legion-status"
	unscoped := testserver.LiveDaemonTokenOf(rig.caller.Jkt, fenceTestProject)
	unscoped.Scope = "dispatch.write"
	rig.Broker.Says(unscopedToken, unscoped)
	requireFenceAnswer(t, "the raise to 2", rig.Serve(rig.raiseBy(t, fenceTestProject, 2)), fenceTestProject, 2)

	with := func(epoch any) func(string) *http.Request {
		return func(path string) *http.Request { return rig.raiseAt(t, path, daemon, epoch, "") }
	}
	requireSameAnswers(t, rig.Serve, "/api/v2/projects/"+fenceTestProject+"/legion/fence", "/api/internal/projects/"+fenceTestProject+"/fence",
		[]addressedRequest{
			{"the project's daemon", http.StatusOK, "", with(2)},
			{"the daemon without legion-status", http.StatusForbidden, apicode.FenceWriter.Name(), func(path string) *http.Request {
				return rig.raiseAt(t, path, unscopedToken, 3, "")
			}},
			{"an epoch that is no number", http.StatusBadRequest, apicode.FenceInput.Name(), with("x")},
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

func TestTheWorkflowIsRefusedTheSameAtBothItsAddresses(t *testing.T) {
	t.Parallel()
	rig := newFenceRig(t)
	get := func(path string) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), apitest.BrokerTestPerson)
	}
	read := func(issue string, sent addressedRequest) {
		t.Helper()
		requireSameAnswers(t, rig.Serve, "/api/v2/issues/"+issue+"/workflow", "/api/internal/issues/"+issue+"/workflow", []addressedRequest{sent})
	}
	read(rig.issues[fenceTestProject], addressedRequest{"a query key that the row does not declare", http.StatusBadRequest, apicode.QueryKeyUnknown.Name(),
		func(path string) *http.Request { return get(path + "?task=implement") }})
	read(fenceTestProject+"-999", addressedRequest{"an issue that does not exist", http.StatusNotFound, apicode.IssueNotFound.Name(), get})
}
