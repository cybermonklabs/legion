//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/roleresolution"
)

type sightRoleHolders struct {
	roleresolution.Windows
	f *testserver.SightFixture
}

func (h sightRoleHolders) RoleClaim(_ context.Context, role string) (roleresolution.RoleClaim, error) {
	holder, _ := h.f.RoleHolders.Load(role)
	session, _ := holder.(string)
	return roleresolution.RoleClaim{HolderSessionID: session, ClaimedAt: time.Now().UnixMilli()}, nil
}

func (h sightRoleHolders) Holder(_ context.Context, session string) (roleresolution.SessionEntry, error) {
	return roleresolution.SessionEntry{SessionID: session, UpdatedAt: time.Now().UnixMilli(), Capabilities: []string{"aside", "btw", "steer"}}, nil
}

func (h sightRoleHolders) LastSeen(string) int64 { return time.Now().UnixMilli() }

func nameSightRecipients(tour *testserver.RouteTour, f *testserver.SightFixture) {
	holders := sightRoleHolders{f: f}
	deps := outbox.Deps{Store: tour.Database, RoleClaims: holders, Sessions: holders}
	api.ServerDepsForTest(tour.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, deps, ids)
	}
}

type sightRouted struct{ above, visible, below, waiting sightSeeded }

func (p sightPlanter) hiddenSession(session string, topics ...string) {
	p.t.Helper()
	p.exec("the place of "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, apitest.SightHidden)
	if len(topics) > 0 {
		p.tour.Listener.Mu.Lock()
		p.tour.Listener.Interests[session] = topics
		p.tour.Listener.Mu.Unlock()
	}
}

func (p sightPlanter) routeTo(issue sightSeeded, word, what string) {
	p.t.Helper()
	if issue.Key == "" {
		return
	}
	role, holder, follower := "legion-hidden-"+word+"role", "session-"+word+"holder", "session-"+word+"follower"
	p.f.Plant(word+"role", "the role that is the route of "+what, issue.Key)
	p.f.Plant(word+"holder", "the session that holds that role", issue.Key)
	p.f.Plant(word+"follower", "a session that follows "+what, issue.Key)
	p.f.RoleHolders.Store(role, holder)
	p.hiddenSession(holder)
	p.hiddenSession(follower, contracts.DispatchIssueSubject(apitest.SightHidden, issue.Key, ">"))
	p.wrote("the route of "+what, p.as("alice", http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]any{"route": "role:" + role}), http.StatusOK, word+"role", word+"holder")
}

func (p sightPlanter) plantRouted() (routed sightRouted) {
	p.t.Helper()
	routed.above = p.inHidden("planted100title", "a hidden issue above a visible one, with a role as its route", map[string]any{})
	routed.visible = p.issue("the visible issue below it", nil, map[string]any{"project": apitest.SightSeen, "title": "A visible issue whose status moves",
		"spec": "# Spec\n\nA visible passage.\n", "parent": routed.above.Key})
	if routed.above.Key == "" || routed.visible.Key == "" {
		return routed
	}
	routed.below = p.inHidden("planted101title", "a hidden issue below that visible one", map[string]any{"parent": routed.visible.Key})
	routed.waiting = p.inHidden("planted102title", "a hidden issue that waits for that visible one", map[string]any{"blocked_by": []string{routed.visible.Key}})
	p.routeTo(routed.above, "planted100parent", "the hidden issue above the visible "+routed.visible.Key)
	p.routeTo(routed.below, "planted101child", "the hidden issue below the visible "+routed.visible.Key)
	p.routeTo(routed.waiting, "planted102waiting", "the hidden issue that waits for the visible "+routed.visible.Key)
	p.f.Plant("planted103askfollower", "a session of HIDDEN that follows a question on the visible issue", routed.visible.Key)
	p.hiddenSession("session-planted103askfollower")
	p.f.Plant("planted104visiblefollower", "a session of HIDDEN that follows the visible issue itself", routed.visible.Key)
	p.hiddenSession("session-planted104visiblefollower", contracts.DispatchIssueSubject(apitest.SightSeen, routed.visible.Key, ">"))
	return routed
}

type sightWriter struct {
	who, login string
	agent      *testserver.TourCaller
}

type sightWrite struct {
	step, method, pattern, path string
	body                        map[string]any
	keep                        func(*httptest.ResponseRecorder)
}

type sightWriteWalk struct {
	t                *testing.T
	f                *testserver.SightFixture
	tour             *testserver.RouteTour
	routed           sightRouted
	routes           map[string]core.ApiRouteForTest
	planted, markers []string
	checkLeaks       func(core.ApiRouteForTest, apitest.SightCall, string, *httptest.ResponseRecorder)
	told             map[string][]string
}

func (w *sightWriteWalk) send(writer sightWriter, write sightWrite) *httptest.ResponseRecorder {
	w.t.Helper()
	var request *http.Request
	if writer.agent != nil {
		var body any
		if write.body != nil {
			body = write.body
		}
		request = writer.agent.Broker.Presenting(w.t, write.method, write.path, writer.agent.Token, body)
	} else {
		body := ""
		if write.body != nil {
			encoded, err := json.Marshal(write.body)
			if err != nil {
				w.t.Fatalf("encode the body of %s: %v", write.step, err)
			}
			body = string(encoded)
		}
		request = httptest.NewRequest(write.method, write.path, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-Dispatch-User", writer.login)
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	request.Header.Set("Prefer", core.RecipientPreference)
	response := httptest.NewRecorder()
	w.f.Rig.Handler.ServeHTTP(response, request)
	return response
}

func (w *sightWriteWalk) alice(what, method, path string, body map[string]any) string {
	w.t.Helper()
	response := w.send(sightWriter{login: "alice"}, sightWrite{step: what, method: method, path: path, body: body})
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

func (w *sightWriteWalk) reset() {
	w.t.Helper()
	on := "/api/v1/issues/"
	for _, issue := range []sightSeeded{w.routed.above, w.routed.visible, w.routed.below, w.routed.waiting} {
		w.alice("the first status of "+issue.Key, http.MethodPatch, on+issue.Key, map[string]any{"status": "todo"})
	}
	w.alice("the parent of the visible issue", http.MethodPatch, on+w.routed.visible.Key, map[string]any{"parent": w.routed.above.Key})
	w.alice("the parent of the issue below", http.MethodPatch, on+w.routed.below.Key, map[string]any{"parent": w.routed.visible.Key})
	w.alice("the blocker of the waiting issue", http.MethodPatch, on+w.routed.waiting.Key, map[string]any{"blocked_by": []string{w.routed.visible.Key}})
	testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
}

func (w *sightWriteWalk) shut(key string) {
	w.t.Helper()
	if apitest.ReadMarkedIssueState(w.t, w.tour.Database, key).Status != "done" {
		w.alice("the close of "+key, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"})
	}
}

func recipientsOf(body string) (string, bool) {
	var answer struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}
	if json.Unmarshal([]byte(body), &answer) != nil || answer.Recipients == nil {
		return "no write_recipients", false
	}
	var items []string
	for _, item := range answer.Recipients.Items {
		text := item.Kind + ":" + item.ID
		if item.SessionID != nil {
			text += "=" + *item.SessionID
		}
		items = append(items, text)
	}
	return fmt.Sprintf("known %t: %s", answer.Recipients.Known, strings.Join(items, " ")), true
}

func (w *sightWriteWalk) hiddenRows() string {
	var rows []string
	for _, hidden := range []struct{ what, key string }{{"above", w.routed.above.Key}, {"below", w.routed.below.Key}, {"waiting", w.routed.waiting.Key}} {
		rows = append(rows, hidden.what+" "+w.f.Lookup(`select status || ' under ' || coalesce(parent_key, 'nothing') from issues where key = $1`, hidden.key))
	}
	return strings.Join(rows, ", ")
}

func (w *sightWriteWalk) try(writer sightWriter, rule string, write sightWrite) {
	w.t.Helper()
	name := write.method + " " + write.pattern
	step := write.step + rule
	route, mounted := w.routes[name]
	if !mounted {
		fmt.Printf("NO_ROUTE %s | %s\n", name, step)
		return
	}
	before := w.hiddenRows()
	response := w.send(writer, write)
	w.f.NoteWrite(route, writer.who, "SEEN", response.Code)
	if after := w.hiddenRows(); after != before {
		fmt.Printf("MOVES %s %s | %s | %d | %s | then %s\n", writer.who, name, step, response.Code, before, after)
	}
	if write.keep != nil {
		write.keep(response)
	}
	call := apitest.SightCall{Target: write.path + " (" + step + ")", Sent: []string{w.routed.visible.Key}}
	recipients, _ := recipientsOf(response.Body.String())
	fmt.Printf("RECIPIENTS %s %s | %s | %d | %s\n", writer.who, name, step, response.Code, recipients)
	held := apitest.HeldMarkers(w.markers, call, response.Body.String())
	words := slices.DeleteFunc(slices.Clone(held), func(marker string) bool { return !slices.Contains(w.planted, marker) })
	slices.Sort(words)
	if writer.login == apitest.SightControl && writer.agent == nil {
		if len(words) == 0 {
			words = held
		}
		w.told[name+step] = words
		fmt.Printf("SEES %s | %s | %d | %s\n", name, step, response.Code, strings.Join(words, " "))
		return
	}
	if writer.who == "agent-of-HIDDEN" {
		fmt.Printf("SEES agent-of-HIDDEN %s | %s | %d | %s\n", name, step, response.Code, strings.Join(words, " "))
		return
	}
	w.checkLeaks(route, call, writer.login, response)
	member := w.told[name+step]
	switch {
	case response.Code < 200 || response.Code >= 300:
		fmt.Printf("REFUSED %s %s | %s | %d %.300s\n", writer.who, name, step, response.Code, strings.TrimSpace(strings.ReplaceAll(response.Body.String(), "\n", " ")))
	case len(member) == 0:
		fmt.Printf("NO_PRIVATE %s %s | %s: %d | the member's answer names nothing of HIDDEN here either\n", writer.who, name, step, response.Code)
	default:
		fmt.Printf("COUNTS %s %s | %s: %d | the member gets %s\n", writer.who, name, step, response.Code, strings.Join(member, " "))
	}
}

func (w *sightWriteWalk) writes(writer sightWriter) {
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

	ask := w.alice("a question on the visible issue", http.MethodPost, one+"/asks", map[string]any{"question": "Which way for " + writer.who + "?"})
	if ask != "" {
		w.alice("a hidden session's follow of it", http.MethodPut, "/api/v1/asks/"+ask+"/followers/session-planted103askfollower", nil)
		w.try(writer, "", sightWrite{step: "a remark on a question that a hidden session follows", method: http.MethodPost, pattern: key1 + "/comments", path: one + "/comments",
			body: map[string]any{"body": "Let me think.", "ask_id": ask}})
		w.try(writer, "", sightWrite{step: "an answer that a hidden session follows", method: http.MethodPost, pattern: "/api/v1/asks/{id}/answer", path: "/api/v1/asks/" + ask + "/answer",
			body: map[string]any{"text": "That way.", "expected_edited_at": nil}})
	}
	for version, on := range map[string]string{"/api/v1": one, "/api/v2": two} {
		comment := ""
		w.try(writer, "", sightWrite{step: "a comment", method: http.MethodPost, pattern: version + "/issues/{key}/comments", path: on + "/comments",
			body: map[string]any{"body": "A public word."}, keep: func(response *httptest.ResponseRecorder) {
				var made struct {
					ID string `json:"id"`
				}
				_ = json.Unmarshal(response.Body.Bytes(), &made)
				comment = made.ID
			}})
		if comment != "" {
			w.try(writer, "", sightWrite{step: "its removal", method: http.MethodDelete, pattern: version + "/comments/{id}", path: version + "/comments/" + comment})
		}
		w.try(writer, "", sightWrite{step: "a message", method: http.MethodPost, pattern: version + "/issues/{key}/messages", path: on + "/messages",
			body: map[string]any{"body": "A public note."}})
		w.try(writer, "", sightWrite{step: "a new issue below it", method: http.MethodPost, pattern: version + "/issues", path: version + "/issues",
			body: map[string]any{"project": apitest.SightSeen, "title": "A step of it by " + writer.who, "parent": visible, "force": true}})
	}
	w.meaning(writer)

	w.reset()
	w.try(writer, "", sightWrite{step: "it leaves its hidden parent", method: http.MethodPatch, pattern: key1, path: one, body: map[string]any{"parent": nil}})
	w.try(writer, "", sightWrite{step: "it goes below a hidden parent", method: http.MethodPatch, pattern: key1, path: one, body: map[string]any{"parent": above}})
	w.reset()
	w.try(writer, "", sightWrite{step: "it leaves its hidden parent", method: http.MethodPatch, pattern: key2, path: two, body: map[string]any{"parent": nil}})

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

func (w *sightWriteWalk) walk() {
	w.t.Helper()
	w.direct()
	if w.routed.above.Key == "" || w.routed.visible.Key == "" || w.routed.below.Key == "" || w.routed.waiting.Key == "" {
		w.t.Errorf("seed the issues whose routes a visible write reaches: %+v, want all four; no write is walked", w.routed)
		return
	}
	for _, writer := range []sightWriter{
		{who: "member", login: apitest.SightControl},
		{who: "agent-of-HIDDEN", login: apitest.SightControl, agent: &w.f.HiddenAgent},
		{who: "outsider", login: apitest.SightOutsider},
		{who: "restricted", login: apitest.SightRestricted},
		{who: sightAgentReader, login: sightAgentReader, agent: &w.f.SeenAgent},
	} {
		w.writes(writer)
	}
}

func printSightWrites(f *testserver.SightFixture, routes []core.ApiRouteForTest, mine map[string]bool) {
	mounted, taken, refused, silent := 0, 0, 0, 0
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		asked := f.Writes[name]
		if route.Method == http.MethodGet || !mine[name] && len(asked) == 0 {
			continue
		}
		mounted++
		best, worst := "", ""
		var told []string
		for _, answer := range asked {
			text := fmt.Sprintf("%s at %s %d", answer.Who, answer.At, answer.Status)
			if !slices.Contains(told, text) {
				told = append(told, text)
			}
			if answer.Status >= 200 && answer.Status < 300 {
				best = "asked and answered 2xx"
			}
			worst = fmt.Sprintf("asked, refused %d", answer.Status)
		}
		slices.Sort(told)
		switch {
		case best != "":
			taken++
		case len(asked) > 0:
			refused++
			best = worst
		case strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test"):
			silent++
			best, told = "not asked", []string{"a test hook"}
		default:
			silent++
			best, told = "not asked", []string{fmt.Sprintf("%s, and the walk sends a write only to a caller whom the gate refuses", route.Sight)}
		}
		fmt.Printf("WRITE %s | %s | %s\n", name, best, strings.Join(told, ", "))
	}
	fmt.Printf("WRITES of this part: %d routes, %d answered 2xx, %d refused, %d not asked\n", mounted, taken, refused, silent)
}
