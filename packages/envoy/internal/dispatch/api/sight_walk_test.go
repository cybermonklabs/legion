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
	case strings.HasSuffix(pattern, "/reference-rows"), strings.HasSuffix(pattern, "/reference-row-count"):
		return []string{referenceRowsQuery("dispatch://"+of.issue, "header").Encode()}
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
