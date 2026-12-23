//go:build testhooks

package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
// its test hooks, through the server whole:
//
//   - sightRestricted is sent every read, and every write the row's class refuses it, at HIDDEN's
//     values, and every read at SEEN's, SEEN's issue blocked by HIDDEN's among them: no field of an
//     answer holds anything of HIDDEN (hiddenMarkers) beyond the values the request sent, but the
//     fields sightKnownLeaks names; where a sightPath row refuses it, its answer is its answer at
//     the values of rows nobody holds (sightMissing), byte for byte once each value is a
//     placeholder (sightNormalized), and where another class refuses it the answer is 403
//     RESTRICTED_MEMBER;
//   - sightOutsider, a full member who does not see HIDDEN, is held the same way on every row but
//     a sightUntilPrivate one. There the gate admits every full member, since no statement holds
//     those rows to a viewer yet, so the walk holds such a row to admitting it and counts it
//     (unheld): its answer may name HIDDEN, as main's answer to every caller does, until
//     INFRA-6168's row policies (slices 2, 3, 9 and 11) and Wave E's E3 hold those rows to what
//     their caller sees. The restricted member is refused there, and that refusal is checked;
//   - sightControl, who sees HIDDEN, is sent every read at HIDDEN's values: a sightOwn or
//     sightDeployment row answers nothing of HIDDEN, and every sightPath, sightFiltered and
//     sightOpenOnly row but those sightBlindExempt names must read HIDDEN in at least one call: its
//     answer holds something of HIDDEN, or differs from its answer at EMPTY's values (asEmpty),
//     which a count does; a call that names no row of either project, the same call at both, reads
//     HIDDEN when the control's answer differs from sightOutsider's. A row that does none of these
//     is blind and fails, since a walk that read nothing of HIDDEN there could not have seen a leak
//     of it. A sightUntilPrivate row is not held to reading HIDDEN: the walk checks no full
//     member's answer there for a leak, so reading HIDDEN would prove nothing of it. Each of these
//     reads resolves what its caller sees at most once (isViewerResolve): the gate's read, which
//     every layer and the handler take (viewerAt); a row that reads no caller resolves none, and
//     a row sightSnapshotResolves names resolves it once more inside its read snapshot.
//
// The rows walked and the test hooks left out are held to the rows the server mounts.
func TestTheMountedServerHoldsAHiddenViewerOnEveryRow(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	f.empty = seedEmptyProject(t, f.rig)
	// The control's own search for HIDDEN's work, which the search records read back to it with its
	// results named and to another full member with their ranks alone. Its words hold no marker:
	// a person's words are their own, which a record shows to whoever may see that person.
	if searched := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/search-results?q=Hidden+work", nil, sightControl); searched.Code != http.StatusOK {
		t.Fatalf("search HIDDEN's work as %s: %d %s", sightControl, searched.Code, searched.Body.String())
	}
	awaitBackgroundWrites(t, f.rig.served)
	markers := f.hiddenMarkers()
	mounted := len(f.rig.served.routeIndex) + len(f.rig.served.routeIndexV2)
	leaked := map[string]map[string]bool{}
	walked, hooks, blind := 0, 0, 0
	unheld := map[string]bool{}
	resolvedTwice := map[string]bool{}
	checkLeaks := func(route apiRoute, call sightCall, login string, response *httptest.ResponseRecorder) {
		name := route.Method + " " + route.Pattern
		for _, field := range leakedFields(response.Body.String(), markers, call) {
			if leaked[name] == nil {
				leaked[name] = map[string]bool{}
			}
			leaked[name][field] = true
			if !slices.Contains(sightKnownLeaks[name], field) {
				t.Errorf("%s (%s) at %s as %s: field %q names HIDDEN, and sightKnownLeaks does not list it: %d %.600s", name,
					route.Sight, call.target, login, field, response.Code, response.Body.String())
			}
		}
	}
	waiting := f.seen
	waiting.issue = f.seenWaiting
	for _, route := range f.rig.served.routes() {
		name := route.Method + " " + route.Pattern
		if strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			hooks++
			continue
		}
		walked++
		read := route.Method == http.MethodGet
		for _, call := range f.calls(route, f.hidden) {
			for _, login := range []string{sightRestricted, sightOutsider} {
				refused := sightWalkWant(route, login, true)
				if !read && !refused {
					continue
				}
				response := f.serve(route, call, login)
				if route.Sight == sightUntilPrivate && !refused {
					// No statement holds this row to a viewer yet, so the gate admits every full
					// member and its answer may name HIDDEN, as main's answer to every caller
					// does. The walk holds the row to that admission and counts it; the leak
					// check speaks here once INFRA-6168's row policies or E3 hold the row to its caller.
					if refusedByTheGate(route, response) {
						t.Errorf("%s (%s) at %s as %s answered %d %.600s, want the gate to admit a full member", name, route.Sight,
							call.target, login, response.Code, response.Body.String())
					}
					unheld[name] = true
					continue
				}
				checkLeaks(route, call, login, response)
				switch {
				case !refused, call.short:
				case route.Sight == sightPath:
					// A row the caller does not see answers as the same call at a row nobody
					// holds: one status, one set of headers, and one body once the two rows'
					// values are one placeholder. That is the gate's 404 for both, or, on a row the
					// hidden-target check holds (withinSeenTarget), the route's own answer of a
					// missing row for both, since the gate reads no second check there.
					missingCall := f.missingCall(route, call)
					missing := f.serve(route, missingCall, login)
					hidden, absent := sightNormalized(response.Body.String(), call), sightNormalized(missing.Body.String(), missingCall)
					judged := f.rig.served.heldByTheHiddenTargetCheck(route) || refusedByTheGate(route, response)
					if response.Code != missing.Code || hidden != absent || !sightSameHeaders(response.Header(), call, missing.Header(), missingCall) || !judged {
						t.Errorf("%s at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want one answer for both, the gate's 404 or the hidden-target check's",
							name, call.target, login, response.Code, response.Header(), hidden, missingCall.target, missing.Code, missing.Header(), absent)
					}
				case !refusedByTheGate(route, response):
					t.Errorf("%s (%s) at %s as %s answered %d %.600s, want 403 RESTRICTED_MEMBER", name, route.Sight, call.target, login,
						response.Code, response.Body.String())
				}
			}
		}
		if !read {
			continue
		}
		seen := false
		emptyCalls := f.calls(route, f.empty)
		for i, call := range f.calls(route, f.hidden) {
			// The one read of what the caller sees that a request makes (requestViewerOf), which
			// every layer and the handler take (viewerAt): counted between two waits for the
			// server's detached work, so another request's resolve cannot land in the count.
			awaitBackgroundWrites(t, tour.served)
			since := tour.statements.mark()
			response := f.serve(route, call, sightControl)
			awaitBackgroundWrites(t, tour.served)
			resolves, want := tour.statements.countResolves(since), 1
			if _, snapshot := sightSnapshotResolves[name]; snapshot {
				want = 2
				resolvedTwice[name] = resolvedTwice[name] || resolves == 2
			}
			if resolves > want {
				t.Errorf("%s (%s) at %s as %s resolved what its caller sees %d times, want at most %d (viewerAt, sightSnapshotResolves)",
					name, route.Sight, call.target, sightControl, resolves, want)
			}
			held := heldMarkers(markers, call, response.Body.String())
			switch route.Sight {
			case sightOwn, sightDeployment:
				if len(held) > 0 {
					t.Errorf("%s (%s) at %s as %s answered %v of HIDDEN, which no %s row reads", name, route.Sight, call.target,
						sightControl, held, route.Sight)
				}
			default:
				if seen || len(held) > 0 {
					seen = true
					continue
				}
				if len(call.sent) == 0 {
					// A call that names no row of either project is the same call at both; it read
					// HIDDEN when the control's answer differs from the outsider's, who sees none of it.
					other := f.serve(route, call, sightOutsider)
					seen = response.Code != other.Code || response.Body.String() != other.Body.String()
					continue
				}
				if i < len(emptyCalls) {
					empty := f.serve(route, emptyCalls[i], sightControl)
					seen = response.Code != empty.Code || f.asEmpty(response.Body.String()) != empty.Body.String()
				}
			}
		}
		_, exempt := sightBlindExempt[name]
		if !seen && !exempt && slices.Contains([]sightClass{sightPath, sightFiltered, sightOpenOnly}, route.Sight) {
			blind++
			t.Errorf("%s (%s) is blind: no answer to %s at HIDDEN's values holds anything of HIDDEN or differs from its answer at EMPTY's",
				name, route.Sight, sightControl)
		}
		for _, of := range []projectFixture{f.seen, waiting} {
			for _, call := range f.calls(route, of) {
				for _, login := range []string{sightRestricted, sightOutsider} {
					if route.Sight == sightUntilPrivate && login == sightOutsider {
						// Held by no statement yet, as above: its answer at SEEN's values may name
						// HIDDEN to a full member, which main's answer does too.
						continue
					}
					checkLeaks(route, call, login, f.serve(route, call, login))
				}
			}
		}
	}
	for name, fields := range sightKnownLeaks {
		for _, field := range fields {
			if !leaked[name][field] {
				t.Errorf("%s: field %q no longer names HIDDEN; take it out of sightKnownLeaks", name, field)
			}
		}
	}
	for name := range sightSnapshotResolves {
		if !resolvedTwice[name] {
			t.Errorf("%s no longer resolves what its caller sees a second time; take it out of sightSnapshotResolves", name)
		}
	}
	if walked == 0 || walked+hooks != mounted {
		t.Fatalf("walked %d rows and left out %d test hooks, want every one of the %d the server mounts", walked, hooks, mounted)
	}
	t.Logf("walked %d rows, left out %d test hooks; %d blind; %d held by no statement yet, whose answer to a full member may name HIDDEN",
		walked, hooks, blind, len(unheld))
}
