package api

import (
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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func (f *sightFixture) hiddenMarkers() []string {
	markers := []string{sightHidden, f.hidden.document, f.hidden.ask, f.hidden.comment, f.hidden.message, f.hidden.result,
		f.hiddenSession, f.hiddenFile}
	if f.hiddenHandoff != "" {
		markers = append(markers, f.hiddenHandoff)
	}
	return append(markers, f.walkMarkers...)
}

type sightCall struct {
	target string
	sent   []string
	short  bool
	file   bool
}

func (f *sightFixture) valuesAt(of projectFixture) map[string]string {
	switch of.key {
	case sightHidden:
		return f.walkValues
	case sightSeen:
		return f.seenValues
	}
	return nil
}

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

func (f *sightFixture) calls(route apiRoute, of projectFixture) []sightCall {
	sent := func(path string) []string {
		var values []string
		for _, name := range PatternWildcards(route.Pattern) {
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
		values := sent(path)
		if parsed, err := url.ParseQuery(query); err == nil {
			for _, named := range parsed {
				values = append(values, named...)
			}
		}
		calls = append(calls, sightCall{target: path + "?" + query, sent: values})
	}
	if route.ProjectOf == projectPathArtifact && of.key == sightHidden && f.hiddenFile != "" && strings.Contains(path, of.document) {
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

func sightNormalized(body string, call sightCall) string {
	for i, sent := range call.sent {
		if sent != "" && sent != "x" {
			body = strings.ReplaceAll(body, sent, fmt.Sprintf("<value %d>", i))
		}
	}
	return body
}

func (f *sightFixture) rowQueries(route apiRoute, of projectFixture) []string {
	if set, held := f.valuesAt(of)[route.Method+" "+route.Pattern+" ?"]; held {
		return []string{set}
	}
	now := time.Now().UTC().Truncate(time.Second)
	window := url.Values{"from": {now.Add(-time.Hour).Format(time.RFC3339)}, "to": {now.Add(time.Hour).Format(time.RFC3339)}}.Encode()
	switch pattern := route.Pattern; {
	case strings.HasSuffix(pattern, "/changes"):
		if route.columns {
			return []string{"version_from=1&version_to=2"}
		}
		return []string{"version_from=1&version_to=2", "from=1&to=2"}
	case strings.HasSuffix(pattern, "/reference-reads"):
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
		return []string{url.Values{"q": {f.lookup(`select name from projects where key = $1`, of.key)}}.Encode()}
	case strings.HasSuffix(pattern, "/repositories/{owner}/{repo}/snippet"):
		return []string{url.Values{"blob": {sightSnippetCommit + "/" + sightSnippetPath}, "from": {"1"}}.Encode()}
	case strings.HasSuffix(pattern, "/design-gate-changes"):
		return []string{"day=" + sightDesignGateDay}
	case strings.HasSuffix(pattern, "/workflow-changes"):
		return []string{"day=" + sightDesignGateDay}
	}
	return nil
}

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

var sightKnownLeaks = map[string][]string{
	"GET /api/v1/issues/{key}":          {"blocked_by[]", "children[].key", "children[].title", "needs[]"},
	"GET /api/v2/issues/{key}":          {"blocked_by[]", "needs[]"},
	"GET /api/v2/projects/{key}/issues": {"items[].blocked_by[]", "items[].needs[]"},
	"GET /api/v1/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
	"GET /api/v2/issues/{key}/map":      {"lanes[].cards[].key", "lanes[].cards[].title"},
}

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
	"GET /api/v2/merge-window/labels":                          "the merge window's writes of its held label on pull requests, no project's row",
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
	"GET /api/v1/projects/{key}/privacy-state": "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/projects/{key}/privacy-state": "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/ci-verification": "the walk's query values fail its required issue, owner, repo, number and sha with 400 before " +
		"its viewer statement runs; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as 404, with a naming token as its control",
	"GET /api/v1/ci-verification": "the walk's query values fail its required issue, owner, repo, number and sha with 400 before " +
		"its viewer statement runs; TestCIVerificationAuthorizesBeforeReadingCI holds a hidden issue as 404, with a naming token as its control",
}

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

func (f *sightFixture) asEmpty(body string) string {
	return strings.NewReplacer(
		f.hidden.issue, f.empty.issue, f.hidden.document, f.empty.document, f.hidden.ask, f.empty.ask,
		f.hidden.comment, f.empty.comment, f.hidden.message, f.empty.message, f.hidden.result, f.empty.result,
		sightHidden, f.empty.key, "Hidden", "Empty",
	).Replace(body)
}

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

// TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
// its test hooks, through the server whole:
//
//   - sightRestricted is sent every read, and every write the row's class refuses it, at HIDDEN's
//     values, and every read at SEEN's, including its issue blocked by HIDDEN and its child of
//     HIDDEN's issue: no field of an answer holds anything of HIDDEN (hiddenMarkers) beyond the
//     values the request sent and the fields sightKnownLeaks names. Where a sightPath row refuses it, its answer is its answer at
//     the values of rows nobody holds (sightMissing), byte for byte once each value is a
//     placeholder (sightNormalized), and where another class refuses it the answer is 403
//     RESTRICTED_MEMBER;
//   - sightOutsider, a full member who does not see HIDDEN, is held the same way on every row but
//     a sightUntilPrivate one. There the gate admits every full member, since no statement holds
//     those rows to a viewer yet, so the walk holds such a row to admitting it and counts it
//     (unheld): its answer may name HIDDEN, as main's answer to every caller does, until
//     INFRA-6168's row policies (slices 2, 3, 9 and 11) and Wave E's E3 hold those rows to what
//     their caller sees. The restricted member is refused there, and that refusal is checked;
//   - on a row where a person at a browser meets its caller rule's own refusal whatever row its
//     path names (answersEveryBrowserItsRule), both are answered that refusal: by the caller gate
//     in front of the sight gate, or by its late part behind a sight gate that passes a browser
//     on; on a sightPath row that answer is its answer at the values of rows nobody holds, byte
//     for byte once each value is a placeholder;
//   - sightControl, who sees HIDDEN, is sent every read at HIDDEN's values: a sightOwn or
//     sightDeployment row answers nothing of HIDDEN, and every sightPath, sightFiltered and
//     sightOpenOnly row but those sightBlindExempt names must read HIDDEN in at least one call: its
//     answer holds something of HIDDEN, or differs from its answer at EMPTY's values (asEmpty),
//     which a count does; a call that names no row of either project, the same call at both, reads
//     HIDDEN when the control's answer differs from sightOutsider's. A row that does none of these
//     is blind and fails, since a walk that read nothing of HIDDEN there could not have seen a leak
//     of it. A sightUntilPrivate row is not held to reading HIDDEN: the walk checks no full
//     member's answer there for a leak, so reading HIDDEN would prove nothing of it.
//
// The walk is dealt to sightWalkParts parts, each a test of its own (sightWalkDeal says which
// rows each walks: by each row's measured seconds, with the search and related rows together in
// one part), and each part holds the deal to the rows the server mounts: every row the server
// lists is dealt to exactly one of the parts, the part walks or leaves out as a test hook every
// row dealt to it, and it walks each report row dealt to it (holdSightWalkPart).
//
// newSightWalk seeds a part's tour, server, database and fixture, as above, and walkSightPart walks
// the rows of one part in the order the server lists them.
func newSightWalk(t *testing.T) *sightWalk {
	tour := newRouteTour(t)
	var seenChild, reportIssue string
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seenChild = createdIssue(t, "file SEEN's child of HIDDEN's issue", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Cross-project child", "parent": f.hidden.issue, "force": true})).Key
		reportIssue = createdIssue(t, "file HIDDEN's issue for the report walk", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightHidden, "title": "Private report for the sight walk", "force": true})).Key
	})
	const privateReportText = "private-report-body-for-the-sight-walk"
	privateReport := seedStepReportRead(t, f.rig, reportIssue, sightControl, `{"summary":"`+privateReportText+`"}`)
	reportPaths := privateReport.paths()
	if plantOn("SP-report") {
		reportPaths["GET /api/v2/plant-never-mounted"] = "/api/v2/plant-never-mounted"
	}
	for name := range reportPaths {
		f.walkValues[name+" {key}"] = privateReport.Issue
		f.walkValues[name+" {run}"] = privateReport.Run
	}
	f.walkValues[receiptReportReadRow+" {receipt}"] = privateReport.ID
	otherWorker := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	reportMarkers := []string{sightHidden, privateReport.ID, privateReport.Run, privateReport.HandoffID, privateReport.Session, privateReport.Summary, privateReportText}
	f.empty = seedEmptyProject(t, f.rig)
	if searched := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/search-results?q=Hidden+work", nil, sightControl); searched.Code != http.StatusOK {
		t.Fatalf("search HIDDEN's work as %s: %d %s", sightControl, searched.Code, searched.Body.String())
	}
	awaitBackgroundWrites(t, f.rig.served)
	return &sightWalk{f: f, seenChild: seenChild, privateReport: privateReport, reportPaths: reportPaths, otherWorker: otherWorker, reportMarkers: reportMarkers}
}

// sightWalk is what every part of the sight walk walks: the seeded fixture and its server, SEEN's
// child of HIDDEN's issue, the private step report, the report rows it signs, the signed worker of
// SEEN who reads it and the report's markers.
type sightWalk struct {
	f             *sightFixture
	seenChild     string
	privateReport stepReportRead
	reportPaths   map[string]string
	otherWorker   tourCaller
	reportMarkers []string
}

func walkSightPart(t *testing.T, walk *sightWalk, part int, mine map[string]bool) sightWalkTally {
	f, seenChild, privateReport, otherWorker, reportMarkers := walk.f, walk.seenChild, walk.privateReport, walk.otherWorker, walk.reportMarkers
	reportPaths := maps.Clone(walk.reportPaths)
	markers := f.hiddenMarkers()
	walked, hooks, blind := 0, 0, 0
	unheld := map[string]bool{}
	checkLeaks := func(route apiRoute, call sightCall, login string, response *httptest.ResponseRecorder) {
		name := route.Method + " " + route.Pattern
		for _, field := range leakedFields(response.Body.String(), markers, call) {
			if !slices.Contains(sightKnownLeaks[name], field) {
				t.Errorf("%s (%s) at %s as %s: field %q names HIDDEN, and sightKnownLeaks does not list it: %d %.600s", name,
					route.Sight, call.target, login, field, response.Code, response.Body.String())
			}
		}
	}
	waiting := f.seen
	waiting.issue = f.seenWaiting
	child := f.seen
	child.issue = seenChild
	routes := f.rig.served.routes()
	// timed is the row the walk is in and since when, so each row's seconds run to the next
	// row's start, whichever way the row ends (logRowSeconds).
	var timed string
	var timedSince time.Time
	logTimed := func() {
		if timed != "" {
			logRowSeconds(t, sightSecondsPath, timed, time.Since(timedSince))
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		if !mine[name] {
			continue
		}
		logTimed()
		timed, timedSince = name, time.Now()
		if _, report := reportPaths[name]; plantOn("SP-report-part") && report {
			t.Logf("PLANT: the report row %s is counted as a test hook", name)
			hooks++
			continue
		}
		if strings.Contains(route.Pattern, "~test") || strings.Contains(route.Pattern, "/_test") {
			hooks++
			continue
		}
		walked++
		read := route.Method == http.MethodGet
		for _, call := range f.calls(route, f.hidden) {
			for _, login := range []string{sightRestricted, sightOutsider} {
				if answersEveryBrowserItsRule(route) {
					response := f.serve(route, call, login)
					if !answersCode(gateRefusalOf(response).Code, route.Caller.refusalCode()) {
						t.Errorf("%s at %s as %s answered %d %.600s, want its caller rule's refusal, %s", name, call.target, login,
							response.Code, response.Body.String(), route.Caller.refusalCode())
					}
					if route.Sight != sightPath || call.short {
						checkLeaks(route, call, login, response)
						continue
					}
					missingCall := f.missingCall(route, call)
					missing := f.serve(route, missingCall, login)
					hidden, absent := sightNormalized(response.Body.String(), call), sightNormalized(missing.Body.String(), missingCall)
					if response.Code != missing.Code || hidden != absent || !sightSameHeaders(response.Header(), call, missing.Header(), missingCall) {
						t.Errorf("%s at %s as %s answered %d %v %.600s, and at a row nobody holds (%s) %d %v %.600s; want one answer for both",
							name, call.target, login, response.Code, response.Header(), hidden, missingCall.target, missing.Code, missing.Header(), absent)
					}
					continue
				}
				refused := sightWalkWant(route, login, true)
				if !read && !refused {
					continue
				}
				response := f.serve(route, call, login)
				if route.Sight == sightUntilPrivate && !refused {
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
				case route.Sight == sightProjectSettings && login == sightRestricted:
					missing := f.serve(route, f.missingCall(route, call), login)
					if response.Code != http.StatusForbidden || gateRefusalOf(response).Code != apicode.RestrictedMember.Name() ||
						missing.Code != response.Code || missing.Body.String() != response.Body.String() {
						t.Errorf("%s as the limited member: hidden project %d %s, missing project %d %s; want one RESTRICTED_MEMBER refusal",
							name, response.Code, response.Body.String(), missing.Code, missing.Body.String())
					}
				case route.Sight == sightPath || route.Sight == sightProjectSettings:
					// hidden-target check holds (withinSeenTarget), the route's own answer of a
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
		reportPath, signed := reportPaths[name]
		if signed {
			delete(reportPaths, name)
		}
		emptyCalls := f.calls(route, f.empty)
		for i, call := range f.calls(route, f.hidden) {
			if signed {
				if call.target != reportPath {
					t.Fatalf("%s: the sight walk sent %s, want the seeded report at %s", name, call.target, reportPath)
				}
				worker := privateReport.worker
				privateReport.requireReceipt(t, call.target, f.rig.serve(worker.Broker.presenting(t, route.Method, call.target, worker.Token, nil)))
				seen = true

				missingCall := f.missingCall(route, call)
				if missingCall.target == call.target {
					t.Fatalf("%s: the missing issue control still names the seeded report at %s", name, call.target)
				}
				send := func(path string) *httptest.ResponseRecorder {
					return f.rig.serve(otherWorker.Broker.presenting(t, route.Method, path, otherWorker.Token, nil))
				}
				hidden, missing := send(call.target), send(missingCall.target)
				if !refusedByTheGate(route, hidden) || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
					!sightSameHeaders(hidden.Header(), sightCall{}, missing.Header(), sightCall{}) {
					t.Errorf("%s as a signed worker of %s: private report %d %v %s, missing issue %d %v %s; want identical 404 issue refusals",
						name, sightSeen, hidden.Code, hidden.Header(), hidden.Body, missing.Code, missing.Header(), missing.Body)
				}
				if fields := leakedFields(hidden.Body.String(), reportMarkers, sightCall{}); len(fields) != 0 {
					t.Errorf("%s discloses private report fields %v to a signed worker of %s: %s", name, fields, sightSeen, hidden.Body)
				}
				continue
			}
			response := f.serve(route, call, sightControl)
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
		for _, of := range []projectFixture{f.seen, waiting, child} {
			for _, call := range f.calls(route, of) {
				for _, login := range []string{sightRestricted, sightOutsider} {
					if route.Sight == sightUntilPrivate && login == sightOutsider {
						continue
					}
					checkLeaks(route, call, login, f.serve(route, call, login))
				}
			}
		}
	}
	logTimed()
	t.Logf("part %d of %d walked %d rows and left out %d test hooks", part+1, sightWalkParts, walked, hooks)
	return sightWalkTally{walked: walked, hooks: hooks, blind: blind, unheld: unheld, unwalkedReports: reportPaths}
}

// sightWalkParts is how many parts the sight walk deals its rows to: the tests
// TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1 to Part8.
const sightWalkParts = 8

// sightSecondsPath holds each row's walk seconds on a hosted runner: the median of the seconds
// between the row's start and the next row's start in the hosted sight walks that INFRA-9347's
// pull request names. sightWalkDeal weighs the rows by it.
const sightSecondsPath = "testdata/sight_walk_seconds.tsv"

func sightPartName(part int) string {
	return fmt.Sprintf("part %d of %d", part+1, sightWalkParts)
}

// sightWalkDeal deals the rows the server lists (names, in the server's order, of routes) to the
// parts. No walked write is admitted, but some reads store what later reads answer: a search
// stores a search record, which the search-records rows list, and a related read refreshes the
// term statistics that later search and related reads rank by. So every row whose pattern names
// search or related goes to the last part, which walks them in the server's order, as one walk
// of every row does. Of the other rows, the heaviest walks alone in the first part: the OpenAPI
// document's first render, whose seconds vary most from runner to runner, so no other row waits
// on it. The rest are dealt to the parts between by their measured seconds (dealBySeconds), and
// each part walks its rows in the server's order.
func sightWalkDeal(names []string, routes []apiRoute, seconds rowSeconds) [][]string {
	dealt := make([][]string, sightWalkParts)
	var rest []string
	for at, route := range routes {
		if sightSearchesOrRelates(route) {
			dealt[sightWalkParts-1] = append(dealt[sightWalkParts-1], names[at])
		} else {
			rest = append(rest, names[at])
		}
	}
	if len(rest) == 0 {
		return dealt
	}
	weigh := seconds.weigh(rest)
	heaviest := 0
	for at, name := range rest {
		if weigh(name) > weigh(rest[heaviest]) {
			heaviest = at
		}
	}
	dealt[0] = []string{rest[heaviest]}
	copy(dealt[1:], dealBySeconds(slices.Delete(slices.Clone(rest), heaviest, heaviest+1), sightWalkParts-2, weigh))
	return dealt
}

// sightSearchesOrRelates reports whether route's pattern names search or related, the rows
// sightWalkDeal deals to the last part.
func sightSearchesOrRelates(route apiRoute) bool {
	return strings.Contains(route.Pattern, "search") || strings.Contains(route.Pattern, "related")
}

// sightDealShape is what is wrong with the shape of a deal of the rows the server lists (names,
// in the server's order, of routes), each found from the route list and not from the deal: the
// last part must hold every search and related row, in the server's order, and no other row, and
// the first part the heaviest of the other rows alone.
func sightDealShape(dealt [][]string, names []string, routes []apiRoute, seconds rowSeconds) []string {
	var searches, rest []string
	for at, route := range routes {
		if sightSearchesOrRelates(route) {
			searches = append(searches, names[at])
		} else {
			rest = append(rest, names[at])
		}
	}
	var problems []string
	if last := dealt[sightWalkParts-1]; !slices.Equal(last, searches) {
		problems = append(problems, fmt.Sprintf("%s holds %d rows, first %q, want the %d search and related rows in the server's order, first %q",
			sightPartName(sightWalkParts-1), len(last), last[:min(len(last), 3)], len(searches), searches[:min(len(searches), 3)]))
	}
	if len(rest) == 0 {
		return problems
	}
	weigh := seconds.weigh(rest)
	heaviest := rest[0]
	for _, name := range rest[1:] {
		if weigh(name) > weigh(heaviest) {
			heaviest = name
		}
	}
	if first := dealt[0]; !slices.Equal(first, []string{heaviest}) {
		problems = append(problems, fmt.Sprintf("%s holds %d rows, first %q, want the heaviest row that is no search or related row, %s (%.2f s), alone",
			sightPartName(0), len(first), first[:min(len(first), 3)], heaviest, weigh(heaviest)))
	}
	return problems
}

// sightWalkTally is what one part of the sight walk counted: the rows it walked, the test hooks it
// left out, its blind rows, the rows no statement holds yet, and the report rows it did not walk.
type sightWalkTally struct {
	walked, hooks, blind int
	unheld               map[string]bool
	unwalkedReports      map[string]string
}

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart2(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart3(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart4(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart5(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart6(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7(t *testing.T) { holdSightWalkPart(t) }

func TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart8(t *testing.T) { holdSightWalkPart(t) }

// sightWalkTests is the sight walk's parts in their order, which testPartOf holds to
// sightWalkParts.
func sightWalkTests() []func(*testing.T) {
	return []func(*testing.T){
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart1,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart2,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart3,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart4,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart5,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart6,
		TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7,
		plantPick("SP-table", TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart7, TestTheMountedServerHoldsAHiddenViewerOnEveryRowPart8),
	}
}

// holdSightWalkPart takes its part's place from the running test's name among the parts
// (sightWalkTests, testPartOf), seeds a sight walk (newSightWalk), deals every row its server
// lists to the parts (sightWalkDeal), walks the rows dealt to part (walkSightPart) and holds them
// to the deal: the server lists every row it mounts, the deal deals each row to exactly one part
// and leaves no part empty (dealProblems), the last part holds the search and related rows in the
// server's order and the first the heaviest other row alone (sightDealShape), each report row is a
// listed row, and the part walks or leaves out as a test hook every row dealt to it and walks each
// report row dealt to it.
func holdSightWalkPart(t *testing.T) {
	t.Parallel()
	part := testPartOf(t, sightWalkParts, sightWalkTests())
	walk := newSightWalk(t)
	served := walk.f.rig.served
	mounted := len(served.routeIndex) + len(served.routeIndexV2)
	routes := plantDropRoute(t, served.routes())
	if len(routes) != mounted {
		t.Fatalf("the server lists %d rows and mounts %d, want a list of every row it mounts", len(routes), mounted)
	}
	names := make([]string, len(routes))
	for at, route := range routes {
		names[at] = route.Method + " " + route.Pattern
	}
	seconds := readRowSeconds(t, sightSecondsPath)
	if plantOn("SP-weight") {
		seconds["GET /api/v2/plant-unused"] = 1
	}
	logUnusedSeconds(t, sightSecondsPath, seconds, names)
	dealt := sightWalkDeal(names, routes, seconds)
	if plantOn("SP-swap") {
		t.Logf("PLANT: parts 1 and 2 swap their rows")
		dealt[0], dealt[1] = dealt[1], dealt[0]
	}
	if plantOn("SP-misplace") {
		t.Logf("PLANT: %s walks in the last part and %s alone in the first", dealt[0][0], dealt[1][0])
		dealt[sightWalkParts-1] = append(dealt[sightWalkParts-1], dealt[0]...)
		dealt[0] = []string{dealt[1][0]}
		dealt[1] = dealt[1][1:]
	}
	if plantOn("SP-deal") {
		t.Logf("PLANT: the deal drops %s", dealt[1][0])
		dealt[1] = dealt[1][1:]
	}
	if plantOn("SP-dup") {
		t.Logf("PLANT: the deal deals %s to part 3 too", dealt[1][0])
		dealt[2] = append(dealt[2], dealt[1][0])
	}
	if plantOn("SP-alone") {
		t.Logf("PLANT: the deal moves %s beside %s", dealt[1][0], dealt[0][0])
		dealt[0] = append(dealt[0], dealt[1][0])
		dealt[1] = dealt[1][1:]
	}
	if problems := dealProblems(names, dealt, sightWalkParts, sightPartName); len(problems) != 0 {
		t.Fatalf("the deal of the %d rows the server lists to the %d parts: %s", len(names), sightWalkParts, strings.Join(problems, "; "))
	}
	if problems := sightDealShape(dealt, names, routes, seconds); len(problems) != 0 {
		t.Fatalf("the shape of the deal: %s", strings.Join(problems, "; "))
	}
	mine := map[string]bool{}
	for _, name := range dealt[part] {
		mine[name] = true
	}
	if plantOn("SP-count") {
		t.Logf("PLANT: the part skips %s", dealt[part][len(dealt[part])-1])
		delete(mine, dealt[part][len(dealt[part])-1])
	}
	unlisted, reportsHere := maps.Clone(walk.reportPaths), map[string]bool{}
	for _, name := range names {
		if _, report := unlisted[name]; report {
			delete(unlisted, name)
			reportsHere[name] = mine[name]
		}
	}
	if len(unlisted) != 0 {
		t.Errorf("the report rows %v are no rows the server lists, so no part walks them", slices.Sorted(maps.Keys(unlisted)))
	}
	tally := walkSightPart(t, walk, part, mine)
	if tally.walked == 0 || tally.walked+tally.hooks != len(dealt[part]) {
		t.Fatalf("part %d of %d walked %d rows and left out %d test hooks, want every one of the %d dealt to it of the %d the server mounts",
			part+1, sightWalkParts, tally.walked, tally.hooks, len(dealt[part]), mounted)
	}
	for name, here := range reportsHere {
		if _, unwalked := tally.unwalkedReports[name]; here && unwalked {
			t.Errorf("part %d of %d missed the report row %s dealt to it", part+1, sightWalkParts, name)
		}
	}
	t.Logf("part %d of %d walked %d rows, left out %d test hooks of the %d dealt to it; %d blind; %d held by no statement yet, whose answer to a full member may name HIDDEN",
		part+1, sightWalkParts, tally.walked, tally.hooks, len(dealt[part]), tally.blind, len(tally.unheld))
}
