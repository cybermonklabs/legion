//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	sightDaemonReader        = "daemon-of-HIDDEN"
	sightNobodysDaemonReader = "daemon-of-nobody"
	sightNotToTheDaemon      = "not shown to the daemon yet"
)

var sightDaemonExempt = map[string]string{
	"GET /api/v1/agents/{session_id}/answers": sightNotToTheDaemon,
	"GET /api/v2/agents/{session_id}/answers": sightNotToTheDaemon,
	"GET /api/v1/events/log":                  sightNotToTheDaemon,
	"GET /api/v2/events":                      sightNotToTheDaemon,
	"GET /api/v1/messages/{id}":               sightNotToTheDaemon,
	"GET /api/v1/messages/{id}/blocks":        sightNotToTheDaemon,
	"GET /api/v2/messages/{id}":               sightNotToTheDaemon,
}

var sightReceivedByTheCaller = map[string][2]string{
	"GET /api/v2/issues/{key}/workflow": {"people", "notices"},
}

var sightSessionID = regexp.MustCompile(`session-[\w-]+`)

type sightShown struct {
	call    apitest.SightCall
	headers map[string]string
	rows    []string
}

func (w *sightWalk) daemonOf(project string) *testserver.TourCaller {
	w.t.Helper()
	caller := testserver.NewBrokerCaller(w.t)
	answer := testserver.LiveDaemonTokenOf(caller.Jkt, project)
	answer.Person = apitest.SightOutsider
	token := "daemon-of-" + project
	w.tour.BrokerSays(token, answer)
	return &testserver.TourCaller{Token: token, Broker: caller}
}

func (w *sightWalk) admitDaemons() {
	w.t.Helper()
	w.daemon = sightCaller{who: sightDaemonReader, agent: w.daemonOf(apitest.SightHidden)}
	w.nobodysDaemon = sightCaller{who: sightNobodysDaemonReader, agent: w.daemonOf(apitest.SightHidden)}
	for _, daemon := range []sightCaller{w.daemon, w.nobodysDaemon} {
		w.daemonReads++
		if known := w.send(daemon, sightWrite{step: "who it is", method: http.MethodGet, path: "/api/v1/whoami"}); !taken(known) {
			w.t.Errorf("seed the %s: %d %.300s", daemon.who, known.Code, known.Body.String())
		}
	}
}

func sightNotTheDaemons(route core.ApiRouteForTest) bool {
	return route.Sight == core.SightOwnForTest || strings.Contains(route.Pattern+"/", "/me/") ||
		slices.Contains(core.CallerKindFactsOfForTest(route.Caller.Kind).Scopes, model.ScopePerson)
}

func sightRefusedByItsRule(route core.ApiRouteForTest, response *httptest.ResponseRecorder) bool {
	code := apitest.GateRefusalOf(response).Code
	return !taken(response) && (apitest.AnswersCode(code, core.CallerRuleRefusalCodeForTest(route.Caller)) ||
		apitest.AnswersCode(code, apicode.OAuthScopeRequired) || apitest.AnswersCode(code, apicode.ActorSessionMismatch))
}

func (j *sightJudge) pastReceived(name, body string) string {
	j.t.Helper()
	member, held := sightReceivedByTheCaller[name]
	if !held {
		return body
	}
	var answer map[string]any
	if err := json.Unmarshal([]byte(body), &answer); err != nil {
		j.t.Fatalf("decode %s: %v", name, err)
	}
	parent, _ := answer[member[0]].(map[string]any)
	if _, held := parent[member[1]]; !held {
		j.t.Errorf("%s holds no %s.%s, which sightReceivedByTheCaller names: %.300s", name, member[0], member[1], body)
	}
	delete(parent, member[1])
	rest, err := json.Marshal(answer)
	if err != nil {
		j.t.Fatalf("write the rest of %s: %v", name, err)
	}
	return string(rest)
}

func (j *sightJudge) rowsOfHidden(route core.ApiRouteForTest, call apitest.SightCall, response *httptest.ResponseRecorder) []string {
	j.t.Helper()
	if !taken(response) {
		return nil
	}
	name := sightRouteName(route)
	body := sightSessionID.ReplaceAllString(j.pastReceived(name, pastSentProject(j.t, name, call, response)), "")
	sessions := j.f.HiddenAgents()
	return slices.DeleteFunc(apitest.HeldMarkers(j.witnesses, call, body), func(marker string) bool {
		return slices.Contains(sessions, marker) || slices.Contains(call.Sent, marker) ||
			strings.HasPrefix(marker, apitest.SightHidden+"-") && apitest.WithoutEcho(body, marker) == body
	})
}

func (j *sightJudge) notShown(route core.ApiRouteForTest, call apitest.SightCall, rows []string, daemon *httptest.ResponseRecorder) []string {
	j.t.Helper()
	if sightRefusedByItsRule(route, daemon) {
		return nil
	}
	shown := j.rowsOfHidden(route, call, daemon)
	return slices.DeleteFunc(slices.Clone(rows), func(row string) bool { return slices.Contains(shown, row) })
}

func sightDaemonVerdict(name string, listed bool, calls int, gaps []string) string {
	switch {
	case len(gaps) > 0 && !listed:
		return fmt.Sprintf("%s does not show HIDDEN's own daemon all that it shows the member, in %d of %d calls, and sightDaemonExempt does not name it:\n%s",
			name, len(gaps), calls, strings.Join(gaps[:min(len(gaps), 5)], "\n"))
	case len(gaps) == 0 && listed:
		return fmt.Sprintf("%s stands in sightDaemonExempt, yet none of the %d calls that show the member a row of HIDDEN shows its own daemon less, so take it out", name, calls)
	}
	return ""
}

func (w *sightWalk) daemons(route core.ApiRouteForTest, shown []sightShown) {
	w.t.Helper()
	name := sightRouteName(route)
	_, listed := sightDaemonExempt[name]
	answers := make([]struct{ daemon, nobodys *httptest.ResponseRecorder }, len(shown))
	var requests []func()
	for at, one := range shown {
		requests = append(requests,
			func() { answers[at].daemon = w.read(w.daemon, route, one.call, one.headers) },
			func() { answers[at].nobodys = w.read(w.nobodysDaemon, route, one.call, one.headers) })
	}
	sideBySide(requests)
	w.daemonReads += len(requests)
	w.sound(name)
	if len(shown) > 0 {
		noteSight(w.judge.asked, name, sightNobodysDaemonReader)
	}
	var gaps []string
	for at, one := range shown {
		w.judge.answer(route, sightNobodysDaemonReader, one.call, answers[at].nobodys)
		daemon := answers[at].daemon
		missing := w.judge.notShown(route, one.call, one.rows, daemon)
		if len(missing) > 0 && !listed {
			rows := w.judge.rowsOfHidden(route, one.call, w.f.ServeReadControl(w.t, route, one.call, one.headers))
			daemon = w.read(w.daemon, route, one.call, one.headers)
			missing = w.judge.notShown(route, one.call, rows, daemon)
			w.daemonReads += 2
		}
		if len(missing) > 0 {
			gaps = append(gaps, fmt.Sprintf("%s answers the daemon %d %s without %s", one.call.Target, daemon.Code, apitest.GateRefusalOf(daemon).Code, strings.Join(missing, ", ")))
		}
	}
	w.sound(name)
	if verdict := sightDaemonVerdict(name, listed, len(shown), gaps); verdict != "" {
		w.t.Error(verdict)
	}
}

// TestTheWalkMissesNoRowThatAHiddenProjectsDaemonIsNotShown holds how the sight walk compares what
// a member of HIDDEN and HIDDEN's own daemon are shown in one call: a row that the daemon is not
// shown fails a route that sightDaemonExempt does not name, and a route that it names fails where
// the daemon is shown them all.
func TestTheWalkMissesNoRowThatAHiddenProjectsDaemonIsNotShown(t *testing.T) {
	j := sightJudgeWithoutServer(t)
	j.witnesses = slices.DeleteFunc(slices.Clone(j.markers), func(marker string) bool { return marker == apitest.SightHidden })
	open := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues"}}
	ruled := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/agents/{session_id}/unsubscribe-requests",
		Caller: core.CallerRuleForTest{Kind: core.CallerNamedSessionForTest}}}
	workflow := core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: "/api/v2/issues/{key}/workflow"}}
	refusal := func(code apicode.Code) *httptest.ResponseRecorder {
		return sightAnswerOf(http.StatusForbidden, `{"code":"`+code.Name()+`","error":"Refused."}`)
	}
	shown := func(body string) *httptest.ResponseRecorder { return sightAnswerOf(http.StatusOK, body) }
	for _, row := range []struct {
		what    string
		route   core.ApiRouteForTest
		sent    []string
		member  string
		daemon  *httptest.ResponseRecorder
		missing []string
	}{
		{"the same row", open, nil, `{"title":"planted06original"}`, shown(`{"title":"planted06original"}`), nil},
		{"a row left out", open, nil, `{"title":"planted06original","by":"planted89claimed"}`, shown(`{"title":"planted06original"}`), []string{"planted89claimed"}},
		{"a key beside a longer one", open, nil, `{"keys":["HIDDEN-1","HIDDEN-12"]}`, shown(`{"keys":["HIDDEN-12"]}`), []string{"HIDDEN-1"}},
		{"a key that the call sent", open, []string{"HIDDEN-1"}, `{"keys":["HIDDEN-1","HIDDEN-12"]}`, shown(`{"keys":["HIDDEN-12"]}`), nil},
		{"the id of a session", open, nil, `{"by":["` + apitest.SightHiddenSession + `","` + sightUUIDSession + `","session-planted06original"]}`, shown(`{"by":[]}`), nil},
		{"a refusal by the route's caller rule", ruled, nil, `{"title":"planted06original"}`, refusal(apicode.SessionScope), nil},
		{"a refusal by a scope", open, nil, `{"title":"planted06original"}`, refusal(apicode.OAuthScopeRequired), nil},
		{"a refusal of a call that another session makes", open, nil, `{"title":"planted06original"}`, refusal(apicode.ActorSessionMismatch), nil},
		{"any other refusal", open, nil, `{"title":"planted06original"}`, refusal(apicode.IssueNotFound), []string{"planted06original"}},
		{"the notices that the member receives", workflow, nil, `{"people":{"notices":["planted06original"],"waits":["planted89claimed"]}}`,
			shown(`{"people":{"notices":[],"waits":[]}}`), []string{"planted89claimed"}},
	} {
		call := apitest.SightCall{Target: row.route.Pattern, Sent: row.sent}
		missing := j.notShown(row.route, call, j.rowsOfHidden(row.route, call, shown(row.member)), row.daemon)
		if !slices.Equal(missing, row.missing) {
			t.Errorf("%s: the daemon is not shown %q, want %q", row.what, missing, row.missing)
		}
		for _, listed := range []bool{false, true} {
			if fails := sightDaemonVerdict(sightRouteName(row.route), listed, 1, missing) != ""; fails != (listed == (len(row.missing) == 0)) {
				t.Errorf("%s, its route in the exceptions: %t; it fails: %t", row.what, listed, fails)
			}
		}
	}
}
