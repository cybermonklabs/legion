//go:build testhooks

package routes_test

import (
	"cmp"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

type callerCaseForm struct {
	from string
	edit func(*testing.T, *callerWorld, callerSend) callerSend
}

func callerCaseForms() map[string]callerCaseForm {
	const launch = "/api/v2/issues/{key}/runs/{run}/launches/{number}"
	query := func(name, value string) func(*testing.T, *callerWorld, callerSend) callerSend {
		return func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
			return callerQueryEdited(send, func(query url.Values) { query.Set(name, value) })
		}
	}
	forms := map[string]callerCaseForm{
		"GET /api/internal/access (repositories)": {edit: query("include", "repositories")},
		"GET /api/internal/projects/{key}/work (order)": {from: "GET /api/v2/projects/{key}/rank-order",
			edit: func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
				send.target = strings.TrimSuffix(send.target, "/rank-order") + "/work/order"
				return send
			}},
		"GET /api/internal/projects/{key}/work (held_tasks)": {from: apitest.OutsideTaskGrantsReadRow,
			edit: func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
				send.target = strings.TrimSuffix(send.target, "/outside-task-grants") + "/work/held-tasks?include=held_tasks"
				return send
			}},
		"GET /api/internal/projects/{key}/work (admission_block)": {from: "GET /api/v2/projects/{key}/rank-order",
			edit: func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
				send.target = strings.TrimSuffix(send.target, "/rank-order") + "/work/admission-block?include=admission_block"
				return send
			}},
		"PUT /api/internal/issues/{key}/attestations/{generation}/{task}/{attester}/{place} (pull_request)": {
			edit: func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
				segments := strings.Split(send.target, "/")
				return callerQueryEdited(send, func(query url.Values) {
					query.Set("repository", segments[len(segments)-3]+"/"+segments[len(segments)-2])
				})
			}},
		"PUT /api/internal/issues/{key}/waits/{id} (ended)": {edit: callerCaseBody(map[string]any{"state": "ended"})},
		"PUT /api/internal/issues/{key}/runs/{run}/launches/{number} (execution_model)": {from: "PUT " + launch + "/execution",
			edit: func(_ *testing.T, _ *callerWorld, send callerSend) callerSend {
				send.target = strings.TrimSuffix(send.target, "/execution") + "/model"
				return send
			}},
		"POST /api/internal/issues/{key}/runs/{run}/launches/{number}/end (stopped)": {from: "PUT " + launch + "/execution",
			edit: func(t *testing.T, w *callerWorld, send callerSend) callerSend {
				send.target = strings.TrimSuffix(send.target, "/execution") + "/stop"
				return callerBodyEdited(t, send, func(body map[string]any) {
					delete(body, "execution_model")
					body["state"], body["ended_at"] = "stopped", apitest.StepEnd
					body["scope_end"] = map[string]any{"kind": report.TaskScopeStopped, "session": w.session, "generation": 1, "at": apitest.StepEnd}
				})
			}},
		"POST /api/internal/issues/{key}/runs/{run}/launches/{number}/end (retirement)": {from: "DELETE " + launch,
			edit: func(t *testing.T, w *callerWorld, send callerSend) callerSend {
				send.method, send.target = http.MethodPost, send.target+"/retirement"
				return callerCaseBody(map[string]any{"state": "retired"})(t, w, send)
			}},
	}
	for state, step := range map[string]struct{ from, entry string }{
		"reserved": {"", "reservation"}, "assigned": {"/assign", "assignment"}, "consumed": {"/consume", "consumption"},
	} {
		forms["PUT /api/internal/session-moves/{session_id} ("+state+")"] = callerCaseForm{from: "POST /api/v2/session-moves" + step.from,
			edit: func(t *testing.T, _ *callerWorld, send callerSend) callerSend {
				send.method = http.MethodPut
				return callerBodyEdited(t, send, func(body map[string]any) {
					session, _ := body["session_id"].(string)
					send.target = "/api/v2/session-moves/" + url.PathEscape(cmp.Or(session, apitest.TourSession)) + "/" + step.entry
					delete(body, "session_id")
				})
			}}
	}
	return forms
}

func callerCaseBody(members map[string]any) func(*testing.T, *callerWorld, callerSend) callerSend {
	return func(t *testing.T, _ *callerWorld, send callerSend) callerSend {
		if send.body == nil && send.raw == nil {
			send.body = map[string]any{}
		}
		return callerBodyEdited(t, send, func(body map[string]any) {
			for name, value := range members {
				body[name] = value
			}
		})
	}
}

func callerCaseRequest(requests map[string]callerRequest, mounts map[string]callerMount, mount callerMount) (callerRequest, bool) {
	form := callerCaseForms()[mount.Name()]
	entry := mount
	entry.at = nil
	from := cmp.Or(form.from, entry.Name())
	request, held := requests[from]
	source, served := mounts[from]
	return func(t *testing.T, w *callerWorld, _ callerMount) func(t *testing.T) callerBuilt {
		build := request(t, w, source)
		return func(t *testing.T) callerBuilt {
			built := build(t)
			if form.edit != nil {
				built.send = form.edit(t, w, built.send)
			}
			return built
		}
	}, held && served
}
