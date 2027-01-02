//go:build testhooks

package delivery_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

var mergeWindowDecisionEventFields = map[string]string{
	"number": "number", "head": "string", "kind": "string", "source": "string", "source_id": "string",
	"event_at": "string", "decided_at": "string", "verdict": "string", "changed": "bool",
	"mergeable": "string", "holders": "array",
}

type mergeWindowDecisionEventRead struct {
	Number    int        `json:"number"`
	Head      string     `json:"head"`
	Kind      string     `json:"kind"`
	Source    string     `json:"source"`
	SourceID  string     `json:"source_id"`
	EventAt   time.Time  `json:"event_at"`
	DecidedAt *time.Time `json:"decided_at"`
	Verdict   string     `json:"verdict"`
	Changed   bool       `json:"changed"`
	Mergeable string     `json:"mergeable"`
	Holders   []struct {
		Number int    `json:"number"`
		Head   string `json:"head"`
	} `json:"holders"`
}

func jsonKindOf(raw json.RawMessage) string {
	switch trimmed := bytes.TrimSpace(raw); {
	case len(trimmed) == 0:
		return ""
	case trimmed[0] == '"':
		return "string"
	case trimmed[0] == '[':
		return "array"
	case trimmed[0] == '{':
		return "object"
	case bytes.Equal(trimmed, []byte("null")):
		return "null"
	case bytes.Equal(trimmed, []byte("true")), bytes.Equal(trimmed, []byte("false")):
		return "bool"
	default:
		return "number"
	}
}

const mergeWindowEventsOfADay = `insert into merge_window_events
	(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable) values
	('acme/widgets', 7, 'h7b', 'approved', 'github', '901', '2026-12-07T15:00:00Z', '2026-12-07T15:00:02Z', 'free', false, 'null', 'MERGEABLE'),
	('acme/widgets', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05.25Z', 'held', true,
		'[{"number": 3, "head": "h3"}, {"number": 5, "head": "h5"}]', 'MERGEABLE'),
	('acme/widgets', 9, 'h9', 'rank', 'dispatch', '42', '2026-12-07T15:00:00Z', null, default, default, default, default),
	('acme/widgets', 0, 'm1', 'main_push', 'github', 'm1', '2026-12-07T00:00:00Z', '2026-12-07T00:00:01Z', '', false, '[]', ''),
	('acme/widgets', 7, 'h6', 'push', 'github', 'h6', '2026-12-06T23:59:59.999Z', '2026-12-07T00:00:01Z', 'free', false, '[]', 'MERGEABLE'),
	('acme/widgets', 7, 'h8', 'push', 'github', 'h8', '2026-12-08T00:00:00Z', null, '', false, '[]', ''),
	('acme/other', 7, 'o7', 'push', 'github', 'o7', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 'free', true, '[]', 'MERGEABLE')`

func TestMergeWindowDecisionsRouteAnswersTheRepositorysEventsOfTheDayOldestFirst(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "merge window events", mergeWindowEventsOfADay)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("decisions = %d %s", response.Code, response.Body.String())
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &members); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	if keys := slices.Sorted(maps.Keys(members)); !slices.Equal(keys, []string{"events", "repository_reads"}) {
		t.Fatalf("the answer's members are %v, want events and repository_reads: %s", keys, response.Body.String())
	}
	var raw []map[string]json.RawMessage
	if err := json.Unmarshal(members["events"], &raw); err != nil {
		t.Fatalf("decode the events of %s: %v", response.Body.String(), err)
	}
	if len(raw) != 4 {
		t.Fatalf("%d events, want the four of acme/widgets on 2026-12-07: %s", len(raw), response.Body.String())
	}
	for index, event := range raw {
		want := maps.Clone(mergeWindowDecisionEventFields)
		if index == 3 {
			want["decided_at"] = "null"
		}
		got := map[string]string{}
		for name, value := range event {
			got[name] = jsonKindOf(value)
		}
		if !maps.Equal(got, want) {
			t.Errorf("event %d has the members %v, want exactly %v", index, got, want)
		}
	}

	var body struct {
		Events          []mergeWindowDecisionEventRead `json:"events"`
		RepositoryReads json.RawMessage                `json:"repository_reads"`
	}
	decoder := json.NewDecoder(bytes.NewReader(response.Body.Bytes()))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	at := func(clock string) time.Time {
		parsed, err := time.Parse(time.RFC3339Nano, clock)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	type holder struct {
		number int
		head   string
	}
	for index, want := range []struct {
		number                       int
		head, kind, source, sourceID string
		eventAt                      time.Time
		decidedAt                    *time.Time
		verdict                      string
		changed                      bool
		mergeable                    string
		holders                      []holder
	}{
		{0, "m1", "main_push", "github", "m1", at("2026-12-07T00:00:00Z"), new(at("2026-12-07T00:00:01Z")), "", false, "", nil},
		{7, "h7", "push", "github", "h7", at("2026-12-07T10:00:00Z"), new(at("2026-12-07T10:00:05.25Z")), "held", true, "MERGEABLE",
			[]holder{{3, "h3"}, {5, "h5"}}},
		{7, "h7b", "approved", "github", "901", at("2026-12-07T15:00:00Z"), new(at("2026-12-07T15:00:02Z")), "free", false, "MERGEABLE", nil},
		{9, "h9", "rank", "dispatch", "42", at("2026-12-07T15:00:00Z"), nil, "", false, "", nil},
	} {
		got := body.Events[index]
		var holders []holder
		for _, h := range got.Holders {
			holders = append(holders, holder{h.Number, h.Head})
		}
		decidedAgrees := (got.DecidedAt == nil) == (want.decidedAt == nil) && (got.DecidedAt == nil || got.DecidedAt.Equal(*want.decidedAt))
		if got.Number != want.number || got.Head != want.head || got.Kind != want.kind || got.Source != want.source ||
			got.SourceID != want.sourceID || !got.EventAt.Equal(want.eventAt) || !decidedAgrees || got.Verdict != want.verdict ||
			got.Changed != want.changed || got.Mergeable != want.mergeable || !slices.Equal(holders, want.holders) {
			t.Errorf("event %d = %+v, want %+v", index, got, want)
		}
	}
	for _, index := range []int{2, 3} {
		if holders := string(raw[index]["holders"]); holders != "[]" {
			t.Errorf("event %d answers holders %s, want []", index, holders)
		}
	}

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-09", nil, "alice")
	const noEventNoRead = `{"events":[],"repository_reads":{"read_at":null,"complete_read_at":null,"github_readiness_complete_at":null}}`
	if empty.Code != http.StatusOK || string(bytes.TrimSpace(empty.Body.Bytes())) != noEventNoRead {
		t.Fatalf("a day with no events of a repository the window never read = %d %s, want 200 %s", empty.Code, empty.Body.String(), noEventNoRead)
	}
}

// TestMergeWindowDecisionsPageTheEventsOfTheWholeDay reads a day page by page. Two of its events share an
// instant and two are a microsecond apart, and the events were recorded in another order than they happened.
// The pages hold what the whole answer of the day does, and each gives the repository's reads.
func TestMergeWindowDecisionsPageTheEventsOfTheWholeDay(t *testing.T) {
	t.Parallel()
	handler, db, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Register: apptest.RegisterModules})
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "merge window events", mergeWindowEventsOfADay)
	apitest.SeedExec(t, db, "an event a microsecond before another", `insert into merge_window_events (repo, number, head, kind, source, source_id, event_at)
		values ('acme/widgets', 8, 'h8', 'push', 'github', 'h8', '2026-12-07T09:59:59.999999Z')`)
	apitest.SeedExec(t, db, "the window's reads of the repository", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at, complete_read_at) values
		('acme/widgets', 'main', 'm1', '{}', '2026-12-07T10:00:03Z', '2026-12-07T10:00:02Z')`)
	alice := outsiderPerson(t, "alice")
	list := recordList{address: "/api/internal/merge-window/decisions", whole: "/api/v2/merge-window/decisions", member: "events"}
	const query, total = "?repo=ACME/Widgets&day=2026-12-07", 5
	answer := outsiderAnswer(t, handler, alice(list.whole+query))
	whole := list.wholeRecords(t, answer)
	if len(whole) != total {
		t.Fatalf("%s holds %d events, want %d", list.whole, len(whole), total)
	}
	for _, limit := range []int{1, 2, 3, total, total + 1} {
		requireSameRecords(t, fmt.Sprintf("limit=%d", limit), pagedRecords(t, handler, limit, list.address+query, alice), whole)
	}

	type reads struct {
		RepositoryReads json.RawMessage `json:"repository_reads"`
	}
	var want reads
	if err := json.Unmarshal([]byte(answer), &want); err != nil || !strings.Contains(string(want.RepositoryReads), "2026-12-07T10:00:03Z") {
		t.Fatalf("the repository's reads of %s: %v", answer, err)
	}
	first := readRecordPage(t, handler, alice(list.address+query+"&limit=4"))
	for _, page := range []string{list.address + query + "&limit=4", *first.Next, list.address + query + "&limit=0"} {
		var got reads
		if err := json.Unmarshal([]byte(outsiderAnswer(t, handler, alice(page))), &got); err != nil || !bytes.Equal(got.RepositoryReads, want.RepositoryReads) {
			t.Errorf("%s gives the repository's reads %s (%v), want %s", page, got.RepositoryReads, err, want.RepositoryReads)
		}
	}
	if count := readRecordPage(t, handler, alice(list.address+query+"&limit=0")); len(count.Items) != 0 || count.Total != total || count.Next != nil {
		t.Errorf("limit=0 answers %+v, want the total %d alone", count, total)
	}

	_, token, _ := strings.Cut(*first.Next, "page_token=")
	for _, refused := range []struct {
		query, login, code string
		status             int
	}{
		{query, "", "NO_IDENTITY", http.StatusUnauthorized},
		{"?repo=acme&day=2026-12-07", "alice", "INVALID_REPOSITORY", http.StatusBadRequest},
		{"?repo=acme/widgets&day=yesterday", "alice", "INVALID_QUERY", http.StatusBadRequest},
		{"?day=2026-12-07", "alice", "INVALID_INPUT", http.StatusBadRequest},
		{query + "&limit=201", "alice", "INVALID_INPUT", http.StatusBadRequest},
		{query + "&nope=1", "alice", "QUERY_KEY_UNKNOWN", http.StatusBadRequest},
		{query + "&page_token=none", "alice", "PAGE_TOKEN_INVALID", http.StatusBadRequest},
		{"?repo=acme/other&day=2026-12-07&page_token=" + token, "alice", "PAGE_TOKEN_FILTERS", http.StatusBadRequest},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, list.address+refused.query, nil, refused.login), refused.status, refused.code)
	}
}

func TestMergeWindowDecisionsNameTheTimesOfTheRepositorysReads(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "two repositories the window reads", `insert into merge_window_repositories
		(repo, default_branch, base_sha, required_checks, read_at, complete_read_at, github_readiness_complete_at) values
		('acme/widgets', 'main', 'm1', '{}', '2026-12-07T10:00:03Z', '2026-12-07T10:00:02Z', '2026-12-07T10:00:01Z'),
		('acme/other', 'main', 'o1', '{}', '2026-12-07T11:00:03Z', '2026-12-07T11:00:02Z', null)`)
	for repo, want := range map[string]string{
		"ACME/Widgets": `{"read_at":"2026-12-07T10:00:03Z","complete_read_at":"2026-12-07T10:00:02Z","github_readiness_complete_at":"2026-12-07T10:00:01Z"}`,
		"acme/other":   `{"read_at":"2026-12-07T11:00:03Z","complete_read_at":"2026-12-07T11:00:02Z","github_readiness_complete_at":null}`,
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo="+repo+"&day=2026-12-01", nil, "alice")
		want = `{"events":[],"repository_reads":` + want + `}`
		if got := strings.TrimSpace(response.Body.String()); response.Code != http.StatusOK || got != want {
			t.Errorf("the decisions of %s = %d %s, want 200 %s", repo, response.Code, got, want)
		}
	}
}

func TestMergeWindowDecisionsExportThePeerReadDeadline(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "peer read and ordinary unread rows", `
		insert into merge_window_events
			(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, peer_read_until)
		values
			('acme/widgets', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:02Z', 'unread', true, '2026-12-07T10:15:02Z'),
			('acme/widgets', 8, 'h8', 'push', 'github', 'h8', '2026-12-07T11:00:00Z', '2026-12-07T11:00:02Z', 'unread', true, null)`)
	resp := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07", nil, "alice")
	var body struct {
		Events []map[string]json.RawMessage `json:"events"`
	}
	if resp.Code != http.StatusOK || json.Unmarshal(resp.Body.Bytes(), &body) != nil || len(body.Events) != 2 {
		t.Fatalf("expected two repository events: status %d, body %s", resp.Code, resp.Body.String())
	}
	var until time.Time
	deadline := body.Events[0]["peer_read_until"]
	want, _ := time.Parse(time.RFC3339, "2026-12-07T10:15:02Z")
	if err := json.Unmarshal(deadline, &until); err != nil || !until.Equal(want) || string(body.Events[0]["verdict"]) != `"unread"` {
		t.Fatalf("the peer read did not retain the raw judgement and exact deadline: %s", resp.Body.String())
	}
	if _, ok := body.Events[1]["peer_read_until"]; ok {
		t.Fatalf("an ordinary unread decision got peer read grace: %s", resp.Body.String())
	}
}

func TestMergeWindowDecisionsRouteRefusesAsTheMergeBotDayReads(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=bad"} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
	}
	for _, tc := range []struct{ query, code string }{
		{"day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets/extra&day=2026-12-07", "INVALID_REPOSITORY"},
		{"repo=acme/widgets", "INVALID_QUERY"},
		{"repo=acme/widgets&day=bad", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-32", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07T00:00:00Z", "INVALID_QUERY"},
		{"repo=acme/widgets&day=2026-12-07&number=7", "QUERY_KEY_UNKNOWN"},
	} {
		apitest.RequireRefused(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}
