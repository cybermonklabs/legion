//go:build testhooks

package sight_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

const (
	sightDaemonReader        = "daemon-of-HIDDEN"
	sightNobodysDaemonReader = "daemon-of-nobody"

	sightPersonsScope     = "it needs the person scope, which a daemon's token does not hold"
	sightWholeDeployments = "its caller rule refuses every token that names a project"
	sightDirectAlone      = "it shows the member direct texts and broadcasts alone, which their own sessions and people read"
)

var sightDaemonExempt = map[string]string{
	"GET /api/v2/projects/{key}": "its default_assignee names a person, so it needs the person scope, which a daemon's token does not hold, and left_out names it. " +
		"The daemon reads it nowhere today either: the Authorities of GET /api/v2/projects (api/access/route_api_v2_projects+get.go) refuse include=default_assignee " +
		"without that scope with 403 OAUTH_SCOPE_REQUIRED, and no read that this one takes the place of holds it. " +
		"TestOneProjectAnswersEachCallerInEachStateOfRowSecurity compares the rest of the answer with a member's",
}

var sightNeverCompared = map[string]string{
	"GET /api/v1/agents/{session_id}/answers":        sightDirectAlone,
	"GET /api/v2/agents/{session_id}/answers":        sightDirectAlone,
	"GET /api/v1/agents/{session_id}/artifacts":      sightPersonsScope,
	"GET /api/v2/agents/{session_id}/artifacts":      "it needs the person scope where the call names no slug, and the walk sends none",
	"GET /api/v1/agents/{session_id}/messages":       sightPersonsScope,
	"GET /api/v2/agents/{session_id}/messages":       sightPersonsScope,
	"GET /api/v2/agents/{session_id}/comments":       sightPersonsScope,
	"GET /api/v1/agents/{session_id}/stream/history": sightPersonsScope,
	"GET /api/v2/agents/{session_id}/stream/history": sightPersonsScope,
	"GET /api/v2/broadcasts":                         sightDirectAlone,
	"GET /api/v2/broadcasts/{id}":                    sightDirectAlone,
	"GET /api/v1/inbox":                              sightPersonsScope,
	"GET /api/v2/legion/admission-blocks":            sightWholeDeployments,
	"GET /api/v2/nodes":                              sightPersonsScope,
	"GET /api/v1/people/{login}/nodes":               sightPersonsScope,
	"GET /api/v2/projects/{key}/access":              sightPersonsScope,
	"GET /api/v1/settings/project-default-assignees": sightPersonsScope,
}

var sightScopedByTheHandler = map[string]string{
	"GET /api/v1/issues": "pinned=true",
}

var sightReceivedByTheCaller = map[string][2]string{
	"GET /api/v2/issues/{key}/workflow": {"people", "notices"},
}

type sightCounts map[string]int

type sightMissing struct {
	marker   string
	held, of int
}

func (m sightMissing) String() string { return fmt.Sprintf("%s (%d of %d)", m.marker, m.held, m.of) }

func sightMissedText(missing []sightMissing) []string {
	var said []string
	for _, one := range missing {
		said = append(said, one.String())
	}
	return said
}

func (r sightCounts) past(shown sightCounts) []sightMissing {
	var missing []sightMissing
	for _, marker := range slices.Sorted(maps.Keys(r)) {
		if shown[marker] < r[marker] {
			missing = append(missing, sightMissing{marker, shown[marker], r[marker]})
		}
	}
	return missing
}

type sightShown struct {
	call    apitest.SightCall
	headers map[string]string
	rows    sightCounts
}

func (w *sightWalk) daemonOf(token, project string) *testserver.TourCaller {
	w.t.Helper()
	caller := testserver.NewBrokerCaller(w.t)
	answer := testserver.LiveDaemonTokenOf(caller.Jkt, project)
	answer.Person = apitest.SightOutsider
	w.tour.BrokerSays(token, answer)
	return &testserver.TourCaller{Token: token, Broker: caller}
}

func (w *sightWalk) admitDaemons() {
	w.t.Helper()
	w.daemon = sightCaller{who: sightDaemonReader, agent: w.daemonOf(sightDaemonReader, apitest.SightHidden)}
	w.nobodysDaemon = sightCaller{who: sightNobodysDaemonReader, agent: w.daemonOf(sightNobodysDaemonReader, "NOBODYS")}
	w.heard[w.daemon.who], w.heard[w.nobodysDaemon.who] = false, false
}

func sightReadAsTheDaemon(route core.ApiRouteForTest) bool {
	return route.Method == http.MethodGet && !sightTestHook(route) && route.Sight != core.SightOwnForTest && !strings.Contains(route.Pattern+"/", "/me/")
}

func sightEndedRoutes(t *testing.T) map[string]string {
	t.Helper()
	ended := maps.Clone(routes.EndedV2Routes)
	files, err := os.ReadDir("../../testdata/v1-ended")
	if err != nil {
		t.Fatalf("list the ended routes of /api/v1: %v", err)
	}
	for _, file := range files {
		name, err := url.PathUnescape(file.Name())
		if err != nil {
			t.Fatalf("read the name of an ended route: %v", err)
		}
		ended[name] = routes.NoSuccessor
	}
	return ended
}

func sightNamesOfNoRow(named []string, ended map[string]string, served func(string) bool) (gone, unknown []string) {
	for _, name := range named {
		if served(name) {
			continue
		}
		if _, over := ended[name]; over {
			gone = append(gone, name)
		} else {
			unknown = append(unknown, name)
		}
	}
	return gone, unknown
}

func sightIsADaemon(reader string) bool {
	return reader == sightDaemonReader || reader == sightNobodysDaemonReader
}

func sightNamesAnotherSession(route core.ApiRouteForTest, call apitest.SightCall) bool {
	target, err := url.Parse(call.Target)
	if err != nil {
		return false
	}
	named, segments := target.Query()["session"], strings.Split(target.Path, "/")
	if at := slices.Index(strings.Split(route.Pattern, "/"), "{session_id}"); at >= 0 && at < len(segments) {
		named = append(named, segments[at])
	}
	return slices.ContainsFunc(named, func(session string) bool {
		session = strings.TrimSpace(session)
		return session != "" && session != core.LegionDaemonSessionPrefixForTest+apitest.SightHidden
	})
}

func sightSentQuery(call apitest.SightCall) url.Values {
	target, err := url.Parse(call.Target)
	if err != nil {
		return nil
	}
	sent := target.Query()
	for name, values := range sent {
		sent[name] = strings.Split(strings.Join(values, ","), ",")
	}
	return sent
}

func sightHandlerAsksAScope(route core.ApiRouteForTest, call apitest.SightCall) bool {
	name, value, held := strings.Cut(sightScopedByTheHandler[sightRouteName(route)], "=")
	return held && slices.Contains(sightSentQuery(call)[name], value)
}

func sightDeclaresAScope(route core.ApiRouteForTest, call apitest.SightCall) bool {
	if len(requestkit.CallerRuleScopesForTest(route.Caller)) > 0 {
		return true
	}
	sent := sightSentQuery(call)
	return slices.ContainsFunc(route.Authorities, func(rule core.AuthorityRuleForTest) bool {
		return len(rule.Scopes) > 0 && requestkit.HoldsForForTest(rule, &core.V2RequestForTest{Values: sent})
	})
}

func sightRefusedByItsRule(route core.ApiRouteForTest, call apitest.SightCall, response *httptest.ResponseRecorder) bool {
	code := apitest.GateRefusalOf(response).Code
	return !taken(response) && (apitest.AnswersCode(code, core.CallerRuleRefusalCodeForTest(route.Caller)) ||
		apitest.AnswersCode(code, apicode.OAuthScopeRequired) && (sightDeclaresAScope(route, call) || sightHandlerAsksAScope(route, call)) ||
		apitest.AnswersCode(code, apicode.ActorSessionMismatch) && sightNamesAnotherSession(route, call))
}

func sightDirectRows(t *testing.T, f *routedrives.SightFixture) map[string]bool {
	t.Helper()
	rows, err := f.Rig.Database.Pool.Query(t.Context(), `select id::text from comments where direct_session_id is not null union all select id::text from broadcasts`)
	if err != nil {
		t.Fatalf("read the direct texts and the broadcasts: %v", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the direct texts and the broadcasts: %v", err)
	}
	direct := map[string]bool{}
	for _, id := range ids {
		direct[id] = true
	}
	return direct
}

func (j *sightJudge) pastDirect(body string) string {
	j.t.Helper()
	var answer any
	if !slices.ContainsFunc(sightID.FindAllString(body, -1), func(id string) bool { return j.direct[id] }) || json.Unmarshal([]byte(body), &answer) != nil {
		return body
	}
	names := func(value any) bool {
		row, _ := value.(map[string]any)
		id, _ := cmp.Or(row["message_id"], row["comment_id"], row["id"]).(string)
		return j.direct[id]
	}
	var past func(value any) any
	past = func(value any) any {
		switch value := value.(type) {
		case []any:
			for at, entry := range value {
				value[at] = past(entry)
			}
		case map[string]any:
			if names(value) || names(value["message"]) || names(value["payload"]) || names(value["item"]) {
				return nil
			}
			for name, inner := range value {
				value[name] = past(inner)
			}
		}
		return value
	}
	rest, err := json.Marshal(past(answer))
	if err != nil {
		j.t.Fatalf("write the rest of %s: %v", body, err)
	}
	return string(rest)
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

func (j *sightJudge) rowsOfHidden(route core.ApiRouteForTest, call apitest.SightCall, response *httptest.ResponseRecorder) sightCounts {
	j.t.Helper()
	if !taken(response) {
		return nil
	}
	name := sightRouteName(route)
	body := j.pastDirect(j.pastReceived(name, pastSentProject(j.t, name, call, response)))
	rows := apitest.CountMarkers(j.witnesses, call, body)
	maps.DeleteFunc(rows, func(marker string, _ int) bool { return slices.Contains(call.Sent, marker) })
	return rows
}

func sightStillMissing(first []sightMissing, member, daemon sightCounts) (still, back []sightMissing) {
	for _, one := range first {
		if min(member[one.marker], daemon[one.marker]) >= one.of {
			back = append(back, one)
		} else {
			still = append(still, one)
		}
	}
	for _, one := range member.past(daemon) {
		if !slices.ContainsFunc(still, func(kept sightMissing) bool { return kept.marker == one.marker }) {
			still = append(still, one)
		}
	}
	return still, back
}

func sightDaemonVerdict(name string, listed, never bool, held []string, calls, compared int, gaps []string) string {
	switch {
	case len(gaps) > 0 && !listed:
		return fmt.Sprintf("%s does not show HIDDEN's own daemon all that it shows the member, in %d of %d calls, and sightDaemonExempt does not name it:\n%s",
			name, len(gaps), calls, strings.Join(gaps[:min(len(gaps), 5)], "\n"))
	case len(gaps) == 0 && listed:
		return fmt.Sprintf("%s stands in sightDaemonExempt, yet none of the %d calls that show the member a row of HIDDEN shows its own daemon less, so take it out", name, calls)
	case !never && compared == 0 && (calls > 0 || len(held) > 0):
		return fmt.Sprintf("%s shows the member %q and is never compared with what HIDDEN's own daemon is shown: a rule refuses the daemon %d calls, the walk takes all rows out of the others, and sightNeverCompared does not name it", name, held, calls)
	case never && (compared > 0 || calls == 0 && len(held) == 0):
		return fmt.Sprintf("%s stands in sightNeverCompared, yet %d of its calls are compared and it shows the member %q, so take it out", name, compared, held)
	}
	return ""
}

func (w *sightWalk) daemons(route core.ApiRouteForTest, shown []sightShown) {
	w.t.Helper()
	name := sightRouteName(route)
	_, listed := sightDaemonExempt[name]
	_, never := sightNeverCompared[name]
	answers, requests := make([]*httptest.ResponseRecorder, len(shown)), make([]func(), len(shown))
	for at, one := range shown {
		requests[at] = func() { answers[at] = w.read(w.daemon, route, one.call, one.headers) }
	}
	sideBySide(requests)
	w.sound(name)
	compared, scoped := 0, 0
	var gaps []string
	for at, one := range shown {
		daemon := answers[at]
		if sightRefusedByItsRule(route, one.call, daemon) {
			if sightHandlerAsksAScope(route, one.call) {
				scoped++
			}
			continue
		}
		compared++
		missing := one.rows.past(w.judge.rowsOfHidden(route, one.call, daemon))
		if len(missing) == 0 {
			continue
		}
		gap := fmt.Sprintf("%s answers the daemon %d %s without %s", one.call.Target, daemon.Code, apitest.GateRefusalOf(daemon).Code, strings.Join(sightMissedText(missing), ", "))
		if !listed {
			member := w.judge.rowsOfHidden(route, one.call, w.f.ServeReadControl(w.t, route, one.call, one.headers))
			again := w.read(w.daemon, route, one.call, one.headers)
			rows := w.judge.rowsOfHidden(route, one.call, again)
			still, back := sightStillMissing(missing, member, rows)
			if len(back) > 0 {
				w.t.Logf("%s; asked again, the member and the daemon both hold what was missing of %s, so the first answer was of another moment", gap, strings.Join(sightMissedText(back), ", "))
			}
			missing = still
			gap += fmt.Sprintf("; asked again, %d %s without %v", again.Code, apitest.GateRefusalOf(again).Code, sightMissedText(member.past(rows)))
		}
		if len(missing) > 0 {
			gaps = append(gaps, gap)
		}
	}
	if query, named := sightScopedByTheHandler[name]; named && scoped == 0 {
		w.t.Errorf("%s stands in sightScopedByTheHandler for %s, yet the daemon is refused no call with it that shows the member a row of HIDDEN, so take it out", name, query)
	}
	w.compared += compared
	w.sound(name)
	if verdict := sightDaemonVerdict(name, listed, never, slices.Sorted(maps.Keys(w.judge.shown[name])), len(shown), compared, gaps); verdict != "" {
		w.t.Error(verdict)
	}
}

// TestTheWalkMissesNoRowThatAHiddenProjectsDaemonIsNotShown holds how the sight walk compares what
// a member of HIDDEN and HIDDEN's own daemon are shown in one call: each planted word, id and key
// stands in the daemon's answer as often as in the member's, past the rows of direct texts and
// broadcasts, and a call that a rule refuses the daemon is not compared.
func TestTheWalkMissesNoRowThatAHiddenProjectsDaemonIsNotShown(t *testing.T) {
	const (
		direct    = "0b0f2d4e-52c3-4d0e-9c0e-6f5f0e1d2a01"
		broadcast = "0b0f2d4e-52c3-4d0e-9c0e-6f5f0e1d2a02"
		onIssue   = "0b0f2d4e-52c3-4d0e-9c0e-6f5f0e1d2a03"
		own       = core.LegionDaemonSessionPrefixForTest + apitest.SightHidden
	)
	j := sightJudgeWithoutServer(t)
	j.witnesses = slices.DeleteFunc(slices.Clone(j.markers), func(marker string) bool { return marker == apitest.SightHidden })
	j.direct = map[string]bool{direct: true, broadcast: true}
	get := func(pattern string) core.ApiRouteForTest {
		return core.ApiRouteForTest{RouteRow: core.RouteRowForTest{Method: http.MethodGet, Pattern: pattern}}
	}
	open, answers, workflow := get("/api/v2/issues"), get("/api/v2/agents/{session_id}/answers"), get("/api/v2/issues/{key}/workflow")
	ruled := get("/api/v2/agents/{session_id}/unsubscribe-requests")
	ruled.Caller = core.CallerRuleForTest{Kind: core.CallerNamedSessionForTest}
	scoped, asks, old := get("/api/v2/nodes"), get("/api/v2/agents"), get("/api/v1/issues")
	scoped.Caller = core.CallerRuleForTest{Kind: core.CallerPersonForTest}
	asks.Authorities = []core.AuthorityRuleForTest{{Where: core.AuthorityWhereForTest{In: core.PartQueryForTest, Name: "include"}, Value: "asks", Scopes: core.V2PersonScope}}
	refusal := func(code apicode.Code) *httptest.ResponseRecorder {
		return sightAnswerOf(http.StatusForbidden, `{"code":"`+code.Name()+`","error":"Refused."}`)
	}
	shown := func(body string) *httptest.ResponseRecorder { return sightAnswerOf(http.StatusOK, body) }
	const row = `{"title":"planted06original"}`
	missed := []string{"planted06original (0 of 1)"}
	for _, test := range []struct {
		what    string
		route   core.ApiRouteForTest
		target  string
		sent    []string
		member  string
		daemon  *httptest.ResponseRecorder
		refused bool
		missing []string
	}{
		{what: "the same row", route: open, member: row, daemon: shown(row)},
		{what: "a row left out", route: open, member: `{"title":"planted06original","by":"planted89claimed"}`, daemon: shown(row), missing: []string{"planted89claimed (0 of 1)"}},
		{what: "one of two rows with the same words", route: open, member: `[` + row + `,` + row + `]`, daemon: shown(`[` + row + `]`), missing: []string{"planted06original (1 of 2)"}},
		{what: "a key beside a longer one", route: open, member: `{"keys":["HIDDEN-1","HIDDEN-12"]}`, daemon: shown(`{"keys":["HIDDEN-12"]}`), missing: []string{"HIDDEN-1 (0 of 1)"}},
		{what: "one of two places of a key", route: open, member: `{"keys":["HIDDEN-1","HIDDEN-12","HIDDEN-1"]}`, daemon: shown(`{"keys":["HIDDEN-12","HIDDEN-1"]}`), missing: []string{"HIDDEN-1 (1 of 2)"}},
		{what: "a key that the call sent", route: open, sent: []string{"HIDDEN-1"}, member: `{"keys":["HIDDEN-1","HIDDEN-12"]}`, daemon: shown(`{"keys":["HIDDEN-12"]}`)},
		{what: "the one key that the call sent", route: open, sent: []string{"HIDDEN-2"}, member: `{"keys":["HIDDEN-2"]}`, daemon: shown(`{"keys":[]}`)},
		{what: "the id of a session", route: open, member: `{"by":["` + apitest.SightHiddenSession + `","` + sightUUIDSession + `"]}`, daemon: shown(`{"by":["` + sightUUIDSession + `"]}`), missing: []string{apitest.SightHiddenSession + " (0 of 1)"}},
		{what: "a direct text", route: open, member: `[{"id":"` + direct + `","body":"planted06original"}]`, daemon: shown(`[]`)},
		{what: "the event of a direct text", route: open, member: `{"items":[{"id":7,"payload":{"message_id":"` + direct + `","error":"planted06original"}}]}`, daemon: shown(`{"items":[]}`)},
		{what: "a broadcast", route: open, member: `{"items":[{"kind":"broadcast","item":{"id":"` + broadcast + `","body":"planted06original"}}]}`, daemon: shown(`{"items":[]}`)},
		{what: "an issue's message beside a direct text", route: open, member: `[{"id":"` + direct + `","body":"planted89claimed"},{"id":"` + onIssue + `","body":"planted06original"}]`, daemon: shown(`[]`), missing: missed},
		{what: "an event of an issue's message beside a direct text", route: open, member: `[{"id":7,"payload":{"id":"` + direct + `"}},{"id":8,"payload":{"id":"` + onIssue + `","body":"planted06original"}}]`, daemon: shown(`[]`), missing: missed},
		{what: "the notices that the member receives", route: workflow, member: `{"people":{"notices":["planted06original"],"waits":["planted89claimed"]}}`,
			daemon: shown(`{"people":{"notices":[],"waits":[]}}`), missing: []string{"planted89claimed (0 of 1)"}},
		{what: "a refusal by the route's caller rule", route: ruled, member: row, daemon: refusal(apicode.SessionScope), refused: true},
		{what: "a refusal by a scope that the route's caller rule needs", route: scoped, member: row, daemon: refusal(apicode.OAuthScopeRequired), refused: true},
		{what: "a refusal by a scope that the call's query needs", route: asks, target: "/api/v2/agents?include=pod,asks", member: row, daemon: refusal(apicode.OAuthScopeRequired), refused: true},
		{what: "that refusal of a call whose query needs no scope", route: asks, target: "/api/v2/agents?include=pod", member: row, daemon: refusal(apicode.OAuthScopeRequired), missing: missed},
		{what: "a refusal by a scope that the route's handler needs for the call's query", route: old, target: "/api/v1/issues?pinned=true&project=HIDDEN", member: row, daemon: refusal(apicode.OAuthScopeRequired), refused: true},
		{what: "that refusal of a call without that query", route: old, target: "/api/v1/issues?project=HIDDEN", member: row, daemon: refusal(apicode.OAuthScopeRequired), missing: missed},
		{what: "that refusal by a route that declares no scope", route: open, target: "/api/v2/issues?include=steps", member: row, daemon: refusal(apicode.OAuthScopeRequired), missing: missed},
		{what: "a refusal of a call that names another session in its path", route: answers, target: "/api/v2/agents/" + apitest.SightHiddenSession + "/answers", member: row, daemon: refusal(apicode.ActorSessionMismatch), refused: true},
		{what: "a refusal of a call that names another session in its query", route: open, target: "/api/v2/issues?session=" + apitest.SightHiddenSession, member: row, daemon: refusal(apicode.ActorSessionMismatch), refused: true},
		{what: "that refusal of a call that names no session", route: open, member: row, daemon: refusal(apicode.ActorSessionMismatch), missing: missed},
		{what: "that refusal of a call that names a blank session", route: open, target: "/api/v2/issues?session=%20", member: row, daemon: refusal(apicode.ActorSessionMismatch), missing: missed},
		{what: "that refusal of a call that names the daemon's own session", route: answers, target: "/api/v2/agents/" + own + "/answers", member: row, daemon: refusal(apicode.ActorSessionMismatch), missing: missed},
		{what: "any other refusal", route: open, member: row, daemon: refusal(apicode.IssueNotFound), missing: missed},
	} {
		call := apitest.SightCall{Target: cmp.Or(test.target, test.route.Pattern), Sent: test.sent}
		if refused := sightRefusedByItsRule(test.route, call, test.daemon); refused != test.refused {
			t.Errorf("%s: a rule refuses the daemon: %t, want %t", test.what, refused, test.refused)
		}
		if test.refused {
			continue
		}
		if missing := sightMissedText(j.rowsOfHidden(test.route, call, shown(test.member)).past(j.rowsOfHidden(test.route, call, test.daemon))); !slices.Equal(missing, test.missing) {
			t.Errorf("%s: the daemon is not shown %q, want %q", test.what, missing, test.missing)
		}
	}
}

func TestTheWalkMissesNoRowOfARouteThatItsTablesNameWrongly(t *testing.T) {
	gap, held := []string{"/api/v2/issues answers the daemon 200 without planted06original (0 of 1)"}, []string{"planted06original"}
	for _, row := range []struct {
		what            string
		listed, never   bool
		held            []string
		calls, compared int
		gaps            []string
		fails           bool
	}{
		{"every row shown", false, false, held, 2, 2, nil, false},
		{"no call with a row", false, false, nil, 0, 0, nil, false},
		{"some calls refused by a rule", false, false, held, 2, 1, nil, false},
		{"a gap", false, false, held, 2, 2, gap, true},
		{"a gap of an exception", true, false, held, 2, 2, gap, false},
		{"an exception without a gap", true, false, held, 2, 2, nil, true},
		{"every call refused by a rule", false, false, held, 2, 0, nil, true},
		{"every row taken out of every call", false, false, held, 0, 0, nil, true},
		{"every call refused, in the table of routes never compared", false, true, held, 2, 0, nil, false},
		{"every row taken out of every call, in that table", false, true, held, 0, 0, nil, false},
		{"a route of that table with a call that is compared", false, true, held, 2, 1, nil, true},
		{"a route of that table without a row", false, true, nil, 0, 0, nil, true},
	} {
		if verdict := sightDaemonVerdict("GET /api/v2/issues", row.listed, row.never, row.held, row.calls, row.compared, row.gaps); (verdict != "") != row.fails {
			t.Errorf("%s: it says %q, want that it fails: %t", row.what, verdict, row.fails)
		}
	}
}

func TestTheWalkMissesNoRowThatOnlyItsFirstLookLacks(t *testing.T) {
	first := []sightMissing{{"planted06original", 1, 2}}
	for _, row := range []struct {
		what           string
		member, daemon sightCounts
		still, back    []string
	}{
		{"both are shown it", sightCounts{"planted06original": 2}, sightCounts{"planted06original": 2}, nil, []string{"planted06original (1 of 2)"}},
		{"the daemon is not shown it", sightCounts{"planted06original": 2}, sightCounts{"planted06original": 1}, []string{"planted06original (1 of 2)"}, nil},
		{"the member is no longer shown it", sightCounts{"planted06original": 1}, sightCounts{"planted06original": 1}, []string{"planted06original (1 of 2)"}, nil},
		{"the daemon is not shown another row", sightCounts{"planted06original": 2, "planted89claimed": 1}, sightCounts{"planted06original": 2},
			[]string{"planted89claimed (0 of 1)"}, []string{"planted06original (1 of 2)"}},
	} {
		still, back := sightStillMissing(first, row.member, row.daemon)
		if !slices.Equal(sightMissedText(still), row.still) || !slices.Equal(sightMissedText(back), row.back) {
			t.Errorf("%s: still missing %q and back %q, want %q and %q", row.what, sightMissedText(still), sightMissedText(back), row.still, row.back)
		}
	}
}

func TestANameOfTheWalkOutlivesItsRowOnlyWhereTheRouteEnded(t *testing.T) {
	t.Parallel()
	ended := sightEndedRoutes(t)
	const served, goneV1, goneV2, misspelt = "GET /api/v2/issues", "GET /api/v1/search/coverage", "GET /api/v2/merge-bot/tree-checks", "GET /api/v2/issue"
	gone, unknown := sightNamesOfNoRow([]string{served, goneV1, goneV2, misspelt}, ended, func(name string) bool { return name == served })
	if !slices.Equal(gone, []string{goneV1, goneV2}) || !slices.Equal(unknown, []string{misspelt}) {
		t.Errorf("of the names without a row %q ended and %q are unknown, want %q and %q", gone, unknown, []string{goneV1, goneV2}, []string{misspelt})
	}
}
