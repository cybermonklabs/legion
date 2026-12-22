package api

import (
	"encoding/json"
	"fmt"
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

	"github.com/sjawhar/envoy/internal/contracts"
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
	case strings.HasSuffix(pattern, "/design-gate-changes"):
		// The day seedHiddenDesignGateChange records a change of HIDDEN's issue on, at every
		// project's values, as the route reads no project from its query.
		return []string{"day=" + sightDesignGateDay}
	case strings.HasSuffix(pattern, "/workflow-changes"):
		// The day seedHiddenWorkflowChange records a write of a plan of HIDDEN's issue on, at every
		// project's values, as the route reads no project from its query.
		return []string{"day=" + sightDesignGateDay}
	}
	return nil
}

// serve is call sent as login at a browser: a read with no body, and a write with its route's probe
// body and a key of its own. A keyed write's answer echoes that key, which differs from request to
// request whatever row it names, so an echo of the request's own key is written as one placeholder,
// as sightNormalized writes a value the call sent; any other key in the answer stands as it is.
func (f *sightFixture) serve(route apiRoute, call sightCall, login string) *httptest.ResponseRecorder {
	var request *http.Request
	key := ""
	if route.Method == http.MethodGet {
		request = httptest.NewRequest(route.Method, call.target, nil)
	} else {
		key = uuid.NewString()
		request = httptest.NewRequest(route.Method, call.target, strings.NewReader(routeProbeBody(route)))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
	}
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	if echoed := response.Header().Values(contracts.IdempotencyKeyHeader); key != "" && len(echoed) == 1 && echoed[0] == key {
		response.Header().Set(contracts.IdempotencyKeyHeader, "<the request's own key>")
	}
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

// sightKnownLeaks names, for each row, the fields of its answer that still name HIDDEN's rows to a
// viewer that does not see HIDDEN: the links an issue of SEEN holds into HIDDEN, a parent's child,
// a blocked_by target, and the events and maps that carry them. They are INFRA-6168's to hold, by
// its row policies on issues, events and maps (slices 2, 3 and 9). A7, which makes the first
// project private, needs a release holding slice 11 and so this list empty. The walk fails on a
// leak the list does not name, and on a listed field it no longer sees leak, so the list only
// shrinks.
var sightKnownLeaks = map[string][]string{
	"GET /api/v1/issues/{key}":          {"blocked_by[]", "children[].key", "children[].title", "needs[]"},
	"GET /api/v1/issues/{key}/events":   {"[].payload.blocked_by[]", "[].payload.needs[]", "[].payload.references_changed[].id"},
	"GET /api/v1/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
	"GET /api/v2/issues/{key}":          {"blocked_by[]", "needs[]"},
	"GET /api/v2/issues/{key}/events":   {"items[].payload.blocked_by[]", "items[].payload.needs[]", "items[].payload.references_changed[].id"},
	"GET /api/v2/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
	"GET /api/v2/projects/{key}/issues": {"items[].blocked_by[]", "items[].needs[]"},
}

// sightBlindExempt names each read row the walk does not hold to reading HIDDEN for its control
// viewer, with the reason: rows refused to a restricted member that read no project's row at all,
// so no project's row, HIDDEN's or another's, can be in their answer, a row no person may read,
// and a row whose required query the walk cannot fill, held to its caller by a test of its own.
var sightBlindExempt = map[string]string{
	"GET /api/v1/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/credential-requests":                          "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v1/github/app-installation/{owner}/{repo}":       "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/app-installation": "the GitHub App's installation on a repository, no project's row",
	"GET /api/v2/repositories/{owner}/{repo}/forward-merge":    "a repository's forward-merge state, read from GitHub, no project's row",
	"GET /api/v2/merge-bot/groups":                             "the merge bot's queue of pull requests, no project's row",
	"GET /api/v2/merge-bot/shadow":                             "the merge bot's shadow queue of pull requests, no project's row",
	"GET /api/v2/merge-bot/staging":                            "the merge bot's stagings of pull requests, no project's row",
	"GET /api/v2/merge-bot/journal":                            "the merge bot's journal of the units it landed, no project's row",
	"GET /api/v2/merge-bot/tree-checks":                        "the merge bot's tested-tree checks of pull requests, no project's row",
	"GET /api/v2/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v1/covered-repositories": "a service caller's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read",
	"GET /api/v2/access/projects/{key}/repositories": "a listed reader's alone: every person, the control viewer among them, is refused " +
		"403 PROJECT_REPOSITORY_READER_REQUIRED before anything is read",
	"GET /api/v1/members": "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED " +
		"before anything is read, and a member is a person, no project's row",
	"GET /api/v2/members": "an administrator's alone: every other person, the control viewer among them, is refused 403 ADMIN_REQUIRED " +
		"before anything is read, and a member is a person, no project's row",
	"GET /api/v1/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v2/access/person": "a person's member kind, no project's row, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: " +
		"every person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read",
	"GET /api/v1/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/projects/{key}/membership": "the secrets broker's answer, read by the service accounts DISPATCH_ACCESS_ACCOUNTS names alone: every " +
		"person, the control viewer among them, is refused 403 ACCESS_ACCOUNT_REQUIRED before anything is read; " +
		"TestTheAccessAnswersAdmitOnlyTheAccessAccounts holds it",
	"GET /api/v2/ci-verification": "the walk's query values fail its required issue, owner, repo, number and sha with 400 before " +
		"its viewer statement runs; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as 404, with a naming token as its control",
	"GET /api/v1/ci-verification": "the walk's query values fail its required issue, owner, repo, number and sha with 400 before " +
		"its viewer statement runs; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as 404, with a naming token as its control",
}

// sightSnapshotResolves names each read row whose handler resolves what its caller sees a second
// time, inside the read-only snapshot it reads its rows in, with the reason: the grants it holds
// its rows to are that snapshot's, so no row written after a grant ended is read by it. The walk
// holds such a row to two resolves at most, the gate's and the snapshot's, and fails on a listed
// row it no longer sees resolve twice, so the list only shrinks.
var sightSnapshotResolves = map[string]string{
	"GET /api/v1/agents/{session_id}/messages": "agentConversations reads the conversations and the grants in one snapshot (TestAgentReadsKeepTheVisibilitySnapshot)",
	"GET /api/v2/agents/{session_id}/messages": "agentConversations reads the conversations and the grants in one snapshot (TestAgentReadsKeepTheVisibilitySnapshot)",
	"GET /api/v1/me/replies":                   "readMyReplies reads the page, its total and the grants both use in one snapshot",
	"GET /api/v2/me/threads":                   "readMyReplies reads the page, its total and the grants both use in one snapshot",
	"GET /api/v2/asks":                         "listAsksV2 reads the asks, the source's question map and the grants it holds both to in one snapshot",
	"GET /api/v1/projects/{key}/controller":    "getProjectController reads the binding and the grants it holds the project to in one snapshot (TestAControllerReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v2/projects/{key}/controller":    "getProjectController reads the binding and the grants it holds the project to in one snapshot (TestAControllerReadHoldsItsProjectToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v1/issues/{key}/legion":          "readLegionIssue reads the Legion state and the grants it holds the state to in one snapshot (TestALegionIssueReadHoldsItsStateToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v1/search":                       "runKeywordSearch reads the hits and the grants it holds them to in one snapshot (TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v1/search/results":               "runKeywordSearch reads the hits and the grants it holds them to in one snapshot (TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v2/search-results":               "runKeywordSearch reads the hits and the grants it holds them to in one snapshot (TestASearchHoldsItsRowsToTheGrantsOfItsOwnSnapshot)",
	"GET /api/v1/projects/{key}/related":       "relatedKeywordSearch reads the candidates and the grants it holds them to in one snapshot (TestARelatedCheckHoldsItsRowsToTheGrantsOfItsOwnSnapshot)",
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

// TestEachHandlerThatReadsItsCallerTakesTheGatesRead: the handlers that hold their answer to what
// their caller sees - the merge bot's groups, stagings and tested-tree checks and the search
// records - take the sight gate's one read of it (viewerAt) and resolve it no second time, so each
// request sends the viewer's statement once (isViewerResolve). A project's controller binding is
// held to the grants of its own snapshot instead (sightSnapshotResolves). The mounted walk counts
// the same on each read row it reaches; it sends these merge-bot rows no day, so they stop before
// their handler reads the viewer there.
func TestEachHandlerThatReadsItsCallerTakesTheGatesRead(t *testing.T) {
	t.Parallel()
	statements := &statementCounter{}
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{tracer: statements})
	const project = "ONCE"
	if made := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]string{"key": project, "name": "Read once"}, "alice"); made.Code != http.StatusCreated {
		t.Fatalf("create project %s: %d %s", project, made.Code, made.Body.String())
	}
	now := time.Now().UTC().Truncate(time.Second)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
	const day = "repo=acme/widgets&day=2026-12-07"
	for _, target := range []string{
		"/api/v2/merge-bot/groups?" + day,
		"/api/v2/merge-bot/staging?" + day,
		"/api/v2/merge-bot/tree-checks?" + day,
		"/api/v1/search-records?" + window,
		"/api/v2/search-records?" + window,
	} {
		awaitBackgroundWrites(t, served)
		since := statements.mark()
		response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		awaitBackgroundWrites(t, served)
		if response.Code != http.StatusOK {
			t.Errorf("GET %s as alice: %d %s, want 200", target, response.Code, response.Body.String())
			continue
		}
		if resolves := statements.countResolves(since); resolves != 1 {
			t.Errorf("GET %s resolved what its caller sees %d times, want once (viewerAt)", target, resolves)
		}
	}
}
