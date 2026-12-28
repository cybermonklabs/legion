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
	case f.empty.key:
		return f.emptyValues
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
	case "reader":
		return sightControl, true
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
		for _, name := range patternWildcards(route.Pattern) {
			values = append(values, f.value(route, name, of))
		}
		return values
	}
	path := f.path(route, of, false)
	calls := []sightCall{{target: path, sent: sent(path)}}
	if route.Method == http.MethodGet && strings.HasSuffix(route.Pattern, "/me/marks/{kind}/{id}") {
		calls = relationshipMarkReadCalls(f, route, of)
	}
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
				for _, value := range named {
					values = append(values, value)
					if key, reference := strings.CutPrefix(value, "dispatch://"); reference {
						values = append(values, key)
					}
				}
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
	case pattern == "/api/v1/issues/resolve":
		return []string{
			url.Values{"ref": {of.issue}}.Encode(),
			url.Values{"ref": {"example/sight-" + strings.ToLower(of.key) + "#1"}}.Encode(),
		}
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
	case pattern == "/api/v1/agents/known", pattern == "/api/v2/known-sessions",
		strings.HasSuffix(pattern, "/agents/pods"), strings.HasSuffix(pattern, "/agents/states"):
		session := "x"
		if of.key == sightHidden {
			session = f.hiddenSession
		}
		return []string{url.Values{"id": {session}}.Encode()}
	case pattern == "/api/v1/asks/open", pattern == "/api/v1/near-copy-checks":
		return []string{url.Values{"project": {of.key}}.Encode()}
	case pattern == "/api/v1/references", pattern == "/api/v2/references":
		return []string{url.Values{"to": {"dispatch://" + of.issue}}.Encode()}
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

var sightKnownLeaks = map[string][]string{}

// A document keeps the words its writer gave it, so these fields of SEEN's document hold the reference to HIDDEN that
// its text cites (sightFixture.seenCites). Only that reference is accepted there, and nothing else of HIDDEN.
var sightCitingFields = map[string]string{
	"GET /api/v1/artifacts/{id}/events":                "[].payload.diff",
	"GET /api/v2/artifacts/{id}/events":                "items[].payload.diff",
	"GET /api/v1/events/log":                           "[].payload.diff",
	"GET /api/v2/events":                               "items[].payload.diff",
	"GET /api/v1/artifacts/{id}/text":                  "markdown",
	"GET /api/v1/projects/{key}/artifacts/{slug}/text": "markdown",
	"GET /api/v1/search":                               "results[].snippet",
	"GET /api/v1/search/results":                       "results[].snippet",
	"GET /api/v2/search-results":                       "items[].snippet",
}

var sightBlindExempt = map[string]string{
	"GET /api/v1/credential-requests": "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/credential-requests": "a credential request names a machine and the person asked, never a project's row",
	"GET /api/v2/projects/{key}/exclusion-roster": "one read-only broker service's alone: every person, the control viewer among them, is refused " +
		"403 SERVICE_CALLER_REQUIRED before anything is read; TestProjectExclusionRosterAdmitsOnlyTheProjectReader holds it",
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
	"GET /api/v1/projects/{key}/privacy-state":       "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v2/projects/{key}/privacy-state":       "the control viewer is not a listed store; TestThePrivacyStateAnswersOnlyListedStores uses a listed store as the control",
	"GET /api/v1/people":                             "the directory of people, which TestThePeopleListsAnswerNoLimitedMember holds whole for every full member and closed to a limited one",
	"GET /api/v1/users":                              "the directory of people, which TestThePeopleListsAnswerNoLimitedMember holds whole for every full member and closed to a limited one",
	"GET /api/v2/users":                              "the directory of people, which TestThePeopleListsAnswerNoLimitedMember holds whole for every full member and closed to a limited one",
	"GET /api/v1/agents/{session_id}/stream/history": "the walk has no agent stream; TestSessionTransportHistoryRoutesRespectVisibility has one, with a permitted reader's answer beside the outsider's",
	"GET /api/v2/agents/{session_id}/stream/history": "the walk has no agent stream; TestSessionTransportHistoryRoutesRespectVisibility has one, with a permitted reader's answer beside the outsider's",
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

// decodedWithNumbers keeps each number as it is written, since a marker can be a number that a float64 rounds.
func decodedWithNumbers(body string) (any, bool) {
	var decoded any
	numbers := json.NewDecoder(strings.NewReader(body))
	numbers.UseNumber()
	if !json.Valid([]byte(body)) || numbers.Decode(&decoded) != nil {
		return nil, false
	}
	return decoded, true
}

// withoutOwnMarkedAgents takes the session ID out of the events of login's own agent marks in an event list. Such an
// event answers its maker with the login and the session ID that they sent, also where they may not see the session: its
// absence would show that the session exists. All else in the event stays, and so does the session ID where the payload
// holds anything more.
func withoutOwnMarkedAgents(route apiRoute, login, body string) string {
	if route.Method != http.MethodGet || route.Pattern != "/api/v1/events/log" && route.Pattern != "/api/v2/events" {
		return body
	}
	list, valid := decodedWithNumbers(body)
	if !valid {
		return body
	}
	events, _ := list.([]any)
	if page, paged := list.(map[string]any); paged {
		events, _ = page["items"].([]any)
	}
	for _, item := range events {
		event, _ := item.(map[string]any)
		actor, _ := event["actor"].(map[string]any)
		payload, _ := event["payload"].(map[string]any)
		session, named := payload["session_id"].(string)
		if named && event["type"] == agentMarkEvent && actor["kind"] == "user" && actor["id"] == login &&
			reflect.DeepEqual(payload, map[string]any{"login": login, "session_id": session}) {
			payload["session_id"] = ""
		}
	}
	kept, err := json.Marshal(list)
	if err != nil {
		return body
	}
	return string(kept)
}

func (f *sightFixture) withoutAddressCitedInVisibleText(body string) string {
	decoded, valid := decodedWithNumbers(body)
	if !valid {
		return body
	}
	number := strings.TrimPrefix(f.hidden.issue, sightHidden)
	cited := strings.NewReplacer(
		"dispatch://"+f.hidden.issue+"/spec#b-sight-target", "",
		"dispatch://<mark>"+sightHidden+"</mark>"+number+"/spec#b-sight-target", "",
	)
	var walk func(value any) any
	walk = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				if text, written := inner.(string); written && slices.Contains([]string{"markdown", "diff", "snippet"}, key) {
					value[key] = cited.Replace(text)
					continue
				}
				value[key] = walk(inner)
			}
		case []any:
			for index, inner := range value {
				value[index] = walk(inner)
			}
		}
		return value
	}
	encoded, err := json.Marshal(walk(decoded))
	if err != nil {
		return body
	}
	return string(encoded)
}

// sightLeak is a field that names HIDDEN, and the first entry of the answer's list that holds it there, or the whole
// answer where the field stands in no list.
type sightLeak struct{ field, entry string }

func leakedFields(body string, markers []string, call sightCall) []string {
	var fields []string
	for _, leak := range sightLeaks(body, func(_, text string) bool { return len(heldMarkers(markers, call, text)) > 0 }) {
		fields = append(fields, leak.field)
	}
	return fields
}

func sightLeaks(body string, holds func(field, text string) bool) []sightLeak {
	if !holds("", body) {
		return nil
	}
	decoded, valid := decodedWithNumbers(body)
	if !valid {
		return []sightLeak{{"(body)", body}}
	}
	entries := map[string]any{}
	found := func(field string, entry any) {
		if _, held := entries[field]; !held {
			entries[field] = entry
		}
	}
	var walk func(path string, value, entry any)
	walk = func(path string, value, entry any) {
		switch value := value.(type) {
		case map[string]any:
			for key, inner := range value {
				if holds(path+"{}", key) {
					found(path+"{}", entry)
				}
				walk(strings.TrimPrefix(path+"."+key, "."), inner, entry)
			}
		case []any:
			for _, inner := range value {
				if strings.Contains(path, "[]") {
					walk(path+"[]", inner, entry)
				} else {
					walk(path+"[]", inner, inner)
				}
			}
		case string:
			if holds(path, value) {
				found(path, entry)
			}
		case json.Number:
			if holds(path, value.String()) {
				found(path, entry)
			}
		}
	}
	walk("", decoded, decoded)
	leaks := make([]sightLeak, 0, len(entries))
	for _, field := range slices.Sorted(maps.Keys(entries)) {
		entry, _ := json.Marshal(entries[field])
		leaks = append(leaks, sightLeak{field, string(entry)})
	}
	return leaks
}

// withoutCitation takes the reference that SEEN's document cites out of text, also as a search for HIDDEN marks it.
func (f *sightFixture) withoutCitation(text string) string {
	marked := strings.Replace(f.seenCites, sightHidden, "<mark>"+sightHidden+"</mark>", 1)
	return strings.NewReplacer(f.seenCites, "", marked, "").Replace(text)
}

func requireKnownGlobalSightPositive(t *testing.T, route apiRoute) bool {
	t.Helper()
	switch route.Method + " " + route.Pattern {
	case "GET /api/v1/settings/delivery", "GET /api/v2/settings/delivery":
	default:
		return false
	}
	completed := false
	passed := t.Run("known_global_positive/"+route.Pattern, func(t *testing.T) {
		requireDeliverySettingsSightPositive(t, route)
		completed = !t.Skipped()
	})
	return passed && completed
}

// TestTheMountedServerHoldsAHiddenViewerOnEveryRow walks every row the registered server mounts but
// its test hooks, through the server whole:
//
//   - sightRestricted is sent every read, and every write the row's class refuses it, at HIDDEN's
//     values, and every read at SEEN's, including its issue blocked by HIDDEN and its child of
//     HIDDEN's issue: no field of an answer holds anything of HIDDEN (hiddenMarkers) beyond the
//     values the request sent, the fields sightKnownLeaks names, the reference that SEEN's document
//     cites (sightCitingFields) and the reader's own marks (withoutOwnMarkedAgents). Where a sightPath row
//     refuses it, its answer is its answer at the values of rows nobody holds (sightMissing), byte for
//     byte once each value is a placeholder (sightNormalized), and where another class refuses it the
//     answer is 403 RESTRICTED_MEMBER;
//   - sightOutsider, a full member who does not see HIDDEN, is held the same way on every row but
//     a sightUntilPrivate one. There the gate admits every full member, since no statement holds
//     those rows to a viewer yet, so the walk holds such a row to admitting it and counts it
//     (unheld): its answer may name HIDDEN, as main's answer to every caller does, until row
//     policies hold those rows to what their caller sees. The restricted member is refused there,
//     and that refusal is checked;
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
//     member's answer there for a leak, so reading HIDDEN would prove nothing of it. Each marker of
//     walkReads has to be in one of these answers, since a stored row that no route reads proves
//     nothing either.
//
// The rows walked and the test hooks left out are held to the rows the server mounts.
func TestTheMountedServerHoldsAHiddenViewerOnEveryRow(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	var seenChild, reportIssue string
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) {
		seedHiddenReads(t, tour, f)
		seenChild = createdIssue(t, "file SEEN's child of HIDDEN's issue", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightSeen, "title": "Cross-project child", "parent": f.hidden.issue, "force": true})).Key
		requireTaken(t, "give HIDDEN's issue the priority that its child inherits",
			f.rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+f.hidden.issue, map[string]any{"priority": 1}), http.StatusOK)
		seedLaunchPad(t, f.rig.database, sightSeen, 904)
		requireTaken(t, "show the child in SEEN's architecture",
			patchComponents(t, f.rig.handler, seenChild, map[string]any{"mode": "explicit", "ids": []string{"pad"}}), http.StatusOK)
		reportIssue = createdIssue(t, "file HIDDEN's issue for the report walk", f.rig.asPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": sightHidden, "title": "Private report for the sight walk", "force": true})).Key
	})
	const privateReportText = "private-report-body-for-the-sight-walk"
	privateReport := seedStepReportRead(t, f.rig, reportIssue, sightControl, `{"summary":"`+privateReportText+`"}`)
	reportPaths := privateReport.paths()
	for name := range reportPaths {
		f.walkValues[name+" {key}"] = privateReport.Issue
		f.walkValues[name+" {run}"] = privateReport.Run
	}
	f.walkValues[receiptReportReadRow+" {receipt}"] = privateReport.ID
	otherWorker := newReportReadWorker(t, f.rig, sightSeen, sightOutsider)
	reportMarkers := []string{sightHidden, privateReport.ID, privateReport.Run, privateReport.HandoffID, privateReport.Session, privateReport.Summary, privateReportText}
	nameHiddenNearCopy(t, f)
	f.empty = seedEmptyProject(t, f.rig)
	f.emptyValues = relationshipDeliveryEmptyValues(f)
	relationshipSightGraphValues(t, f, f.empty, f.emptyValues)
	relationshipRequireAbsentDocument(t, f)
	relationshipExternalSetup(t, tour)
	for _, of := range []projectFixture{f.hidden, f.seen, f.empty} {
		seedExec(t, f.rig.database, "link the sight walk's external issue reference",
			`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`,
			of.issue, "https://github.com/example/sight-"+strings.ToLower(of.key)+"/issues/1")
	}
	for _, ref := range []string{f.hidden.issue, "example/sight-hidden#1"} {
		path := "/api/v1/issues/resolve?ref=" + url.QueryEscape(ref)
		allowed := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, sightControl)
		if allowed.Code != http.StatusOK {
			t.Fatalf("resolve %q as %s: %d %s", ref, sightControl, allowed.Code, allowed.Body.String())
		}
		if answer := decodeBody[issueRefResolved](t, allowed); answer.Key != f.hidden.issue {
			t.Errorf("resolve %q as %s: key %q, want %q", ref, sightControl, answer.Key, f.hidden.issue)
		}
		for _, login := range []string{sightRestricted, sightOutsider} {
			hidden := dispatchRequest(t, f.rig.handler, http.MethodGet, path, nil, login)
			missingRef := "example/sight-missing#1"
			missingPath := "/api/v1/issues/resolve?ref=" + url.QueryEscape(missingRef)
			missing := dispatchRequest(t, f.rig.handler, http.MethodGet, missingPath, nil, login)
			if hidden.Code != http.StatusNotFound || hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() ||
				!sightSameHeaders(hidden.Header(), sightCall{sent: []string{url.QueryEscape(ref)}}, missing.Header(), sightCall{sent: []string{url.QueryEscape(missingRef)}}) {
				t.Errorf("resolve %q as %s: hidden %d %s %v, missing %d %s %v; want one missing-reference answer",
					ref, login, hidden.Code, hidden.Body.String(), hidden.Header(), missing.Code, missing.Body.String(), missing.Header())
			}
		}
	}
	if searched := dispatchRequest(t, f.rig.handler, http.MethodGet, "/api/v2/search-results?q=Hidden+work", nil, sightControl); searched.Code != http.StatusOK {
		t.Fatalf("search HIDDEN's work as %s: %d %s", sightControl, searched.Code, searched.Body.String())
	}
	awaitBackgroundWrites(t, f.rig.served)
	markers := f.hiddenMarkers()
	mounted := len(f.rig.served.routeIndex) + len(f.rig.served.routeIndexV2)
	walked, hooks, blind := 0, 0, 0
	unheld, found := map[string]bool{}, map[string]bool{}
	checkLeaks := func(route apiRoute, call sightCall, login string, response *httptest.ResponseRecorder) {
		name := route.Method + " " + route.Pattern
		scanned, scanCall, err := relationshipOwnMarkScan(route, call, response.Code, response.Body.Bytes(), f.hiddenSession)
		if err != nil {
			t.Errorf("%s (%s) at %s as %s: own-mark scan: %v: %d %.600s", name, route.Sight, call.target, login, err, response.Code, response.Body.String())
			return
		}
		if call.target == route.Pattern+"?"+f.walkValues[relationshipRouteName(route)+" ?"] {
			if missingCall, echoes := relationshipReferenceEchoMissing(route, call); echoes {
				if scanned, err = relationshipReferenceEchoScan(route, call, missingCall, response, f.serve(route, missingCall, login)); err != nil {
					t.Errorf("%s (%s) at %s as %s: %v", name, route.Sight, call.target, login, err)
					return
				}
			}
		}
		holds := func(field, text string) bool {
			if field != "" && field == sightCitingFields[name] {
				text = f.withoutCitation(text)
			}
			return len(heldMarkers(markers, scanCall, text)) > 0
		}
		for _, leak := range sightLeaks(withoutEchoedProjects(route, scanCall, withoutOwnMarkedAgents(route, login, scanned)), holds) {
			if !slices.Contains(sightKnownLeaks[name], leak.field) {
				t.Errorf("%s (%s) at %s as %s: field %q names HIDDEN, and sightKnownLeaks does not list it: %d, in %.4000s", name,
					route.Sight, call.target, login, leak.field, response.Code, leak.entry)
			}
		}
	}
	waiting := f.seen
	waiting.issue = f.seenWaiting
	child := f.seen
	child.issue = seenChild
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
		seen := requireKnownGlobalSightPositive(t, route)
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
			var response *httptest.ResponseRecorder
			if relationshipExternalRoute(route) || strings.HasSuffix(route.Pattern, "/ci-verification") {
				var proof *relationshipExternalProof
				response, _, proof = relationshipExternalRead(t, tour, route, call, sightControl)
				seen = seen || proof != nil
			} else {
				response = f.serve(route, call, sightControl)
			}
			seen = relationshipSightGraphPositive(t, f, route, call, response.Code, response.Body.Bytes()) || seen
			held := heldMarkers(markers, call, response.Body.String())
			for _, marker := range held {
				found[marker] = true
			}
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
	for _, marker := range f.walkReads {
		if !found[marker] {
			t.Errorf("no answer to %s holds %s, so the walk could not have seen it leak", sightControl, marker)
		}
	}
	if len(reportPaths) != 0 {
		t.Errorf("the sight walk missed report routes %v", reportPaths)
	}
	if walked == 0 || walked+hooks != mounted {
		t.Fatalf("walked %d rows and left out %d test hooks, want every one of the %d the server mounts", walked, hooks, mounted)
	}
	t.Logf("walked %d rows, left out %d test hooks; %d blind; %d held by no statement yet, whose answer to a full member may name HIDDEN",
		walked, hooks, blind, len(unheld))
}
