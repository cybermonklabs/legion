//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (w *sightWalk) refusals(route core.ApiRouteForTest) {
	w.t.Helper()
	name := sightRouteName(route)
	for _, call := range w.f.Calls(route, w.f.Hidden) {
		if w.f.NobodysCall(call).Target == call.Target && route.Sight == core.SightPathForTest {
			continue
		}
		for _, reader := range w.some(w.restricted, w.outsider) {
			if closedToLimitedMembers(route, reader.login) {
				continue
			}
			rule := answersEveryBrowserItsRule(route)
			if !rule && !sightWalkWant(route, reader.login, true) {
				continue
			}
			w.judge.searches(reader.who, call.Target)
			response := w.f.Serve(route, call, reader.login)
			w.sound(name)
			w.judge.answer(route, reader.who, call, response)
			if rule && !apitest.AnswersCode(apitest.GateRefusalOf(response).Code, core.CallerRuleRefusalCodeForTest(route.Caller)) {
				w.t.Errorf("%s at %s as %s answered %d %.600s, want its caller rule's refusal, %s", name, call.Target, reader.who,
					response.Code, response.Body.String(), core.CallerRuleRefusalCodeForTest(route.Caller))
			}
			if call.Short || rule && route.Sight != core.SightPathForTest {
				continue
			}
			missingCall := w.f.MissingCall(route, call)
			missing := w.f.Serve(route, missingCall, reader.login)
			hidden, absent := apitest.SightNormalized(response.Body.String(), call), apitest.SightNormalized(missing.Body.String(), missingCall)
			same := response.Code == missing.Code && hidden == absent && apitest.SightSameHeaders(response.Header(), call, missing.Header(), missingCall)
			switch {
			case rule:
			case route.Sight == core.SightProjectSettingsForTest && reader.login == apitest.SightRestricted:
				same = same && refusedAsLimitedMember(response)
			case route.Sight == core.SightPathForTest || route.Sight == core.SightProjectSettingsForTest:
				same = same && (api.ServerHeldByTheHiddenTargetCheckForTest(w.f.Rig.Served, route) || testserver.RefusedByTheGate(route, response))
			default:
				same = testserver.RefusedByTheGate(route, response)
			}
			if !same {
				w.t.Errorf("%s (%s) at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want one refusal for both",
					name, route.Sight, call.Target, reader.who, response.Code, response.Header(), hidden, missingCall.Target, missing.Code, missing.Header(), absent)
			}
		}
	}
}

func (w *sightWalk) closedToLimited(route core.ApiRouteForTest) {
	w.t.Helper()
	for _, reader := range w.some(w.restricted, w.outsider) {
		if closedToLimitedMembers(route, reader.login) {
			w.oneRefusal(route, reader)
		}
	}
}

func (w *sightWalk) wantOneRefusal(route core.ApiRouteForTest, reader sightCaller, call apitest.SightCall, response *httptest.ResponseRecorder) {
	w.t.Helper()
	if !refusedAsLimitedMember(response) {
		w.t.Errorf("%s (full members only) at %s as %s answered %d %.600s; want 403 RESTRICTED_MEMBER",
			sightRouteName(route), call.Target, reader.who, response.Code, response.Body)
	}
}

func (w *sightWalk) oneRefusal(route core.ApiRouteForTest, reader sightCaller) {
	w.t.Helper()
	name := sightRouteName(route)
	ask := func(call apitest.SightCall) *httptest.ResponseRecorder {
		response := w.f.Serve(route, call, reader.login)
		w.sound(name)
		w.judge.answer(route, reader.who, call, response)
		w.wantOneRefusal(route, reader, call, response)
		return response
	}
	refusal := ""
	for _, call := range w.f.Calls(route, w.f.Hidden) {
		missingCall := w.f.MissingCall(route, call)
		hidden, missing := ask(call), ask(missingCall)
		refusal = missing.Body.String()
		if hidden.Body.String() != refusal || !apitest.SightSameHeaders(hidden.Header(), call, missing.Header(), missingCall) {
			w.t.Errorf("%s (full members only) at %s as %s answered %v %.600s, and at a row nobody holds (%s) %v %.600s; want one refusal for both",
				name, call.Target, reader.who, hidden.Header(), hidden.Body, missingCall.Target, missing.Header(), missing.Body)
		}
	}
	for _, call := range w.f.Calls(route, w.f.Seen) {
		if seen := ask(call); seen.Body.String() != refusal {
			w.t.Errorf("%s (full members only) at %s as %s answered %.600s, and at a row nobody holds %.600s; want one refusal for both",
				name, call.Target, reader.who, seen.Body, refusal)
		}
	}
}

func (w *sightWalk) reads(route core.ApiRouteForTest) {
	w.t.Helper()
	w.f.NextNobody()
	name := sightRouteName(route)
	_, bearer := w.f.WalkReadAs[name]
	_, exempt := sightBlindExempt[name]
	readers := w.some(w.outsider, w.restricted, w.agent, w.noList, w.token, w.shared, w.unseeing, w.nobodysDaemon)
	for _, reader := range readers {
		noteSight(w.judge.asked, name, reader.who)
	}
	if strings.HasSuffix(route.Pattern, "/search-records") {
		w.ownSearches(route, readers)
	}
	type asking struct {
		call                apitest.SightCall
		headers             map[string]string
		atHidden            bool
		member, hiddenAgent *httptest.ResponseRecorder
		inside              []*httptest.ResponseRecorder
		answers             []*httptest.ResponseRecorder
		nobodys             []**httptest.ResponseRecorder
	}
	var asked []*asking
	var requests []func()
	targets := map[string]bool{}
	for _, headers := range testserver.SightReadHeaders(route) {
		clear(targets)
		nobodys := make([]map[string]**httptest.ResponseRecorder, len(readers))
		for _, of := range append([]apitest.ProjectFixture{w.f.Hidden}, w.visible...) {
			for _, call := range w.f.Calls(route, of) {
				if targets[call.Target] {
					continue
				}
				targets[call.Target] = true
				nobodysCall := w.f.NobodysCall(call)
				one := &asking{call: call, headers: headers, atHidden: of == w.f.Hidden && nobodysCall.Target != call.Target,
					answers: make([]*httptest.ResponseRecorder, len(readers)), nobodys: make([]**httptest.ResponseRecorder, len(readers))}
				asked = append(asked, one)
				requests = append(requests, func() { one.member = w.f.ServeReadControl(w.t, route, call, headers) })
				if !bearer {
					requests = append(requests, func() { one.hiddenAgent = w.read(w.hiddenAgent, route, call, headers) })
				}
				if of == w.f.Hidden {
					one.inside = make([]*httptest.ResponseRecorder, len(w.inside))
					for at, reader := range w.inside {
						requests = append(requests, func() { one.inside[at] = w.read(reader, route, call, headers) })
					}
				}
				for at, reader := range readers {
					if one.atHidden && reader.login != "" && (answersEveryBrowserItsRule(route) || sightWalkWant(route, reader.login, true)) {
						continue
					}
					requests = append(requests, func() { one.answers[at] = w.read(reader, route, call, headers) })
					if one.atHidden {
						if nobodys[at] == nil {
							nobodys[at] = map[string]**httptest.ResponseRecorder{}
						}
						answer, asked := nobodys[at][nobodysCall.Target]
						if !asked {
							answer = new(*httptest.ResponseRecorder)
							nobodys[at][nobodysCall.Target] = answer
							requests = append(requests, func() { *answer = w.read(reader.atNobodys(), route, nobodysCall, headers) })
						}
						one.nobodys[at] = answer
					}
				}
			}
		}
	}
	sideBySide(requests)
	w.sound(name)
	answered, last := 0, ""
	unread := map[string]string{}
	var shown []sightShown
	for _, option := range w.f.Options(route) {
		unread[option] = "no call sends it"
	}
	for _, one := range asked {
		for option := range unread {
			if testserver.SightSends(one.call, option) {
				if taken(one.member) {
					delete(unread, option)
				} else {
					unread[option] = fmt.Sprintf("%s answers %d %.200s", one.call.Target, one.member.Code, strings.TrimSpace(one.member.Body.String()))
				}
			}
		}
		w.judge.witness(route, sightMember, one.call, one.member)
		if one.hiddenAgent != nil {
			w.judge.witness(route, sightHiddenAgentReader, one.call, one.hiddenAgent)
			w.judge.gets.gives(route, w.hiddenAgent, one.call, one.member, one.hiddenAgent)
			w.judge.inside[w.hiddenAgent.who].gives(route, w.hiddenAgent, one.call, one.member, one.hiddenAgent)
		}
		for at, response := range one.inside {
			gets := w.judge.inside[w.inside[at].who]
			w.proveMissingSearchPage(route, one.call, one.headers, w.inside[at], one.member, response)
			gets.gives(route, w.inside[at], one.call, one.member, response)
			gets.inside.shows(name, one.call, response)
		}
		if rows := w.judge.rowsOfHidden(route, one.call, one.member); len(rows) > 0 {
			shown = append(shown, sightShown{one.call, one.headers, rows})
		}
		if taken(one.member) {
			answered++
		} else {
			last = fmt.Sprintf("; %s answers %d %.200s", one.call.Target, one.member.Code, strings.TrimSpace(one.member.Body.String()))
		}
		for at, response := range one.answers {
			if response == nil {
				continue
			}
			reader := readers[at]
			w.judge.answer(route, reader.who, one.call, response)
			if !one.atHidden {
				member := one.member
				if sightIsADaemon(reader.who) {
					member = sightAnswerOf(member.Code, w.judge.pastDirect(member.Body.String()))
				}
				w.judge.gets.gives(route, reader, one.call, member, response)
			}
			if one.nobodys[at] != nil {
				here, there := response, *one.nobodys[at]
				// The readers ask side by side at one made-up name, and a read of one of them can give that
				// name a record while another's is answered. So where the answers differ, both are asked again, alone.
				if here.Code != there.Code || w.judge.bare(here) != w.judge.bare(there) {
					w.t.Logf("%s as %s answers otherwise than at a made-up name, so both are asked again alone: %.300q and %.300q", one.call.Target, reader.who, w.judge.bare(here), w.judge.bare(there))
					w.f.NextNobody()
					here, there = w.read(reader, route, one.call, one.headers), w.read(reader.atNobodys(), route, w.f.NobodysCall(one.call), one.headers)
				}
				w.judge.tells(route, reader.who, one.call, here, there)
			}
			if w.closedTo(route, reader) {
				w.wantOneRefusal(route, reader, one.call, response)
				continue
			}
			if reader.refusedElsewhere && response.Code < http.StatusInternalServerError {
				continue
			}
			if exempt && (response.Code == http.StatusForbidden || response.Code == http.StatusNotFound) {
				continue
			}
			nobodys := func() *httptest.ResponseRecorder {
				return w.read(reader, route, w.f.NobodysCall(one.call), one.headers)
			}
			if w.f.NobodysCall(one.call).Target == one.call.Target {
				nobodys = nil
			}
			w.judge.status(route, reader.who, one.call, one.member, response, nobodys)
		}
	}
	for _, option := range slices.Sorted(maps.Keys(unread)) {
		if _, listed := sightUnreadOptions[name+" "+option]; !listed && !exempt && !bearer {
			w.t.Errorf("%s: no call with %s answers the member, and sightUnreadOptions does not name it: %s", name, option, unread[option])
		}
	}
	if name == sightCheckInList {
		w.checkInListRefusals(route)
	}
	if w.world == sightWhilePrivate {
		if sightReadAsTheDaemon(route) {
			w.daemons(route, shown)
		}
		w.besideSilent(route)
	}
	w.covered(name, fmt.Sprintf("%d of %d calls answer the member 2xx%s", answered, len(asked), last))
}

func (w *sightWalk) checkInListRefusals(route core.ApiRouteForTest) {
	w.t.Helper()
	call := w.f.Calls(route, w.f.Hidden)[0]
	absent := w.f.NobodysCall(call)
	if call.Target == absent.Target {
		w.t.Fatal("the check-in list's missing control still names HIDDEN's session")
	}
	for _, headers := range testserver.SightReadHeaders(route) {
		for _, shared := range w.some(w.shared) {
			hidden := w.read(shared, route, call, headers)
			missing := w.read(shared, route, absent, headers)
			for _, response := range []*httptest.ResponseRecorder{hidden, missing} {
				apitest.RequireTaken(w.t, "list check-ins with the shared token", response, http.StatusOK)
				list := apitest.DecodeBody[struct {
					CheckIns []json.RawMessage `json:"check_ins"`
				}](w.t, response)
				if list.CheckIns == nil || len(list.CheckIns) != 0 {
					w.t.Errorf("list check-ins with the shared token: %s, want an empty check_ins list", response.Body)
				}
			}
			noteSight(w.judge.asked, sightCheckInList, shared.who)
			w.judge.answer(route, shared.who, call, hidden)
			w.judge.tells(route, shared.who, call, hidden, missing)
		}

		other := w.read(w.agent, route, call, headers)
		apitest.WantAccess(w.t, "list HIDDEN's check-ins as another session", other, http.StatusForbidden, apicode.SessionScope)
		noteSight(w.judge.asked, sightCheckInList, w.agent.who)
		w.judge.answer(route, w.agent.who, call, other)
	}
}

type sightSilent struct {
	since        string
	pairs        [][2]string
	reads, asked map[string][]string
	asker        *testserver.TourCaller
}

func (w *sightWalk) besideSilent(route core.ApiRouteForTest) {
	w.t.Helper()
	name := sightRouteName(route)
	for _, target := range w.routed.silent.asked[name] {
		call := apitest.SightCall{Target: target}
		answered := w.send(sightCaller{who: sightUnseeingReader, agent: w.routed.silent.asker}, sightWrite{step: "a read of what the hidden agent answered", method: route.Method, path: target})
		w.judge.answer(route, sightUnseeingReader, call, answered)
		if !taken(answered) {
			w.judge.tells(route, sightUnseeingReader, call, answered, sightAnswerOf(http.StatusOK, ""))
		}
	}
	for _, target := range w.routed.silent.reads[name] {
		ask := func(target string) *httptest.ResponseRecorder {
			return w.send(w.outsider, sightWrite{step: "a read beside a hidden answer", method: route.Method, path: target})
		}
		answered := ask(target)
		w.judge.answer(route, w.outsider.who, apitest.SightCall{Target: target}, answered)
		like := answered
		if other := strings.ReplaceAll(target, sightAnswersInSeen, sightAnswersAlone); other != target {
			like = ask(other)
		}
		if !taken(answered) || !taken(like) {
			w.t.Errorf("%s at %s answers the outsider %d and %d %.300s", name, target, answered.Code, like.Code, answered.Body.String())
			continue
		}
		call, shown := apitest.SightCall{Target: target + " (a conversation with a hidden answer, beside one like it without)"}, false
		for _, pair := range w.routed.silent.pairs {
			here, there := w.routed.silent.rows(answered, pair[0]), w.routed.silent.rows(like, pair[1])
			shown = shown || there != "[]"
			w.judge.tells(route, w.outsider.who, call, sightAnswerOf(http.StatusOK, here), sightAnswerOf(http.StatusOK, there))
		}
		if !shown {
			w.t.Errorf("%s at %s shows the outsider none of their conversations that have no hidden answer, so it proves nothing: %.300s", name, target, like.Body.String())
		}
	}
	w.sound(name)
}

func (s sightSilent) rows(answer *httptest.ResponseRecorder, name string) string {
	var decoded any
	if json.Unmarshal(answer.Body.Bytes(), &decoded) != nil {
		return "[]"
	}
	rows := []any{}
	var find func(value any)
	find = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, one := range value {
				if text, err := json.Marshal(one); err == nil && strings.Contains(string(text), name) {
					rows = append(rows, one)
				}
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(value)) {
				find(value[key])
			}
		}
	}
	find(decoded)
	text, err := json.Marshal(rows)
	if err != nil {
		return err.Error()
	}
	hidden, err := time.Parse(time.RFC3339Nano, s.since)
	if err != nil {
		return err.Error()
	}
	return sightTimes.ReplaceAllStringFunc(strings.ReplaceAll(string(text), sightAnswersAlone, sightAnswersInSeen), func(at string) string {
		if when, err := time.Parse(time.RFC3339Nano, at); err == nil && !when.Before(hidden) {
			return "the hidden answer's time or later"
		}
		return at
	})
}

func (w *sightWalk) ownSearches(route core.ApiRouteForTest, readers []sightCaller) {
	w.t.Helper()
	path := w.f.Path(route, w.f.Hidden, false)
	for _, reader := range readers {
		if reader.refusedElsewhere {
			continue
		}
		words := "the own words of " + reader.who
		searched := w.send(reader, sightWrite{step: "an own search", method: http.MethodGet, path: "/api/v2/search-results?" + url.Values{"q": {words}}.Encode()})
		testserver.AwaitBackgroundWrites(w.t, w.tour.Served)
		listed := w.send(reader, sightWrite{step: "the own searches", method: http.MethodGet, path: path})
		if !taken(searched) || !taken(listed) {
			continue
		}
		records := apitest.DecodeBody[sightSearches](w.t, listed).Items
		if !slices.ContainsFunc(records, func(record sightSearch) bool { return record.Words == words }) {
			w.t.Errorf("%s lists %s no search of their own", sightRouteName(route), reader.who)
		}
	}
}

type sightSearch struct {
	Words string `json:"words"`
}

type sightSearches struct {
	Items []sightSearch `json:"items"`
}

func sideBySide(requests []func()) {
	var running sync.WaitGroup
	places := make(chan struct{}, 6)
	for _, request := range requests {
		places <- struct{}{}
		running.Go(func() {
			defer func() { <-places }()
			request()
		})
	}
	running.Wait()
}

var sightKinds = map[string]string{
	"GET /api/v1/artifacts/{id}/events":     "artifact.created ask.opened block comment.created",
	"GET /api/v2/artifacts/{id}/events":     "artifact.created ask.opened block comment.created",
	"GET /api/v1/artifacts/{id}/references": "artifact block comment",
	"GET /api/v2/artifacts/{id}/references": "comment",
	"GET /api/v2/events":                    "artifact artifact.approved artifact.changes_requested artifact.created artifact.version ask ask.answered ask.edited ask.follower_added ask.opened ask.resolved block comment.answered comment.created comment.deleted comment.delivery comment.edited comment.resolved handoff.recorded issue issue.claimed issue.closed issue.created issue.eligibility_changed issue.role_holders_changed issue.updated plan.recorded project.created project.updated result.recorded session settings.architecture_source.updated settings.project_default_assignee.updated settings.spec_source.updated step.recorded thread.follower_added user_agent_state.updated user_state.updated user_thread_state.updated workflow.report.accepted workflow.task.changed",
	"GET /api/v1/events/log":                "artifact artifact.approved artifact.changes_requested artifact.created artifact.version ask ask.answered ask.edited ask.follower_added ask.opened ask.resolved block comment.answered comment.created comment.deleted comment.delivery comment.edited comment.resolved handoff.recorded issue issue.claimed issue.closed issue.created issue.eligibility_changed issue.role_holders_changed issue.updated plan.recorded project.created project.updated result.recorded session settings.architecture_source.updated settings.project_default_assignee.updated settings.spec_source.updated step.recorded thread.follower_added user_agent_state.updated user_state.updated user_thread_state.updated workflow.report.accepted workflow.task.changed",
	"GET /api/v2/events/pages":              "artifact.created artifact.version ask.edited ask.opened ask.resolved comment.answered comment.created comment.deleted comment.edited comment.resolved handoff.recorded issue.claimed issue.updated result.recorded",
	"GET /api/v1/issues/{key}/events":       "artifact artifact.changes_requested artifact.created artifact.version ask.answered ask.edited ask.follower_added ask.opened ask.resolved block comment.answered comment.created comment.deleted comment.edited comment.resolved handoff.recorded issue issue.claimed issue.created issue.eligibility_changed issue.role_holders_changed issue.updated result.recorded session thread.follower_added",
	"GET /api/v2/issues/{key}/events":       "artifact artifact.changes_requested artifact.created artifact.version ask.answered ask.edited ask.follower_added ask.opened ask.resolved block comment.answered comment.created comment.deleted comment.edited comment.resolved handoff.recorded issue issue.claimed issue.created issue.eligibility_changed issue.role_holders_changed issue.updated result.recorded session thread.follower_added",
	"GET /api/v1/issues/{key}/references":   "artifact",
	"GET /api/v1/me/answers":                "answer",
	"GET /api/v2/me/answers":                "answer",
	"GET /api/v2/me/inbox":                  "ask question thread",
	"GET /api/v2/nodes":                     "comment constraint lens lens_block risk",
	"GET /api/v1/people/{login}/nodes":      "comment constraint lens lens_block risk",
	"GET /api/v1/reference-reads":           "doc file",
	"GET /api/v2/reference-reads":           "doc file",
	"GET /api/v2/reference-rows":            "attached_to blocked_by child_of mentions part_of session",
	"GET /api/v1/reference-targets":         "block comment issue",
	"GET /api/v2/reference-targets":         "block comment issue",
	"GET /api/v1/references":                "mentions session",
	"GET /api/v2/references":                "mentions session",
	"GET /api/v1/search":                    "ask comment document issue",
	"GET /api/v2/search-records":            "ask document issue",
	"GET /api/v2/search-results":            "ask comment document issue",
	"GET /api/v1/search/results":            "ask comment document issue",
}

var sightUnreadOptions = map[string]string{}

func sightListsKinds(name string) bool {
	return slices.ContainsFunc([]string{"/me/inbox", "/me/answers", "/events", "/search", "/reference", "/nodes", "/graph"}, func(part string) bool { return strings.Contains(name, part) })
}

func (w *sightWalk) covered(name, answers string) {
	w.t.Helper()
	held := w.judge.seen[name]
	reason, exempt := sightBlindExempt[name]
	switch {
	case len(held) == 0 && !exempt:
		w.t.Errorf("%s proves nothing: the member gets no planted word and no planted id there, and sightBlindExempt does not name it: %s", name, answers)
	case len(held) > 0 && exempt:
		w.t.Errorf("%s stands in sightBlindExempt (%s), yet the member gets %s there", name, reason, slices.Sorted(maps.Keys(held))[0])
	}
	if !sightListsKinds(name) {
		return
	}
	got := slices.Sorted(maps.Keys(w.judge.kinds[name]))
	for _, kind := range strings.Fields(sightKinds[name]) {
		if !slices.Contains(got, kind) {
			w.t.Errorf("%s gives the member no hidden entry of the kind %s any more, but %v", name, kind, got)
		}
	}
	if _, listed := sightKinds[name]; !listed && len(got) > 0 {
		w.t.Errorf("%s gives the member hidden entries of the kinds %q, and sightKinds does not name it", name, strings.Join(got, " "))
	}
}

func (w *sightWalk) histories(route core.ApiRouteForTest) {
	w.t.Helper()
	path := func(session string) string {
		return strings.Replace(route.Pattern, "{session_id}", session, 1) + "?before=probe"
	}
	for _, reader := range []sightCaller{w.outsider, w.agent} {
		ask := func(session string) *httptest.ResponseRecorder {
			return w.send(reader, sightWrite{step: "the live history", method: http.MethodGet, path: path(session)})
		}
		nobodys := ask("01a0e090-4848-7473-acc5-0000000d15ee")
		for _, session := range []struct {
			id, what string
			open     bool
		}{
			{sightSeenUUIDSession, "worked on visible projects alone", true},
			{sightBothUUIDSession, "once worked on HIDDEN", false},
			{sightListUUIDSession, "carried a credential that listed HIDDEN", false},
			{sightBareUUIDSession, "has no record", false},
			{sightUUIDSession, "works on HIDDEN", false},
		} {
			response := ask(session.id)
			alike := response.Code == nobodys.Code && w.judge.bare(response) == w.judge.bare(nobodys)
			refusedAlike := w.world != sightWhilePrivate && !taken(response) && alike
			if refusedAlike || session.open == taken(response) && (session.open || alike) {
				continue
			}
			w.judge.leak(route, "(history) of a session that "+session.what, reader.who, fmt.Sprintf("%d, and %d at a made-up session\t%s", response.Code, nobodys.Code, path(session.id)))
		}
	}
}

func (w *sightWalk) telemetry(route core.ApiRouteForTest) {
	w.t.Helper()
	path := strings.Replace(route.Pattern, "{key}", apitest.SightSeen, 1)
	for _, reader := range w.some(w.member, w.outsider, w.restricted, w.agent, w.noList, w.token, w.shared) {
		w.tour.EventStore.Take()
		w.send(reader, sightWrite{step: "the board", method: http.MethodGet, path: path})
		named := slices.DeleteFunc(w.tour.EventStore.Take(), func(statement string) bool { return !strings.Contains(statement, apitest.SightHidden) })
		switch {
		case reader.who == sightMember && len(named) == 0:
			w.t.Errorf("%s asks the event store about no hidden card for the member, so it proves nothing of the others", path)
		case reader.who != sightMember && len(named) > 0:
			w.judge.leak(route, "(asks the event store about HIDDEN)", reader.who, fmt.Sprintf("%.120q\t%s", named[0], path))
		}
	}
}

func sightKindsOf(body string, holds func(string) bool) map[string]bool {
	kinds := map[string]bool{}
	var decoded any
	if json.Unmarshal([]byte(body), &decoded) != nil {
		return kinds
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, entry := range value {
				if object, held := entry.(map[string]any); held {
					for _, name := range []string{"kind", "type"} {
						kind, named := object[name].(string)
						if !named || kinds[kind] {
							continue
						}
						if encoded, err := json.Marshal(object); err == nil && holds(string(encoded)) {
							kinds[kind] = true
						}
					}
				}
				walk(entry)
			}
		case map[string]any:
			for name, inner := range value {
				if !strings.HasSuffix(name, "_tree") {
					walk(inner)
				}
			}
		}
	}
	walk(decoded)
	return kinds
}

func (w *sightWalk) proveMissingSearchPage(route core.ApiRouteForTest, call apitest.SightCall, headers map[string]string, reader sightCaller, member, response *httptest.ResponseRecorder) {
    if reader.who != "limited-in-HIDDEN" || !strings.Contains(call.Target,"q=Hidden") || !taken(member) || !taken(response) { return }
    if route.Pattern != "/api/v1/search" && route.Pattern != "/api/v1/search/results" && route.Pattern != "/api/v2/search-results" { return }
    gets:=w.judge.inside[reader.who]
    _,before:=gets.missing(call,member.Body.String(),response.Body.String(),false)
    if len(before)==0 { return }
    fmt.Printf("MISSINGSEARCH\t%s\tmissing=%v\nFULLANSWER\t%s\nREADERANSWER\t%s\n",call.Target,before,member.Body.String(),response.Body.String())
    all:=func(first *httptest.ResponseRecorder,control bool) string {
        answer,_:=sightDecoded(first.Body.String()).(map[string]any)
        key:="results"; if answer["items"]!=nil { key="items" }
        rows:=sightListed(answer,key); total,_:=answer["total"].(float64)
        for offset:=len(rows); offset<int(total) && offset<1000; {
            u,_:=url.Parse(call.Target); q:=u.Query();q.Set("offset",fmt.Sprint(offset));q.Set("limit","50");u.RawQuery=q.Encode()
            next:=call;next.Target=u.String()
            var page *httptest.ResponseRecorder
            if control { page=w.f.ServeReadControl(w.t,route,next,headers) } else { page=w.read(reader,route,next,headers) }
            fmt.Printf("LATERPAGE\tcontrol=%v\t%s\tstatus=%d\tbody=%s\n",control,next.Target,page.Code,page.Body.String())
            if !taken(page) { break }
            body,_:=sightDecoded(page.Body.String()).(map[string]any); got:=sightListed(body,key)
            if len(got)==0 { break }; rows=append(rows,got...);offset+=len(got)
        }
        answer[key]=rows; data,_:=json.Marshal(answer); return string(data)
    }
    whole,got:=all(member,true),all(response,false)
    _,after:=gets.missing(call,whole,got,false)
    fmt.Printf("RECOVEREDSEARCH\t%s\tbefore=%v\tafter=%v\n",call.Target,before,after)
}
