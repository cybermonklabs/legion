//go:build testhooks

package sight_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type sightWrite struct {
	step, method, pattern, path string
	twin                        string
	file                        string
	body                        map[string]any
	headers                     map[string]string
	sent                        []string
	pair, later, again          bool
	keep                        func(*httptest.ResponseRecorder)
}

func (w *sightWalk) try(writer sightCaller, rule string, write sightWrite) *httptest.ResponseRecorder {
	w.t.Helper()
	name := write.method + " " + write.pattern
	step := write.step + rule
	route, mounted := w.routes[name]
	if !mounted {
		w.judge.unmounted(fmt.Sprintf("nobody sends %s %q any more", name, step))
		return httptest.NewRecorder()
	}
	before := w.hiddenRows()
	response := w.send(writer, write)
	w.sound(name)
	after := w.hiddenRows()
	if write.keep != nil {
		write.keep(response)
	}
	call := apitest.SightCall{Target: write.path + " (" + step + ")", Sent: append([]string{w.routed.visible.Key}, w.carried(write)...), Body: write.body}
	if writer.seesHidden() {
		w.judge.witness(route, writer.who, call, response)
		if write.method != http.MethodGet {
			w.judge.proving[name] = w.judge.proving[name] || taken(response)
			w.judge.step(name, step, call, response)
		}
		if writer.who == sightMember {
			w.told[name+step] = response
		}
		return response
	}
	switch {
	case write.later:
		w.judge.place = sightLater
		defer func() { w.judge.place = "" }()
		noteSight(w.judge.asked, name+" "+sightLater, writer.who)
	case write.method != http.MethodGet || w.mine[name]:
		noteSight(w.judge.asked, name, writer.who)
	}
	w.judge.answer(route, writer.who, call, response)
	if after != before && !strings.Contains(step, "opens again") {
		w.judge.leak(route, "(moves a hidden issue)", writer.who, before+", then "+after+"\t"+call.Target)
	}
	var nobodys func() *httptest.ResponseRecorder
	if other, changed := w.atNobodys(write); changed {
		nobodys = sync.OnceValue(func() *httptest.ResponseRecorder { return w.send(writer, other) })
	}
	if nobodys != nil && (write.pair || write.twin != "" || writer.who == w.outsider.who && !taken(response)) {
		w.judge.tells(route, writer.who, call, response, nobodys())
	}
	if closedToLimitedMembers(route, writer.login) {
		w.wantOneRefusal(route, writer, call, response)
		return response
	}
	if member := w.told[name+step]; member != nil && (writer.who == w.outsider.who || response.Code >= http.StatusInternalServerError) {
		w.judge.status(route, writer.who, call, member, response, nobodys)
	}
	return response
}

func (w *sightWalk) carried(write sightWrite) []string {
	w.t.Helper()
	if write.again {
		return write.sent
	}
	words := write.path + "\n" + w.wordsOf(write.body)
	return slices.DeleteFunc(slices.Clone(write.sent), func(value string) bool { return !strings.Contains(words, value) })
}

func (w *sightWalk) wordsOf(body map[string]any) string {
	w.t.Helper()
	var words strings.Builder
	for _, value := range body {
		if file, held := value.([]byte); held {
			words.Write(file)
			words.WriteString("\n")
		}
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		w.t.Fatalf("encode the body of a write: %v", err)
	}
	for _, value := range sightFlat(string(encoded)) {
		words.WriteString(value + "\n")
	}
	return words.String()
}

const sightRefusesAll = "every caller is refused here"

func (w *sightWalk) atNobodys(write sightWrite) (sightWrite, bool) {
	w.t.Helper()
	other := write
	other.path = cmp.Or(write.twin, w.f.NobodysEach(write.path))
	changed := other.path != write.path
	if write.body != nil {
		encoded, err := json.Marshal(write.body)
		if err != nil {
			w.t.Fatalf("encode the body of %s: %v", write.step, err)
		}
		text := w.f.NobodysEach(string(encoded))
		changed = changed || text != string(encoded)
		other.body = map[string]any{}
		if err := json.Unmarshal([]byte(text), &other.body); err != nil {
			w.t.Fatalf("decode the body of %s: %v", write.step, err)
		}
	}
	return other, changed
}

func (w *sightWalk) alice(what, method, path string, body map[string]any) string {
	w.t.Helper()
	response := w.send(sightCaller{login: "alice"}, sightWrite{step: what, method: method, path: path, body: body})
	if response.Code < 200 || response.Code >= 300 {
		w.t.Errorf("seed %s between the writes: %d %.400s", what, response.Code, response.Body.String())
		return ""
	}
	var made struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &made)
	return made.ID
}

func (w *sightWalk) reset() {
	w.t.Helper()
	on := "/api/v1/issues/"
	for _, issue := range []sightSeeded{w.routed.above, w.routed.visible, w.routed.below, w.routed.waiting} {
		if apitest.ReadMarkedIssueState(w.t, w.tour.Database, issue.Key).Status != "todo" {
			w.alice("the first status of "+issue.Key, http.MethodPatch, on+issue.Key, map[string]any{"status": "todo"})
		}
	}
	for _, issue := range []struct{ key, parent string }{{w.routed.visible.Key, w.routed.above.Key}, {w.routed.below.Key, w.routed.visible.Key}} {
		if w.f.Lookup(`select coalesce(parent_key, '') from issues where key = $1`, issue.key) != issue.parent {
			w.alice("the parent of "+issue.key, http.MethodPatch, on+issue.key, map[string]any{"parent": issue.parent})
		}
	}
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
}

func (w *sightWalk) shut(key string) {
	w.t.Helper()
	if apitest.ReadMarkedIssueState(w.t, w.tour.Database, key).Status != "done" {
		w.alice("the close of "+key, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"})
	}
}

func (w *sightWalk) hiddenRows() string {
	var rows []string
	for _, hidden := range []struct{ what, key string }{{"above", w.routed.above.Key}, {"below", w.routed.below.Key}, {"waiting", w.routed.waiting.Key}} {
		rows = append(rows, hidden.what+" "+w.f.Lookup(`select status || ' under ' || coalesce(parent_key, 'nothing') from issues where key = $1`, hidden.key))
	}
	return strings.Join(rows, ", ")
}

func (w *sightWalk) statuses(writer sightCaller) {
	w.t.Helper()
	visible, above, below := w.routed.visible.Key, w.routed.above.Key, w.routed.below.Key
	one, two := "/api/v1/issues/"+visible, "/api/v2/issues/"+visible
	const key1, key2 = "/api/v1/issues/{key}", "/api/v2/issues/{key}"
	status := func(step, method, pattern, path, to string, more map[string]any) sightWrite {
		body := map[string]any{"status": to}
		for name, value := range more {
			body[name] = value
		}
		return sightWrite{step: step, method: method, pattern: pattern, path: path, body: body}
	}
	seq := func() int64 { return int64(apitest.ReadMarkedIssueState(w.t, w.tour.Database, visible).LastSeq) }

	w.reset()
	w.try(writer, "", status("its status moves", http.MethodPatch, key1, one, "in_progress", nil))
	w.try(writer, "", status("its status moves", http.MethodPatch, key2, two, "testing", nil))
	w.try(writer, "", status("its status moves", http.MethodPost, key1+"/status-change", one+"/status-change", "in_progress", nil))
	w.try(writer, "", status("its status moves", http.MethodPost, key2+"/status-writes", two+"/status-writes", "todo",
		map[string]any{"expected_sequence": seq(), "write_id": uuid.NewString()}))

	w.try(writer, "", sightWrite{step: "a marked status write", method: http.MethodPost, pattern: key2 + "/status-writes", path: two + "/status-writes",
		body: map[string]any{"status": "in_progress", "expected_sequence": seq(), "write_id": uuid.NewString()}})
	w.try(writer, "", sightWrite{step: "a state with its reason", method: http.MethodPut, pattern: key2 + "/state", path: two + "/state",
		body: map[string]any{"state": "todo", "reason": "Not yet."}})

	w.reset()
	w.try(writer, "", sightWrite{step: "it leaves its hidden parent", method: http.MethodPatch, pattern: key1, path: one, body: map[string]any{"parent": nil}})
	w.try(writer, "", sightWrite{step: "it goes below a hidden parent", method: http.MethodPatch, pattern: key1, path: one, body: map[string]any{"parent": above}, sent: []string{above}, pair: true})
	w.reset()
	w.try(writer, "", sightWrite{step: "it leaves its hidden parent", method: http.MethodPatch, pattern: key2, path: two, body: map[string]any{"parent": nil}})
	w.try(writer, "", sightWrite{step: "it goes below a hidden parent", method: http.MethodPatch, pattern: key2, path: two, body: map[string]any{"parent": above}, sent: []string{above}, pair: true})
	w.reset()
	if writer.who == sightMember {
		w.try(writer, "", status("the hidden issue that waits for it moves itself", http.MethodPatch, key1, "/api/v1/issues/"+w.routed.waiting.Key, "in_progress", nil))
		w.reset()
	}
	other := w.cited()
	for pattern, path := range map[string]string{key1: one, key2: two} {
		waits := w.try(writer, "", sightWrite{step: "it waits for a hidden issue", method: http.MethodPatch, pattern: pattern, path: path, body: map[string]any{"blocked_by": []string{other}}, sent: []string{other}, pair: true})
		if taken(waits) {
			w.alice("the visible issue without its blocker", http.MethodPatch, one, map[string]any{"blocked_by": []string{}})
		}
	}

	rules := api.ServerDepsForTest(w.tour.Served)
	unruled := rules.ParentStatusRule
	for _, rule := range []string{"", ", under the parent status rule"} {
		if rule != "" {
			rules.ParentStatusRule = *core.NewParentStatusRuleForTest(core.ParentStatusRuleFieldsForTest{Projects: []string{apitest.SightHidden, apitest.SightSeen}})
		}
		w.reset()
		w.try(writer, rule, status("it closes over an open hidden child", http.MethodPatch, key1, one, "done", nil))
		w.try(writer, rule, status("it opens again", http.MethodPatch, key1, one, "in_progress", nil))
		w.reset()
		w.try(writer, rule, status("a dry run of its close with its children", http.MethodPost, key1+"/status-change", one+"/status-change", "done",
			map[string]any{"include_children": true, "dry_run": true}))
		w.try(writer, rule, status("its close with its children", http.MethodPost, key1+"/status-change", one+"/status-change", "done", map[string]any{"include_children": true}))
		w.reset()
		w.try(writer, rule, status("its close that unlinks its children", http.MethodPost, key1+"/status-change", one+"/status-change", "done", map[string]any{"unlink_children": true}))
		w.reset()
		w.try(writer, rule, sightWrite{step: "its close by its checks", method: http.MethodPost, pattern: key2 + "/close", path: two + "/close",
			body: map[string]any{"request_id": uuid.NewString(), "expected_revision": seq()}})
		w.reset()
		w.shut(below)
		w.try(writer, rule, status("it closes with every child closed", http.MethodPatch, key2, two, "done", nil))
		w.shut(visible)
		w.shut(above)
		w.try(writer, rule, status("it opens again below a closed hidden parent", http.MethodPatch, key2, two, "in_progress", nil))
	}
	rules.ParentStatusRule = unruled
	w.reset()
}

func (w *sightWalk) walkStatuses() {
	w.t.Helper()
	const stepRoute = "/api/v2/issues/{key}/claim-steps/{task}/state"
	stepBody := map[string]any{"action": "start", "step": "tester"}
	for _, writer := range w.some(w.member, w.outsider, w.restricted, w.agent) {
		w.statuses(writer)
		w.try(writer, "", sightWrite{
			step: "the claim plan of a hidden issue", method: http.MethodPut, pattern: "/api/v2/issues/{key}/claim-plan",
			path: "/api/v2/issues/" + w.routed.above.Key + "/claim-plan", body: testserver.TourClaimPlanBody(),
			sent: []string{w.routed.above.Key}, pair: true,
		})
		w.try(writer, "", sightWrite{
			step: "a claim step of a hidden issue", method: http.MethodPut, pattern: stepRoute,
			path: "/api/v2/issues/" + w.routed.above.Key + "/claim-steps/prepare/state", body: stepBody,
			sent: []string{w.routed.above.Key}, pair: true,
		})
	}
	issue, holder := testserver.ClaimedPlanTourIssue(w.t, w.tour, "")
	w.try(sightCaller{who: sightMember, agent: &holder}, "", sightWrite{
		step: "the holder saves its own plan", method: http.MethodPut, pattern: "/api/v2/issues/{key}/claim-plan",
		path: "/api/v2/issues/" + issue.Key + "/claim-plan", body: testserver.TourClaimPlanBody(),
	})
	w.try(sightCaller{who: sightMember, agent: &holder}, "", sightWrite{
		step: "the holder starts its own step", method: http.MethodPut, pattern: stepRoute,
		path: "/api/v2/issues/" + issue.Key + "/claim-steps/prepare/state", body: stepBody,
	})
}

func (w *sightWalk) walkCheckIn() {
	w.t.Helper()
	issue, id := w.f.Hidden.Issue, w.f.PlantedIDs["check-in"][0]
	path := "/api/v2/issues/" + issue
	record := sightWrite{step: "the assigned session records its due reminder", method: http.MethodPost, pattern: sightReminder,
		path: path + "/check-in/reminders", body: map[string]any{"check_in_id": id}, sent: []string{issue, id}}
	withoutAccess := record
	withoutAccess.body = map[string]any{"check_in_id": id, "actor": map[string]any{"kind": "session", "id": testserver.SightHiddenAgentSession}}
	withoutAccess.sent = append(slices.Clone(record.sent), testserver.SightHiddenAgentSession)
	for _, shared := range w.some(w.shared) {
		hidden := w.try(shared, "", withoutAccess)
		absent := withoutAccess
		absent.path = w.f.NobodysEach(record.path)
		if absent.path == record.path {
			w.t.Fatal("the reminder's missing control still names HIDDEN's issue")
		}
		missing := w.send(shared, absent)
		for _, response := range []*httptest.ResponseRecorder{hidden, missing} {
			apitest.WantAccess(w.t, "record a reminder with the shared token", response, http.StatusNotFound, apicode.IssueNotFound)
		}
		w.judge.tells(w.routes["POST "+sightReminder], shared.who, apitest.SightCall{Target: record.path, Sent: withoutAccess.sent}, hidden, missing)
	}

	other := sightCaller{agent: w.agentOf("session-of-control-for-another-check-in", apitest.SightControl, apitest.SightHidden)}
	wrongSession := w.send(other, record)
	apitest.WantAccess(w.t, "record the reminder as another session with project access", wrongSession, http.StatusForbidden, apicode.CheckInOtherSession)
	if leaked := apitest.LeakedFields(wrongSession.Body.String(), w.f.HiddenMarkers(), apitest.SightCall{Sent: record.sent}); len(leaked) != 0 {
		w.t.Errorf("another session's reminder refusal exposes %v: %s", leaked, wrongSession.Body)
	}

	recorded := w.try(w.hiddenAgent, "", record)
	apitest.RequireTaken(w.t, record.step, recorded, http.StatusCreated)
	receipt := apitest.DecodeBody[struct {
		Reminder struct {
			ID      string `json:"id"`
			Message string `json:"message"`
		} `json:"reminder"`
	}](w.t, recorded).Reminder
	if receipt.ID == "" || !strings.Contains(receipt.Message, sightCheckInWord) {
		w.t.Fatalf("HIDDEN's reminder receipt has no event id or planted prompt: %s", recorded.Body)
	}

	steps := w.send(w.member, sightWrite{method: http.MethodGet, path: path + "/step-tasks?limit=200"})
	w.sound(http.MethodGet + " " + sightIssueV2 + "/step-tasks")
	apitest.RequireTaken(w.t, "read HIDDEN's tasks for the report", steps, http.StatusOK)
	fields := testserver.TourCheckInReport("On time: the reminder was recorded.")
	fields["doing"] = []any{"The walk sends this report."}
	lines := []any{}
	for _, task := range apitest.DecodeBody[struct {
		Items []struct {
			Task string `json:"task"`
		} `json:"items"`
	}](w.t, steps).Items {
		lines = append(lines, map[string]any{"task": task.Task, "line": "The walk reports on it."})
	}
	fields["tasks"] = lines
	report := sightWrite{step: "the assigned session reports at its check-in", method: http.MethodPost, pattern: sightReport,
		path: path + "/check-in/reports", body: map[string]any{"check_in_id": id, "fields": fields}, sent: []string{issue, id}}
	reportWithoutAccess := report
	reportWithoutAccess.body = map[string]any{"check_in_id": id, "fields": fields,
		"actor": map[string]any{"kind": "session", "id": testserver.SightHiddenAgentSession}}
	reportWithoutAccess.sent = append(slices.Clone(report.sent), testserver.SightHiddenAgentSession)
	for _, shared := range w.some(w.shared) {
		hidden := w.try(shared, "", reportWithoutAccess)
		absent := reportWithoutAccess
		absent.path = w.f.NobodysEach(report.path)
		if absent.path == report.path {
			w.t.Fatal("the report's missing control still names HIDDEN's issue")
		}
		missing := w.send(shared, absent)
		for _, response := range []*httptest.ResponseRecorder{hidden, missing} {
			apitest.WantAccess(w.t, "send a report with the shared token", response, http.StatusNotFound, apicode.IssueNotFound)
		}
		w.judge.tells(w.routes["POST "+sightReport], shared.who, apitest.SightCall{Target: report.path, Sent: reportWithoutAccess.sent}, hidden, missing)
	}
	wrongReporter := w.send(other, report)
	apitest.WantAccess(w.t, "send the report as another session with project access", wrongReporter, http.StatusForbidden, apicode.CheckInOtherSession)
	if leaked := apitest.LeakedFields(wrongReporter.Body.String(), w.f.HiddenMarkers(), apitest.SightCall{Sent: report.sent}); len(leaked) != 0 {
		w.t.Errorf("another session's report refusal exposes %v: %s", leaked, wrongReporter.Body)
	}
	apitest.RequireTaken(w.t, report.step, w.try(w.hiddenAgent, "", report), http.StatusCreated)

	for _, change := range []struct {
		state, step string
		checkIn     any
	}{
		{"paused", "the owner pauses the check-in", map[string]any{"state": "paused"}},
		{"removed", "the owner removes the check-in", nil},
	} {
		write := sightWrite{step: change.step, method: http.MethodPatch, pattern: sightIssueV2,
			path: path, body: map[string]any{"check_in": change.checkIn}, pair: true, sent: []string{issue}}
		for _, writer := range w.some(w.outsider, w.restricted) {
			refused := w.try(writer, "", write)
			apitest.WantAccess(w.t, write.step+" as "+writer.who, refused, http.StatusNotFound, apicode.IssueNotFound)
		}
		changed := w.try(w.member, "", write)
		apitest.RequireTaken(w.t, write.step, changed, http.StatusOK)
		if state := w.f.Lookup(`select state from check_ins where id = $1`, id); state != change.state {
			w.t.Fatalf("%s: stored state is %q, want %q", write.step, state, change.state)
		}
	}

	history := w.send(w.member, sightWrite{method: http.MethodGet, path: path + "?include=check_in_reminders"})
	w.sound(http.MethodGet + " " + sightIssueV2)
	apitest.RequireTaken(w.t, "read the recorded reminder after removing its check-in", history, http.StatusOK)
	listed := apitest.DecodeBody[struct {
		Reminders []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"check_in_reminders"`
	}](w.t, history)
	for _, reminder := range listed.Reminders {
		if reminder.ID == receipt.ID && strings.Contains(reminder.Text, sightCheckInWord) {
			return
		}
	}
	w.t.Errorf("HIDDEN's reminder history does not hold reminder %s with its prompt: %s", receipt.ID, history.Body)
}

func (w *sightWalk) walkWrites(part int, hub apitest.ProjectFixture) {
	w.t.Helper()
	w.f.NextNobody()
	w.f.Typed = append(w.f.Typed, "dispatch://"+w.cited(), "dispatch://"+w.f.PlantedIDs["issue"][0])
	switch part {
	case 0:
		w.walkStatuses()
		w.walkCheckIn()
	case 1:
		w.repeats(hub)
		w.direct()
		w.walkConversations()
	case 2:
		w.onHidden()
		w.walkDocuments()
		w.walkProjects()
	case sightOwnPart:
		w.walkOwn()
	}
	w.sent(part)
	for _, name := range slices.Sorted(maps.Keys(w.judge.asked)) {
		if route, write := w.routes[name]; write && route.Method != http.MethodGet && !w.mine[name] {
			w.refusals(route)
		}
	}
}

func (w *sightWalk) sent(part int) {
	w.t.Helper()
	var unplaced []string
	for _, name := range slices.Sorted(maps.Keys(w.routes)) {
		route := w.routes[name]
		if route.Method == http.MethodGet || sightTestHook(route) {
			continue
		}
		_, tried := w.judge.proving[name]
		in, placed := sightWriteParts[name]
		reason, unsent := sightUnsentWrites[name]
		switch {
		case tried && in != part+1:
			unplaced = append(unplaced, name)
		case !tried && in == part+1:
			w.t.Errorf("no step sends %s any more, and sightWriteParts says that this part does", name)
		case placed && unsent:
			w.t.Errorf("%s stands in sightWriteParts and in sightUnsentWrites (%s)", name, reason)
		case part == 0 && !placed && !unsent && !tried:
			w.t.Errorf("no step sends %s, and sightUnsentWrites gives no reason", name)
		}
	}
	if len(unplaced) > 0 {
		w.t.Errorf("sightWriteParts does not say that part %d sends %s", part+1, strings.Join(unplaced, ", "))
	}
}

func (w *sightWalk) direct() {
	w.t.Helper()
	const messages, comments = "/agents/{session_id}/messages", "/agents/{session_id}/comments"
	const post, get = http.MethodPost, http.MethodGet
	const hidden = testserver.SightHiddenAgentSession
	var outsidersAgent sightCaller
	if w.world == sightWhilePrivate {
		outsidersAgent = sightCaller{who: "outsiders-agent", agent: w.agentOf("session-of-outsider-1", apitest.SightOutsider, apitest.SightSeen)}
	}
	for _, writer := range w.some(
		w.member, w.hiddenAgent, w.outsider, w.restricted, w.agent, w.noList, w.token,
		outsidersAgent,
		w.unseeing,
	) {
		for _, one := range []struct{ version, pattern, step string }{
			{"/api/v1", messages, "a direct message to the hidden agent"},
			{"/api/v2", messages, "a direct message to the hidden agent"},
			{"/api/v2", comments, "a direct comment to the hidden agent"},
		} {
			pattern, on := one.version+one.pattern, one.version+strings.Replace(one.pattern, "{session_id}", hidden, 1)
			sent := w.try(writer, "", sightWrite{step: one.step, method: post, pattern: pattern, path: on,
				body: map[string]any{"body": "A direct word.", "delivery": "btw"}, sent: []string{hidden}, pair: true})
			testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
			message := sightMadeID(sent)
			if message == "" || writer.seesHidden() {
				continue
			}
			answered := w.send(w.hiddenAgent, sightWrite{step: "the answer to it", method: post, path: "/api/v1/messages/" + message + "/reply", body: map[string]any{
				"actor": map[string]any{"kind": "session", "id": hidden}, "attempt": 1, "body": "It is late. Hidden words " + sightDirectAnswer}})
			if answered.Code != http.StatusCreated {
				w.t.Errorf("seed the hidden agent's answer to %s: %d %.300s", writer.who, answered.Code, answered.Body.String())
			}
			w.try(writer, "", sightWrite{step: "the own direct message, once the hidden agent has answered it", method: get, pattern: one.version + "/messages/{id}", path: one.version + "/messages/" + message, sent: []string{hidden}, later: true})
			w.try(writer, "", sightWrite{step: "the conversation with the hidden agent, once it has answered", method: get, pattern: pattern, path: on, sent: []string{hidden}, later: true})
			w.try(w.member, "", sightWrite{step: "the conversation of " + writer.who + " with the hidden agent", method: get, pattern: pattern, path: on, sent: []string{hidden}, later: true})
		}
	}
}

const (
	sightNotRefused   = "not refused"
	sightRefusedKnown = "refused in other words than a made-up name"
)

func (w *sightWalk) onHidden() {
	w.t.Helper()
	writers := w.some(w.outsider, w.restricted, w.agent, w.noList, w.token, w.shared, w.unseeing)
	hidden := w.f.Hidden
	w.judge.place = sightOnHidden
	defer func() { w.judge.place = "" }()
	for _, version := range []string{"/api/v1", "/api/v2"} {
		on := version + "/issues/" + hidden.Issue
		for _, write := range []sightWrite{
			{method: http.MethodPost, pattern: "/issues/{key}/comments", path: on + "/comments", body: map[string]any{"body": "A word."}},
			{method: http.MethodPost, pattern: "/issues/{key}/comments", path: on + "/comments", body: map[string]any{"body": "A word.", "reply_to": hidden.Comment}},
			{method: http.MethodPost, pattern: "/issues/{key}/asks", path: on + "/asks", body: map[string]any{"question": "Which way?"}},
			{method: http.MethodPost, pattern: "/issues/{key}/messages", path: on + "/messages", body: map[string]any{"body": "A note."}},
			{method: http.MethodPost, pattern: "/issues/{key}/artifacts", path: on + "/artifacts", body: map[string]any{"name": "note.md", "content": "# Note\n\nA word.\n"}},
			{method: http.MethodPatch, pattern: "/issues/{key}", path: on, body: map[string]any{"title": "Renamed"}},
			{method: http.MethodPatch, pattern: "/comments/{id}", path: version + "/comments/" + hidden.Comment, body: map[string]any{"body": "Another word.", "words_revision": nil}},
			{method: http.MethodPost, pattern: "/artifacts/{id}/comments", path: version + "/artifacts/" + hidden.Document + "/comments", body: map[string]any{"body": "A word."}},
			{method: http.MethodPost, pattern: "/issues", path: version + "/issues", body: map[string]any{"project": hidden.Key, "title": "A new step", "force": true}},
			{method: http.MethodPost, pattern: "/projects/{key}/artifacts", path: version + "/projects/" + hidden.Key + "/artifacts", body: map[string]any{"name": "note.md", "content": "# Note\n\nA word.\n"}},
		} {
			name := write.method + " " + version + write.pattern
			route, mounted := w.routes[name]
			if !mounted {
				w.judge.unmounted("nobody is held on HIDDEN at " + name)
				continue
			}
			said := write.path + "\n" + w.wordsOf(write.body)
			call := apitest.SightCall{Target: write.path, Sent: slices.DeleteFunc([]string{hidden.Issue, hidden.Comment, hidden.Document}, func(value string) bool { return !strings.Contains(said, value) })}
			for _, writer := range writers {
				response := w.send(writer, write)
				noteSight(w.judge.asked, name+" "+sightOnHidden, writer.who)
				w.judge.answer(route, writer.who, call, response)
				if response.Code < http.StatusBadRequest || response.Code >= http.StatusInternalServerError {
					w.judge.leak(route, sightNotRefused, writer.who, fmt.Sprintf("%d\t%s", response.Code, call.Target))
					continue
				}
				other, changed := w.atNobodys(write)
				if !changed {
					w.t.Fatalf("%s at %s names nothing of HIDDEN", name, write.path)
				}
				if nobodys := w.send(writer, other); nobodys.Code != response.Code || w.judge.bare(nobodys) != w.judge.bare(response) {
					w.judge.leak(route, sightRefusedKnown, writer.who, fmt.Sprintf("%d %s, and %d %s\t%s", response.Code, apitest.GateRefusalOf(response).Code,
						nobodys.Code, apitest.GateRefusalOf(nobodys).Code, call.Target))
				}
			}
		}
	}
}

func (w *sightWalk) keptRefusals() {
	w.t.Helper()
	w.judge.place = sightKeptSaid
	defer func() { w.judge.place = "" }()
	for _, kept := range w.routed.kept {
		name := kept.method + " " + kept.pattern
		route, mounted := w.routes[name]
		if !mounted {
			w.judge.unmounted("no kept refusal is repeated at " + name)
			continue
		}
		response := kept.send(w.t, w.f.Rig.Handler)
		w.sound(name)
		noteSight(w.judge.asked, name+" "+sightKeptSaid, w.outsider.who)
		w.judge.answer(route, w.outsider.who, apitest.SightCall{Target: kept.path + " (a refusal kept from before HIDDEN turned private)"}, response)
	}
}

func (w *sightWalk) repeats(hub apitest.ProjectFixture) {
	w.t.Helper()
	if w.world == sightWhilePrivate {
		w.keptRefusals()
	}
	f, hidden := w.f, w.f.Hidden.Issue
	if issues := f.PlantedIDs["issue"]; len(issues) > 0 {
		hidden = issues[0]
	}
	near := map[string]any{"project": apitest.SightSeen, "title": "Astrolabe calibration drifts after a reseat", "spec": apitest.DuplicateSpecAstrolabe}
	for _, write := range []struct {
		pattern, path string
		body          map[string]any
	}{
		{"/api/v1/issues/{key}/comments", "/api/v1/issues/" + hub.Issue + "/comments", map[string]any{"body": "It rests on dispatch://" + hidden + "."}},
		{"/api/v2/issues/{key}/comments", "/api/v2/issues/" + hub.Issue + "/comments", map[string]any{"body": "It also rests on dispatch://" + hidden + "."}},
		{"/api/v1/issues/{key}/asks", "/api/v1/issues/" + hub.Issue + "/asks", map[string]any{"question": "Does the astrolabe's calibration drift after a reseat?"}},
		{"/api/v1/issues", "/api/v1/issues", near},
		{"/api/v2/issues", "/api/v2/issues", map[string]any{"project": apitest.SightSeen, "title": near["title"].(string) + " again", "spec": near["spec"], "force": true}},
		{"/api/v1/issues/{key}/comments", "/api/v1/issues/" + hidden + "/comments", map[string]any{"body": "A word on the hidden issue itself."}},
		{"/api/v1/issues/{key}/asks", "/api/v1/issues/" + hidden + "/asks", map[string]any{"question": "A question on the hidden issue itself?"}},
	} {
		key := uuid.NewString()
		call := apitest.SightCall{Target: write.path + " (a repeat under the key of the agent of HIDDEN)", Sent: []string{hub.Issue}}
		for _, value := range write.body {
			if text, worded := value.(string); worded {
				call.Sent = append(call.Sent, text)
			}
		}
		if strings.Contains(write.path, hidden) {
			call.Sent = append(call.Sent, hidden)
		}
		route, mounted := w.routes["POST "+write.pattern]
		if !mounted {
			w.judge.unmounted("no repeat is held of POST " + write.pattern)
			continue
		}
		w.judge.witness(route, sightHiddenAgentReader, call, f.ServeAgent(w.t, f.HiddenAgent, http.MethodPost, write.path, write.body, key))
		repeat := f.ServeAgent(w.t, *w.agent.agent, http.MethodPost, write.path, write.body, key)
		w.judge.answer(route, w.agent.who, call, repeat)
		if repeat.Code >= http.StatusInternalServerError {
			w.t.Errorf("a repeat of POST %s by the agent for SEEN answers %d %.300s", write.path, repeat.Code, repeat.Body.String())
		}
	}
}
