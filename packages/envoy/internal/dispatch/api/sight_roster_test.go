package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/envoy"
)

// changesByItself matches what an answer holds of the read itself: a time of the clock, how long a search took, the id of the
// search's record and the age of a question.
var changesByItself = regexp.MustCompile(`[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+(Z|[+-][0-9]{2}:[0-9]{2})|"took_ms":[0-9]+|"search_id":"[^"]*"|"age_seconds":[0-9]+`)

var recordsUntil = regexp.MustCompile(`([?&]to=)[^&]*`)

// TestNoAnswerTellsOfAHiddenSessionThatOnlyTheRosterLists sends the walk's reads before and after the listener's roster lists one
// more live session. It belongs to HIDDEN, and no item, claim or subscription names it. Each answer to a full member without the
// grant, a limited member and a token of SEEN is the same both times, but for changesByItself, so neither its id, title and
// directory nor a count tells of it. A member of HIDDEN finds all three in the list of agents.
func TestNoAnswerTellsOfAHiddenSessionThatOnlyTheRosterLists(t *testing.T) {
	t.Parallel()
	const session, title, directory = "session-of-HIDDEN-only-live", "Night watch of the vault", "/work/the-open-vault"
	tour := newRouteTour(t)
	var naming []projectFixture
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		naming = seedHiddenNamesInSeen(t, tour, f)
		seedExec(t, tour.database, "place the live session in HIDDEN", `insert into agent_sessions (id, project_key, placed_by_broker, target_project_keys)
			values ($1, $2, true, array[$2::text])`, session, sightHidden)
	})
	awaitBackgroundWrites(t, f.rig.served)
	for _, project := range []string{sightSeen, sightHidden} {
		refreshTermStatsPass(t, tour.database, project)
	}

	_, reads := f.hiddenWalkReads(naming)
	// The reads below search too, and each search adds to the records of its reader.
	untilNow := "${1}" + url.QueryEscape(time.Now().UTC().Format(time.RFC3339))
	for at, read := range reads {
		if strings.HasSuffix(read.route.Pattern, "/search-records") {
			reads[at].call.target = recordsUntil.ReplaceAllString(read.call.target, untilNow)
		}
	}
	token := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	readers := map[string]func(hiddenRead) *httptest.ResponseRecorder{
		"a full member without the grant": func(read hiddenRead) *httptest.ResponseRecorder { return f.serve(read.route, read.call, sightOutsider) },
		"a limited member": func(read hiddenRead) *httptest.ResponseRecorder {
			return f.serve(read.route, read.call, sightRestricted)
		},
		"a token of SEEN": func(read hiddenRead) *httptest.ResponseRecorder {
			return f.rig.serve(token.Broker.presenting(t, http.MethodGet, read.call.target, token.Token, nil))
		},
	}
	answers := func() map[string][]string {
		got := map[string][]string{}
		for name, send := range readers {
			got[name] = eachHiddenRead(reads, func(read hiddenRead) string {
				response := send(read)
				return fmt.Sprintf("%d %s", response.Code, changesByItself.ReplaceAllString(response.Body.String(), "its own"))
			})
		}
		return got
	}
	requireListed := func(want bool) {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/agents", nil, sightControl)
		requireTaken(t, "read the agents as a member of HIDDEN", response, http.StatusOK)
		for _, text := range []string{session, title, directory} {
			if strings.Contains(response.Body.String(), text) != want {
				t.Errorf("a member of HIDDEN finds %q in the list of agents: %t, want %t: %s", text, !want, want, response.Body)
			}
		}
	}

	requireListed(false)
	before, again := answers(), answers()
	tour.listener.mu.Lock()
	tour.listener.sessions = append(tour.listener.sessions, map[string]any{"session_id": session, "title": title, "dir": directory,
		"roles": []string{"vault-watch"}, "state": envoy.StateLive, "last_seen": 1800000000000})
	tour.listener.mu.Unlock()
	expireStoredRoster(t, tour.served)
	requireListed(true)
	after := answers()
	for _, name := range slices.Sorted(maps.Keys(readers)) {
		for at, read := range reads {
			was, now := before[name][at], after[name][at]
			switch {
			case strings.Contains(now, session) || strings.Contains(now, title) || strings.Contains(now, directory):
				t.Errorf("%s at %s names the session of HIDDEN to %s: %.600s", read.name(), read.call.target, name, now)
			case was != again[name][at]:
				t.Errorf("%s at %s answers %s differently each time, so it proves nothing: %s", read.name(), read.call.target, name, whereAnswersPart(was, again[name][at]))
			case was != now:
				t.Errorf("%s at %s tells %s that the roster lists one more session: %s", read.name(), read.call.target, name, whereAnswersPart(was, now))
			}
		}
	}
}

func whereAnswersPart(was, now string) string {
	at := 0
	for at < min(len(was), len(now)) && was[at] == now[at] {
		at++
	}
	from := max(0, at-80)
	return fmt.Sprintf("%.200q, then %.200q", was[from:], now[from:])
}

// hiddenWalkQueries are the reads that show more of a row than its bare address does, or that a row needs to answer at all.
var hiddenWalkQueries = map[string][]string{
	"/api/v1/agents/states":             {"role=" + sightHiddenRole},
	"/api/v1/issues":                    {"project={key}&moved=true&status=backlog"},
	"/api/v1/issues/{key}/asks":         {"thread=1&state=all", "order=activity"},
	"/api/v1/projects/{key}/related":    {"title=Some+work&text=A+passage."},
	"/api/v1/references":                {"from=dispatch://{issue}"},
	"/api/v1/search-records":            {"{window}&caller_kind=session"},
	"/api/v2/agents/states":             {"role=" + sightHiddenRole},
	"/api/v2/artifacts/{id}/asks":       {"include=thread,mark&state=all"},
	"/api/v2/artifacts/{id}/references": {"direction=out"},
	"/api/v2/asks":                      {"project={key}&include=thread,mark&state=all"},
	"/api/v2/issues/{key}":              {"include=blocks,open_asks,children,progress,design_gates,reach,legion,blocker_evidence"},
	"/api/v2/issues":                    {"project={key}&moved=true&status=backlog"},
	"/api/v2/issues/{key}/asks":         {"include=thread,mark&state=all"},
	"/api/v2/issues/{key}/tree":         {"view=plan"},
	"/api/v2/references":                {"from=dispatch://{issue}"},
	"/api/v2/me/threads":                {"kind=agent", "state=inbox"},
	"/api/v2/nodes":                     {"person=alice"},
	"/api/v1/block-links":               {"from=dispatch://{issue}&to=dispatch://{issue}"},
	"/api/v2/reference-targets":         {"ref=dispatch://{issue}"},
	"/api/v2/search-records":            {"{window}&caller_kind=session"},
}

func (f *sightFixture) hiddenWalkCalls(route apiRoute, of projectFixture) []sightCall {
	calls := f.calls(route, of)
	for _, query := range hiddenWalkQueries[route.Pattern] {
		now := time.Now().UTC()
		window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
		query = strings.NewReplacer("{issue}", of.issue, "{key}", of.key, "{window}", window).Replace(query)
		calls = append(calls, sightCall{target: calls[0].target + "?" + query, sent: append(slices.Clone(calls[0].sent), query)})
	}
	if id := f.alsoRead[route.Pattern]; id != "" {
		calls = append(calls, sightCall{target: strings.Replace(route.Pattern, "{id}", id, 1), sent: []string{id}})
	}
	return calls
}

type hiddenRead struct {
	route apiRoute
	call  sightCall
}

func (read hiddenRead) name() string { return read.route.Method + " " + read.route.Pattern }

func eachHiddenRead[T any](reads []hiddenRead, answer func(hiddenRead) T) []T {
	answers, next := make([]T, len(reads)), make(chan int)
	var workers sync.WaitGroup
	for range 8 {
		workers.Go(func() {
			for at := range next {
				answers[at] = answer(reads[at])
			}
		})
	}
	for at := range reads {
		next <- at
	}
	close(next)
	workers.Wait()
	return answers
}

// hiddenWalkReads are the GET rows that the server mounts, and each at rows of SEEN, which naming completes, and at HIDDEN's own.
func (f *sightFixture) hiddenWalkReads(naming []projectFixture) (routes []apiRoute, reads []hiddenRead) {
	for _, route := range f.rig.served.routes() {
		if route.Method != http.MethodGet || strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			continue
		}
		routes = append(routes, route)
		targets := map[string]bool{}
		for _, of := range append([]projectFixture{f.seen, f.hidden}, naming...) {
			for _, call := range f.hiddenWalkCalls(route, of) {
				if !targets[call.target] {
					targets[call.target] = true
					reads = append(reads, hiddenRead{route, call})
				}
			}
		}
	}
	return routes, reads
}
