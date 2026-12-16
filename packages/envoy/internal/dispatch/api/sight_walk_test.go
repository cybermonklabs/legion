package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// hiddenMarkers is what of HIDDEN's fixture an answer can name: HIDDEN's key, which every key of
// its issues starts with, the ids of its rows, its session and that session's file, the handoff
// the seeds write where they ran, and what the seeds of sightWalkSeeds add (walkMarkers).
func (f *sightFixture) hiddenMarkers() []string {
	markers := []string{sightHidden, f.hidden.document, f.hidden.ask, f.hidden.comment, f.hidden.message, f.hidden.result,
		f.hiddenSession, f.hiddenFile}
	if f.hiddenHandoff != "" {
		markers = append(markers, f.hiddenHandoff)
	}
	return append(markers, f.walkMarkers...)
}

// sightCall is one request of the mounted walk: its target, the values it sent, which an answer
// may repeat, whether its {id} is written as a prefix, and whether its document is the file of
// HIDDEN's session's conversation.
type sightCall struct {
	target string
	sent   []string
	short  bool
	file   bool
}

// valuesAt is the values a seed set for of's fixture: HIDDEN's walkValues, SEEN's seenValues, and
// none for another project's.
func (f *sightFixture) valuesAt(of projectFixture) map[string]string {
	switch of.key {
	case sightHidden:
		return f.walkValues
	case sightSeen:
		return f.seenValues
	}
	return nil
}

// sightQueryValue is the value of of's fixture that a query key of a row takes, and false for a
// key that names no project, issue, session or row: the value a seed set for the key at of's values
// (valuesAt, keyed "?<key>") first. A session is HIDDEN's own session, and one nobody holds for
// any other project's fixture.
func (f *sightFixture) sightQueryValue(key string, of projectFixture) (string, bool) {
	if set, held := f.valuesAt(of)["?"+key]; held {
		return set, true
	}
	switch key {
	case "project":
		return of.key, true
	case "issue", "key", "parent", "ref":
		return of.issue, true
	case "session":
		if of.key == sightHidden {
			return f.hiddenSession, true
		}
		return "x", true
	case "q", "query", "words":
		// The project's name, which its issues' titles hold, rather than its key: a search's words
		// are its caller's own, which the search records show to whoever may see that caller.
		return f.lookup(`select name from projects where key = $1`, of.key), true
	case "artifact", "document":
		return of.document, true
	case "ask":
		return of.ask, true
	case "comment":
		return of.comment, true
	case "message":
		return of.message, true
	}
	return "", false
}

// calls is every request the walk sends route at of's values: its path filled (path), with the
// path's row written as a prefix too where the prefix layer resolves one, once more for each query
// key the route declares that takes a value of the fixture, filled from the route's own
// declaration, which the OpenAPI document is emitted from (declaredQueryKeys), and once for each
// whole query its rows are read by (rowQueries).
func (f *sightFixture) calls(route apiRoute, of projectFixture) []sightCall {
	sent := func(path string) []string {
		var values []string
		for _, name := range patternWildcards(route.Pattern) {
			values = append(values, f.value(route, name, of))
		}
		return values
	}
	path := f.path(route, of, false)
	calls := []sightCall{{target: path, sent: sent(path)}}
	if row, held := sightStatements[route.ProjectOf]; held && row.kind != "" && route.IDs != nil && route.IDs.Kind == row.kind {
		short := f.path(route, of, true)
		calls = append(calls, sightCall{target: short, sent: append(sent(short), sightPrefix(f.value(route, "id", of))), short: true})
	}
	// Every row refuses a query key it does not declare, at either version, so a row is sent the
	// keys its own Query declares and no other, and a row that declares none is sent none. A row
	// whose rows are read by a query of several keys at once is sent that query whole
	// (rowQueries).
	var keys []string
	if route.Query != nil {
		keys = declaredQueryKeys(route.Query)
	}
	for _, key := range keys {
		if value, takes := f.sightQueryValue(key, of); takes {
			calls = append(calls, sightCall{target: path + "?" + url.Values{key: {value}}.Encode(), sent: append(sent(path), value)})
		}
	}
	for _, query := range f.rowQueries(route, of) {
		// Every value the query names was sent, so an answer may echo it.
		values := sent(path)
		if parsed, err := url.ParseQuery(query); err == nil {
			for _, named := range parsed {
				values = append(values, named...)
			}
		}
		calls = append(calls, sightCall{target: path + "?" + query, sent: values})
	}
	calls = append(calls, f.readsCalls(route, of, path, sent(path))...)
	if route.ProjectOf == projectPathArtifact && of.key == sightHidden && f.hiddenFile != "" && strings.Contains(path, of.document) {
		// Last, so each call before it pairs with EMPTY's call of its place: the file of HIDDEN's
		// session's conversation, a document no issue or project holds, which a caller sees by
		// the session's projects (access.DocumentClause).
		file := strings.Replace(path, of.document, f.hiddenFile, 1)
		values := sent(path)
		for i, value := range values {
			if value == of.document {
				values[i] = f.hiddenFile
			}
		}
		calls = append(calls, sightCall{target: file, sent: values, file: true})
	}
	return calls
}

// missingCall is call, a call of route at HIDDEN's values, with the value of the row its path names
// (ProjectOf) written as one nobody holds of that shape: an issue of HIDDEN numbered past any it
// files, a project no one made, or an id no row has. Every other value stays, so the two calls
// differ by that row alone.
func (f *sightFixture) missingCall(route apiRoute, call sightCall) sightCall {
	held := f.value(route, sightStatements[route.ProjectOf].value, f.hidden)
	if call.file {
		held = f.hiddenFile
	}
	absent := "00000000-0000-4000-8000-0000000000ff"
	switch route.ProjectOf {
	case projectPathIssue:
		absent = sightHidden + "-1999999999"
	case projectPathProject:
		absent = "ZNOPE"
	}
	missing := sightCall{target: strings.Replace(call.target, held, absent, 1)}
	replaced := false
	for _, sent := range call.sent {
		if sent == held && !replaced {
			sent, replaced = absent, true
		}
		missing.sent = append(missing.sent, sent)
	}
	return missing
}

// sightSameHeaders reports whether two answers, to callA and callB, carry the same headers once
// each value a call sent is one placeholder (sightNormalized), as the successor link echoes the
// request's path, but the ones that differ from answer to answer whatever row it names: the date,
// the request's own id and its timing.
func sightSameHeaders(a http.Header, callA sightCall, b http.Header, callB sightCall) bool {
	normalized := func(header http.Header, call sightCall) http.Header {
		kept := http.Header{}
		for name, values := range header {
			switch name {
			case "Date", "X-Request-Id", "Server-Timing", "Content-Length":
				continue
			}
			for _, value := range values {
				kept.Add(name, sightNormalized(value, call))
			}
		}
		return kept
	}
	return reflect.DeepEqual(normalized(a, callA), normalized(b, callB))
}

// sightNormalized is body with each value call sent written as a placeholder of its place, so two
// answers to one row at two values compare equal when they differ only by the value each echoes.
func sightNormalized(body string, call sightCall) string {
	for i, sent := range call.sent {
		if sent != "" && sent != "x" {
			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
		}
	}
	return body
}

// rowQueries are the queries some rows read their rows by, filled from of's fixture: a whole query
// a seed set for the row at of's values (valuesAt, keyed "<method> <pattern> ?") first; then the
// two versions a document's changes lie between, in each version's spelling, the handoff whose
// body is read, the commit a project's results are read at, the title a project's related work is
// read by, and the window of a daemon's observations and of the search records, the two hours
// around now (a search records window is at most a day). The read-class drive sends the same
// (read_class_drive_test.go).
func (f *sightFixture) rowQueries(route apiRoute, of projectFixture) []string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" ?"]; held {
		return []string{set}
	}
	now := time.Now().UTC().Truncate(time.Second)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
	switch pattern := route.Pattern; {
	case strings.HasSuffix(pattern, "/changes"):
		if route.columns {
			// A /api/v2 row refuses a query key it does not declare.
			return []string{"version_from=1&version_to=2"}
		}
		return []string{"version_from=1&version_to=2", "from=1&to=2"}
	case strings.HasSuffix(pattern, "/reference-reads"):
		// Two single reads of the fixture's rows, each held by its own route's gate.
		return []string{url.Values{"read": {"/api/v1/comments/" + of.comment, "/api/v1/issues/" + of.issue + "/summary"}}.Encode()}
	case strings.HasSuffix(pattern, "/handoffs/bodies"):
		handoff := uuid.NewString()
		if of.key == sightHidden {
			handoff = f.hiddenHandoff
		}
		return []string{"ids=" + handoff}
	case strings.HasSuffix(pattern, "/projects/{key}/results"):
		return []string{"commit=" + headCommit}
	case strings.HasSuffix(pattern, "/projects/{key}/related"):
		return []string{url.Values{"title": {f.lookup(`select name from projects where key = $1`, of.key) + " work"}, "text": {"A passage."}}.Encode()}
	case strings.HasSuffix(pattern, "/legion/observations"), strings.HasSuffix(pattern, "/search-records"):
		return []string{window}
	case strings.HasSuffix(pattern, "/search"), strings.HasSuffix(pattern, "/search/results"), strings.HasSuffix(pattern, "/search/coverage"):
		// A /api/v1 search row declares no query keys, and reads its words from q: the project's
		// name, which its issues' titles hold, as the /api/v2 rows are sent it (sightQueryValue).
		return []string{url.Values{"q": {f.lookup(`select name from projects where key = $1`, of.key)}}.Encode()}
	case strings.HasSuffix(pattern, "/repositories/{owner}/{repo}/snippet"):
		// The file seedHiddenSnippet keeps, at every project's values, so the call at HIDDEN's
		// pairs with the same call at EMPTY's, whose path names a repository no project names.
		return []string{url.Values{"blob": {sightSnippetCommit + "/" + sightSnippetPath}, "from": {"1"}}.Encode()}
	}
	return nil
}

// serve is call sent as login at a browser: a read with no body, and a write with its route's probe
// body and a key of its own.
func (f *sightFixture) serve(route apiRoute, call sightCall, login string) *httptest.ResponseRecorder {
	var request *http.Request
	if route.Method == http.MethodGet {
		request = httptest.NewRequest(route.Method, call.target, nil)
	} else {
		request = httptest.NewRequest(route.Method, call.target, strings.NewReader(routeProbeBody(route)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	}
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	return response
}

// heldMarkers is the markers body holds once each value call sent is taken out of it, but a
// project's key, which a value of HIDDEN's names only by holding it. The longest value goes first:
// one sent value can hold another whole (a project's key inside an issue's, an issue's key inside
// an ask's address), and taking the shorter one out first would leave the rest of the longer one
// standing, which reads as a row the answer echoed rather than named.
func heldMarkers(markers []string, call sightCall, body string) []string {
	longestFirst := slices.Clone(call.sent)
	slices.SortFunc(longestFirst, func(a, b string) int { return len(b) - len(a) })
	for _, sent := range longestFirst {
		if sent != sightHidden && sent != sightSeen && sent != "x" {
			body = strings.ReplaceAll(body, sent, "")
		}
	}
	var held []string
	for _, marker := range markers {
		if strings.Contains(body, marker) {
			held = append(held, marker)
		}
	}
	return held
}

// sightBlindExempt names each read row the walk does not hold to reading HIDDEN for its control
// viewer, with the reason: rows refused to a restricted member that read no project's row at all,
// so no project's row, HIDDEN's or another's, can be in their answer, a row no person may read, and
// the people lists, whose rows are people, each read by every member who is not restricted.
var sightBlindExempt = map[string]string{
	"GET /api/v1/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v1/github/app-installation/{owner}/{repo}":       "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v2/merge-bot/groups":                             "the merge bot's queue of pull requests, no project's row",
	"GET /api/v2/merge-bot/shadow":                             "the merge bot's shadow queue of pull requests, no project's row",
	"GET /api/v2/merge-bot/staging":                            "the merge bot's stagings of pull requests, no project's row",
	"GET /api/v2/merge-bot/tree-checks":                        "the merge bot's tested-tree checks of pull requests, no project's row",
	"GET /api/v2/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/ci-reconcile/passes":                    "a CI reconcile pass names a server process and its counts, no project's row",
	"GET /api/v2/ci-reconcile-passes":                    "a CI reconcile pass names a server process and its counts, no project's row",
	"GET /api/v1/merge-window/repos/{owner}/{name}/tail": "a repository's GitHub merge queue, no project's row",
	"GET /api/v1/delivery/pipeline":                      "the deployment's pipeline measures, no issue's or session's row; its computed_at differs on every call, so a comparison could not fail",
	"GET /api/v2/delivery/pipeline":                      "the deployment's pipeline measures, no issue's or session's row; its computed_at differs on every call, so a comparison could not fail",
	"GET /api/v1/people":                                 "a person is no project's row, and every member who is not restricted reads every person, so no answer to the control viewer holds what one to the outsider does not; TestARestrictedViewerSeesOnlyPeopleOfItsProjects holds it",
	"GET /api/v1/users":                                  "a person is no project's row, and every member who is not restricted reads every person, so no answer to the control viewer holds what one to the outsider does not; TestARestrictedViewerSeesOnlyPeopleOfItsProjects holds it",
	"GET /api/v2/users":                                  "a person is no project's row, and every member who is not restricted reads every person, so no answer to the control viewer holds what one to the outsider does not; TestARestrictedViewerSeesOnlyPeopleOfItsProjects holds it",
}

// seedEmptyProject builds EMPTY, a public project with one issue and one project document, their
// text its own, and nothing else, so an answer at its values is the answer a row gives a project
// that holds none of what the row reads. Its other rows are ids nobody holds.
func seedEmptyProject(t *testing.T, rig *brokerTokenRig) projectFixture {
	t.Helper()
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "EMPTY", "name": "Empty"}); created.Code != http.StatusCreated {
		t.Fatalf("create EMPTY: %d %s", created.Code, created.Body.String())
	}
	empty := projectFixture{key: "EMPTY", ask: uuid.NewString(), comment: uuid.NewString(), message: uuid.NewString(), result: uuid.NewString()}
	empty.issue = createdIssue(t, "file EMPTY's issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": "EMPTY", "title": "Empty work", "spec": "# Spec\n\nAn empty project's passage."})).Key
	document := rig.asPerson(t, http.MethodPost, "/api/v1/projects/EMPTY/artifacts", map[string]any{
		"name": "notes.md", "content": "# Notes\n\nAn empty project's document.",
	})
	empty.document = decodeBody[struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}](t, document).Artifact.ID
	if empty.document == "" {
		t.Fatalf("upload EMPTY's document: %d %s", document.Code, document.Body.String())
	}
	return empty
}

// asEmpty is body with each value of HIDDEN's fixture written as EMPTY's, so an answer that read
// HIDDEN's rows equals the answer at EMPTY's values only when HIDDEN held nothing the row reads.
func (f *sightFixture) asEmpty(body string) string {
	return strings.NewReplacer(
		f.hidden.issue, f.empty.issue, f.hidden.document, f.empty.document, f.hidden.ask, f.empty.ask,
		f.hidden.comment, f.empty.comment, f.hidden.message, f.empty.message, f.hidden.result, f.empty.result,
		sightHidden, f.empty.key, "Hidden", "Empty",
	).Replace(body)
}

// leakedFields is each field of body whose value holds one of markers once each value call sent is
// taken out: the path of object keys to it, each array index written [], and "{}" after a path whose
// object's keys hold one; "(body)" for an answer that is not JSON.
func leakedFields(body string, markers []string, call sightCall) []string {
	holds := func(text string) bool { return len(heldMarkers(markers, call, text)) > 0 }
	if !holds(body) {
		return nil
	}
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		return []string{"(body)"}
	}
	found := map[string]bool{}
	var walk func(path string, value any)
	walk = func(path string, value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				if holds(key) {
					found[path+"{}"] = true
				}
				walk(strings.TrimPrefix(path+"."+key, "."), inner)
			}
		case []any:
			for _, inner := range value {
				walk(path+"[]", inner)
			}
		case string:
			if holds(value) {
				found[path] = true
			}
		}
	}
	walk("", decoded)
	fields := make([]string, 0, len(found))
	for field := range found {
		fields = append(fields, field)
	}
	sort.Strings(fields)
	return fields
}

// controlReadsHidden reports whether response, sightControl's answer to call, the call of route at
// HIDDEN's values whose place among them is index, read something of HIDDEN: it holds something of
// HIDDEN (markers) beyond the values call sent, or differs from the answer to the call of its place
// at EMPTY's values (emptyCalls) once HIDDEN's values are EMPTY's (asEmpty), which a count does. A
// call that names no row of either project is the same call at both, so it read HIDDEN where the
// answer differs from sightOutsider's, who sees none of it.
func (f *sightFixture) controlReadsHidden(route apiRoute, call sightCall, index int, emptyCalls []sightCall, markers []string,
	response *httptest.ResponseRecorder) bool {
	if len(heldMarkers(markers, call, response.Body.String())) > 0 {
		return true
	}
	if len(call.sent) == 0 {
		other := f.serve(route, call, sightOutsider)
		return response.Code != other.Code || response.Body.String() != other.Body.String()
	}
	if index >= len(emptyCalls) {
		return false
	}
	empty := f.serve(route, emptyCalls[index], sightControl)
	return response.Code != empty.Code || f.asEmpty(response.Body.String()) != empty.Body.String()
}

// TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
// its test hooks, through the server whole:
//
//   - sightRestricted is sent every read, and every write the row's class refuses it, at HIDDEN's
//     values, and every read at SEEN's, SEEN's issue blocked by HIDDEN's among them: no field of an
//     answer holds anything of HIDDEN (hiddenMarkers) beyond the values the request sent; where a
//     sightPath row refuses it, its answer is its answer at the values of rows nobody holds
//     (sightMissing), byte for byte once each value is a placeholder (sightNormalized), and where
//     another class refuses it the answer is 403 RESTRICTED_MEMBER;
//   - sightOutsider, a full member who does not see HIDDEN, is held the same way on every row but
//     a sightUntilPrivate one. There the gate admits every full member, since no statement holds
//     those rows to a viewer yet, so the walk holds such a row to admitting it and counts it
//     (unheld): its answer may name HIDDEN, as main's answer to every caller does, until E2a, E2b
//     and E3 hold those rows to what their caller sees. The restricted member is refused there,
//     and that refusal is checked;
//   - sightControl, who sees HIDDEN, is sent every read at HIDDEN's values: a sightOwn or
//     sightDeployment row answers nothing of HIDDEN, and every sightPath, sightFiltered and
//     sightOpenOnly row but those sightBlindExempt names must read HIDDEN in at least one call
//     (controlReadsHidden): its answer holds something of HIDDEN, or differs from its answer at
//     EMPTY's values (asEmpty), which a count does; a call that names no row of either project, the
//     same call at both, reads HIDDEN when the control's answer differs from sightOutsider's. A row
//     that does none of these is blind and fails, since a walk that read nothing of HIDDEN there
//     could not have seen a leak of it. A sightUntilPrivate row is not held to reading HIDDEN: the
//     walk checks no full member's answer there for a leak, so reading HIDDEN would prove nothing
//     of it;
//   - each write of a sightFiltered row that hiddenWrites holds, which the gate passes to every
//     caller, is sent once every read has been (holdHiddenWrites).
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
	walked, hooks, blind := 0, 0, 0
	unheld := map[string]bool{}
	writesHeld := map[string]bool{}
	for _, write := range hiddenWrites {
		writesHeld[write.name] = true
	}
	writes := map[string]apiRoute{}
	checkLeaks := func(route apiRoute, call sightCall, login string, response *httptest.ResponseRecorder) {
		for _, field := range leakedFields(response.Body.String(), markers, call) {
			t.Errorf("%s %s (%s) at %s as %s: field %q names HIDDEN: %d %.600s", route.Method, route.Pattern,
				route.Sight, call.target, login, field, response.Code, response.Body.String())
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
		if writesHeld[name] && route.Sight == sightFiltered {
			// Sent after every read, since sightControl's write changes rows the reads read.
			writes[name] = route
			continue
		}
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
					// check speaks here once E2a, E2b or E3 holds the row to its caller.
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
					// values are one placeholder, the gate's 404 for both.
					missingCall := f.missingCall(route, call)
					missing := f.serve(route, missingCall, login)
					hidden, absent := sightNormalized(response.Body.String(), call), sightNormalized(missing.Body.String(), missingCall)
					if response.Code != missing.Code || hidden != absent || !sightSameHeaders(response.Header(), call, missing.Header(), missingCall) ||
						!refusedByTheGate(route, response) {
						t.Errorf("%s at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want the gate's 404 for both",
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
			response := f.serve(route, call, sightControl)
			held := heldMarkers(markers, call, response.Body.String())
			switch route.Sight {
			case sightOwn, sightDeployment:
				if len(held) > 0 {
					t.Errorf("%s (%s) at %s as %s answered %v of HIDDEN, which no %s row reads", name, route.Sight, call.target,
						sightControl, held, route.Sight)
				}
			default:
				seen = seen || f.controlReadsHidden(route, call, i, emptyCalls, markers, response)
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
	if walked == 0 || walked+hooks != mounted {
		t.Fatalf("walked %d rows and left out %d test hooks, want every one of the %d the server mounts", walked, hooks, mounted)
	}
	f.holdHiddenWrites(t, tour, writes)
	t.Logf("walked %d rows, left out %d test hooks; %d blind; %d held by no statement yet, whose answer to a full member may name HIDDEN",
		walked, hooks, blind, len(unheld))
}

// writeValues are the rows a write of hiddenWrites names, HIDDEN's or rows nobody holds, each of its
// own shape, and the moments its body names, the same at both.
type writeValues struct {
	session, thread, ask, document, issue, project string
	through, until                                 string
}

// sent is the values v names a row by, in the order an answer is normalized by (sightNormalized): a
// session's id and an issue's key hold HIDDEN's key, so each is taken out before the key is.
func (v writeValues) sent() []string {
	return []string{v.session, v.thread, v.ask, v.document, v.issue, v.project}
}

// hiddenWrites are the writes of the sightFiltered rows whose handlers hold the rows a write names
// to its caller's viewer, each with the path and body it is sent at values: a message to a session,
// a broadcast to it, the caller's mark of the session, an ask, a document, an issue and a thread,
// the Inbox's narrowing to a project, and a Define of an ask's words. ready, where it is set,
// writes the row of HIDDEN's the write changes, in a state the write moves, for sightControl and
// for the two viewers who do not see HIDDEN (readySnoozes, readyUnpinned, readyThread), and answers
// the thread it wrote; every other write adds a row of its caller's own.
var hiddenWrites = []struct {
	name  string
	ready func(t *testing.T, f *sightFixture) string
	at    func(v writeValues) (path string, body any)
}{
	{"POST /api/v1/agents/{session_id}/messages", nil, func(v writeValues) (string, any) {
		return "/api/v1/agents/" + v.session + "/messages", map[string]any{"body": "A note for the session.", "delivery": "aside"}
	}},
	{"POST /api/v2/agents/{session_id}/messages", nil, func(v writeValues) (string, any) {
		return "/api/v2/agents/" + v.session + "/messages", map[string]any{"body": "A note for the session.", "delivery": "aside"}
	}},
	{"POST /api/v1/broadcasts", nil, func(v writeValues) (string, any) {
		return "/api/v1/broadcasts", map[string]any{"body": "A broadcast for the session.", "delivery": "btw", "session_ids": []string{v.session}}
	}},
	{"POST /api/v2/broadcasts", nil, func(v writeValues) (string, any) {
		return "/api/v2/broadcasts", map[string]any{"body": "A broadcast for the session.", "delivery": "btw", "session_ids": []string{v.session}}
	}},
	{"PUT /api/v1/me/agents/{session_id}/state", nil, func(v writeValues) (string, any) {
		return "/api/v1/me/agents/" + v.session + "/state", map[string]any{"read_through": v.through}
	}},
	{"PUT /api/v1/me/asks/{id}/snooze", nil, func(v writeValues) (string, any) {
		return "/api/v1/me/asks/" + v.ask + "/snooze", map[string]any{"snoozed_until": v.until}
	}},
	{"DELETE /api/v1/me/asks/{id}/snooze", readySnoozes, func(v writeValues) (string, any) {
		return "/api/v1/me/asks/" + v.ask + "/snooze", nil
	}},
	{"PUT /api/v1/me/documents/{id}/read", nil, func(v writeValues) (string, any) {
		return "/api/v1/me/documents/" + v.document + "/read", map[string]any{"version": 1}
	}},
	{"PUT /api/v1/me/issues/{key}/state", readyUnpinned, func(v writeValues) (string, any) {
		return "/api/v1/me/issues/" + v.issue + "/state", map[string]any{"pinned": true}
	}},
	{"PUT /api/v1/me/threads/{id}/read", readyThread, func(v writeValues) (string, any) {
		return "/api/v1/me/threads/" + v.thread + "/read", map[string]any{"read_through": v.through}
	}},
	{"POST /api/v1/me/inbox/read", readyThread, func(v writeValues) (string, any) {
		return "/api/v1/me/inbox/read", map[string]any{"read_through": v.through, "project": []string{v.project}}
	}},
	{"POST /api/v1/me/inbox/read-by-type", readyThread, func(v writeValues) (string, any) {
		return "/api/v1/me/inbox/read-by-type", map[string]any{"read_through": v.through, "type": []string{"comment"}, "project": []string{v.project}}
	}},
	{"POST /api/v1/me/inbox/dismiss", readyThread, func(v writeValues) (string, any) {
		return "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": v.through, "project": []string{v.project}}
	}},
	{"POST /api/v1/me/inbox/dismiss-by-type", readyThread, func(v writeValues) (string, any) {
		return "/api/v1/me/inbox/dismiss-by-type", map[string]any{"dismiss_through": v.through, "type": []string{"comment"}, "project": []string{v.project}}
	}},
	{"PATCH /api/v2/me/marks", readyUnpinned, func(v writeValues) (string, any) {
		return "/api/v2/me/marks", map[string]any{"items": []map[string]any{{"kind": "issue", "id": v.issue, "pinned": true}}}
	}},
	{"PATCH /api/v2/me/marks/{kind}/{id}", readyUnpinned, func(v writeValues) (string, any) {
		return "/api/v2/me/marks/issue/" + v.issue, map[string]any{"pinned": true}
	}},
	{"POST /api/v1/definitions", nil, func(v writeValues) (string, any) {
		return "/api/v1/definitions", map[string]any{"ask_id": v.ask, "words": []string{"tour"}}
	}},
	{"POST /api/v2/definitions", nil, func(v writeValues) (string, any) {
		return "/api/v2/definitions", map[string]any{"ask_id": v.ask, "words": []string{"tour"}}
	}},
}

// holdHiddenWrites sends each write of hiddenWrites, its row of routes by name, once its ready has
// readied the rows it changes:
//
//   - as sightRestricted and as sightOutsider at HIDDEN's values, it changes no row of any table
//     (databaseFingerprint), calls no model, and answers what the same write answers at rows nobody
//     holds: one status, one set of headers and one body once the two writes' values are one
//     placeholder (sightNormalized);
//   - as sightControl, who sees HIDDEN, at HIDDEN's values, it is taken and changes a row, so the
//     same write by a viewer its handler failed to hold would change one too.
func (f *sightFixture) holdHiddenWrites(t *testing.T, tour *routeTour, routes map[string]apiRoute) {
	t.Helper()
	for _, write := range hiddenWrites {
		route, walked := routes[write.name]
		if !walked {
			t.Errorf("%s is no sightFiltered write the server mounts", write.name)
			continue
		}
		hidden := writeValues{session: f.hiddenSession, ask: f.hidden.ask, document: f.hidden.document, issue: f.hidden.issue,
			project: sightHidden}
		if write.ready != nil {
			hidden.thread = write.ready(t, f)
		}
		now := time.Now().UTC()
		hidden.through, hidden.until = now.Format(time.RFC3339Nano), now.Add(48*time.Hour).Format(time.RFC3339Nano)
		missing := writeValues{session: "session-nobody-holds-0001", thread: uuid.NewString(), ask: uuid.NewString(),
			document: uuid.NewString(), issue: sightHidden + "-1999999999", project: "ZNOPE", through: hidden.through, until: hidden.until}
		path, body := write.at(hidden)
		missingPath, missingBody := write.at(missing)
		call, missingCall := sightCall{target: path, sent: hidden.sent()}, sightCall{target: missingPath, sent: missing.sent()}
		for _, login := range []string{sightRestricted, sightOutsider} {
			request := fmt.Sprintf("%s %s at HIDDEN's values as %s", route.Method, path, login)
			awaitBackgroundWrites(t, f.rig.served)
			before, calls := databaseFingerprint(t, f.rig.database), len(tour.rewriteModel.Requests())
			answer := dispatchRequest(t, f.rig.handler, route.Method, path, body, login)
			awaitBackgroundWrites(t, f.rig.served)
			assertUnchanged(t, request, before, databaseFingerprint(t, f.rig.database))
			if made := len(tour.rewriteModel.Requests()) - calls; made != 0 {
				t.Errorf("%s made %d model calls, want none", request, made)
			}
			nobody := dispatchRequest(t, f.rig.handler, route.Method, missingPath, missingBody, login)
			held, absent := sightNormalized(answer.Body.String(), call), sightNormalized(nobody.Body.String(), missingCall)
			if answer.Code != nobody.Code || held != absent || !sightSameHeaders(answer.Header(), call, nobody.Header(), missingCall) {
				t.Errorf("%s answered %d %v %.600s, and at rows nobody holds (%s) %d %v %.600s; want one answer once each value is a placeholder",
					request, answer.Code, answer.Header(), held, missingPath, nobody.Code, nobody.Header(), absent)
			}
		}
		awaitBackgroundWrites(t, f.rig.served)
		before := databaseFingerprint(t, f.rig.database)
		taken := dispatchRequest(t, f.rig.handler, route.Method, path, body, sightControl)
		awaitBackgroundWrites(t, f.rig.served)
		if taken.Code/100 != 2 || maps.Equal(before, databaseFingerprint(t, f.rig.database)) {
			t.Errorf("%s %s at HIDDEN's values as %s, who sees HIDDEN, answered %d %.600s; want the write taken and a row changed",
				route.Method, path, sightControl, taken.Code, taken.Body.String())
		}
	}
}

// whileListed runs write while HIDDEN's list names sightOutsider and sightRestricted, and then takes
// them off it, as a project's list names a person for a time: what each writes in HIDDEN then stays
// its own row of HIDDEN's, which it may not change once it no longer sees HIDDEN.
func (f *sightFixture) whileListed(t *testing.T, write func()) {
	t.Helper()
	ctx, by := context.Background(), model.Actor{Kind: "user", ID: "alice"}
	for _, login := range []string{sightOutsider, sightRestricted} {
		accessWrite(t, f.rig.database, "name "+login+" on HIDDEN's list", func(tx pgx.Tx) error {
			_, _, err := access.AddPrincipal(ctx, tx, f.rig.deps.Events, sightHidden, access.PrincipalPerson, login, by)
			return err
		})
	}
	write()
	for _, login := range []string{sightOutsider, sightRestricted} {
		accessWrite(t, f.rig.database, "take "+login+" off HIDDEN's list", func(tx pgx.Tx) error {
			_, _, err := access.RemovePrincipal(ctx, tx, f.rig.deps.Events, sightHidden, access.PrincipalPerson, login, by)
			return err
		})
	}
}

// readyWrite is method at path with body as login, failing t unless it answered status.
func (f *sightFixture) readyWrite(t *testing.T, method, path string, body any, login string, status int) {
	t.Helper()
	if written := dispatchRequest(t, f.rig.handler, method, path, body, login); written.Code != status {
		t.Fatalf("%s %s as %s: %d %s, want %d", method, path, login, written.Code, written.Body.String(), status)
	}
}

// readySnoozes snoozes HIDDEN's ask for sightControl, sightOutsider and sightRestricted, so each
// holds a snooze an un-snooze ends.
func readySnoozes(t *testing.T, f *sightFixture) string {
	t.Helper()
	path := "/api/v1/me/asks/" + f.hidden.ask + "/snooze"
	snooze := func(login string) {
		f.readyWrite(t, http.MethodPut, path, map[string]any{"snoozed_until": time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339Nano)},
			login, http.StatusOK)
	}
	f.whileListed(t, func() {
		snooze(sightOutsider)
		snooze(sightRestricted)
	})
	snooze(sightControl)
	return ""
}

// readyUnpinned writes HIDDEN's issue unpinned for sightControl, sightOutsider and sightRestricted,
// so a pin moves each one's state of it.
func readyUnpinned(t *testing.T, f *sightFixture) string {
	t.Helper()
	path := "/api/v1/me/issues/" + f.hidden.issue + "/state"
	f.whileListed(t, func() {
		f.readyWrite(t, http.MethodPut, path, map[string]any{"pinned": false}, sightOutsider, http.StatusOK)
		f.readyWrite(t, http.MethodPut, path, map[string]any{"pinned": false}, sightRestricted, http.StatusOK)
	})
	f.readyWrite(t, http.MethodPut, path, map[string]any{"pinned": false}, sightControl, http.StatusOK)
	return ""
}

// readyThread writes a thread on HIDDEN's issue that sightOutsider begins and sightRestricted,
// sightControl and alice, last, reply in, so it is unread to each of the three and in each one's
// Inbox, and answers the thread.
func readyThread(t *testing.T, f *sightFixture) string {
	t.Helper()
	comments := "/api/v1/issues/" + f.hidden.issue + "/comments"
	reply := func(thread, login string) {
		seededRowID(t, login+"'s reply in a thread of HIDDEN's", http.StatusCreated, dispatchRequest(t, f.rig.handler, http.MethodPost, comments,
			map[string]any{"body": "A reply on HIDDEN by " + login + ".", "reply_to": thread}, login))
	}
	var thread string
	f.whileListed(t, func() {
		thread = seededRowID(t, sightOutsider+"'s comment on HIDDEN's issue", http.StatusCreated, dispatchRequest(t, f.rig.handler,
			http.MethodPost, comments, map[string]any{"body": "A remark on HIDDEN by " + sightOutsider + "."}, sightOutsider))
		reply(thread, sightRestricted)
	})
	reply(thread, sightControl)
	reply(thread, "alice")
	return thread
}
