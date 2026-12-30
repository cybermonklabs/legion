//go:build testhooks

package delivery_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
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

func TestMergeWindowDecisionsRouteAnswersTheRepositorysEventsOfTheDayOldestFirst(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	apitest.SeedExec(t, db, "merge window events", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable) values
		('acme/widgets', 7, 'h7b', 'approved', 'github', '901', '2026-12-07T15:00:00Z', '2026-12-07T15:00:02Z', 'free', false, 'null', 'MERGEABLE'),
		('acme/widgets', 7, 'h7', 'push', 'github', 'h7', '2026-12-07T10:00:00Z', '2026-12-07T10:00:05.25Z', 'held', true,
			'[{"number": 3, "head": "h3"}, {"number": 5, "head": "h5"}]', 'MERGEABLE'),
		('acme/widgets', 9, 'h9', 'rank', 'dispatch', '42', '2026-12-07T15:00:00Z', null, default, default, default, default),
		('acme/widgets', 0, 'm1', 'main_push', 'github', 'm1', '2026-12-07T00:00:00Z', '2026-12-07T00:00:01Z', '', false, '[]', ''),
		('acme/widgets', 7, 'h6', 'push', 'github', 'h6', '2026-12-06T23:59:59.999Z', '2026-12-07T00:00:01Z', 'free', false, '[]', 'MERGEABLE'),
		('acme/widgets', 7, 'h8', 'push', 'github', 'h8', '2026-12-08T00:00:00Z', null, '', false, '[]', ''),
		('acme/other', 7, 'o7', 'push', 'github', 'o7', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 'free', true, '[]', 'MERGEABLE')`)

	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=ACME/Widgets&day=2026-12-07", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("decisions = %d %s", response.Code, response.Body.String())
	}
	var raw map[string][]map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode %s: %v", response.Body.String(), err)
	}
	if keys := slices.Sorted(maps.Keys(raw)); !slices.Equal(keys, []string{"events"}) {
		t.Fatalf("the answer's members are %v, want events alone: %s", keys, response.Body.String())
	}
	if len(raw["events"]) != 4 {
		t.Fatalf("%d events, want the four of acme/widgets on 2026-12-07: %s", len(raw["events"]), response.Body.String())
	}
	for index, event := range raw["events"] {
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
		Events []mergeWindowDecisionEventRead `json:"events"`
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
		if holders := string(raw["events"][index]["holders"]); holders != "[]" {
			t.Errorf("event %d answers holders %s, want []", index, holders)
		}
	}

	empty := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-09", nil, "alice")
	if empty.Code != http.StatusOK || !bytes.Equal(bytes.TrimSpace(empty.Body.Bytes()), []byte(`{"events":[]}`)) {
		t.Fatalf("a day with no events = %d %s, want 200 {\"events\":[]}", empty.Code, empty.Body.String())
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

func TestMergeWindowDecisionsLeaveOutWhatTheirReaderMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	if !served.Deps.Store.Pool.IsRequest() {
		t.Fatal("the merge-window HTTP server does not run its routes on a request pool")
	}
	apitest.CreateTestProject(t, handler, "PUB", "PRIV")
	apitest.SeedExec(t, database, "repository visibility", `update projects set default_repo='acme/widgets' where key='PUB';
		update projects set owner='alice', visibility='private', default_repo='acme/hidden' where key='PRIV'`)
	testserver.SeedMember(t, database, deps, "limited-decisions@example.com", "restricted", "PUB")
	for _, pull := range []struct {
		repo, head, issue string
		number            int
	}{
		{"acme/widgets", "hidden-head", "PRIV-7007", 7007},
		{"acme/hidden", "hidden-repo-head", "PRIV-7008", 7008},
		{"acme/widgets", "visible-head", "", 7},
		{"acme/widgets", "held-head", "", 8},
		{"acme/widgets", "visible-holder", "", 3},
	} {
		if pull.issue == "" {
			seedReadPullRequest(t, database, pull.repo, pull.number, pull.head)
		} else {
			seedRelationshipHead(t, database, pull.repo, pull.number, pull.head, pull.issue)
		}
	}
	apitest.SeedExec(t, database, "decided events", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at, decided_at, verdict, changed, holders, mergeable) values
		('acme/widgets', 7, 'visible-head', 'push', 'github', 'visible-head', '2026-12-07T10:00:00Z', '2026-12-07T10:00:01Z', 'held', true,
			'[{"number":7007,"head":"hidden-head"},{"number":3,"head":"visible-holder"}]', 'MERGEABLE'),
		('acme/widgets', 7007, 'hidden-head', 'push', 'github', 'hidden-head', '2026-12-07T11:00:00Z', '2026-12-07T11:00:01Z', 'free', true, '[]', 'MERGEABLE'),
		('acme/widgets', 8, 'held-head', 'push', 'github', 'held-head', '2026-12-07T12:00:00Z', '2026-12-07T12:00:01Z', 'held', true,
			'[{"number":7007,"head":"hidden-head"}]', 'MERGEABLE'),
		('acme/widgets', 3, 'visible-holder', 'push', 'github', 'visible-holder', '2026-12-07T13:00:00Z', '2026-12-07T13:00:01Z', 'free', true, '[]', 'MERGEABLE'),
		('acme/widgets', 0, 'visible-main', 'main_push', 'github', 'visible-main', '2026-12-07T14:00:00Z', '2026-12-07T14:00:01Z', '', false, '[]', ''),
		('acme/hidden', 7008, 'hidden-repo-head', 'push', 'github', 'hidden-repo-head', '2026-12-07T10:00:00Z', '2026-12-07T10:00:01Z', 'free', true, '[]', 'MERGEABLE'),
		('acme/hidden', 0, 'hidden-main', 'main_push', 'github', 'hidden-main', '2026-12-07T14:00:00Z', '2026-12-07T14:00:01Z', '', false, '[]', '')`)
	read := func(login, repo string, status int) []byte {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo="+repo+"&day=2026-12-07", nil, login)
		apitest.RequireTaken(t, "read the decisions of "+repo+" as "+login, response, status)
		return response.Body.Bytes()
	}
	eventsOf := func(body []byte) []api.MergeWindowDecisionEventV2ForTest {
		t.Helper()
		var answer struct {
			Events []api.MergeWindowDecisionEventV2ForTest `json:"events"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		return answer.Events
	}
	type projectedEvent struct {
		number        int
		head, verdict string
		holders       []int
	}
	projected := func(events []api.MergeWindowDecisionEventV2ForTest) []projectedEvent {
		var out []projectedEvent
		for _, event := range events {
			holders := []int{}
			for _, holder := range event.Holders {
				holders = append(holders, holder.Number)
			}
			out = append(out, projectedEvent{event.Number, event.Head, event.Verdict, holders})
		}
		return out
	}
	if got, want := projected(eventsOf(read("alice", "acme/widgets", http.StatusOK))), []projectedEvent{
		{7, "visible-head", "held", []int{7007, 3}},
		{7007, "hidden-head", "free", []int{}},
		{8, "held-head", "held", []int{7007}},
		{3, "visible-holder", "free", []int{}},
		{0, "visible-main", "", []int{}},
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the reader of every project reads %+v, want %+v", got, want)
	}
	partial := read("bob", "acme/widgets", http.StatusOK)
	if got, want := projected(eventsOf(partial)), []projectedEvent{
		{7, "visible-head", "held", []int{3}},
		{8, "held-head", "held", []int{}},
		{3, "visible-holder", "free", []int{}},
		{0, "visible-main", "", []int{}},
	}; !reflect.DeepEqual(got, want) || bytes.Contains(partial, []byte("7007")) || bytes.Contains(partial, []byte("hidden-head")) {
		t.Errorf("a partial reader reads %s, want %+v", partial, want)
	}
	hidden, missing := read("bob", "acme/hidden", http.StatusOK), read("bob", "acme/missing", http.StatusOK)
	if !bytes.Equal(bytes.TrimSpace(hidden), []byte(`{"events":[]}`)) || !bytes.Equal(hidden, missing) {
		t.Errorf("a hidden and a missing repository answer %s and %s, want the same empty list", hidden, missing)
	}
	if body := read("alice", "acme/hidden", http.StatusOK); !bytes.Contains(body, []byte("hidden-main")) || !bytes.Contains(body, []byte("hidden-repo-head")) {
		t.Errorf("the reader of every project lost the hidden repository: %s", body)
	}
	if body := read("limited-decisions@example.com", "acme/widgets", http.StatusForbidden); !bytes.Contains(body, []byte(`"RESTRICTED_MEMBER"`)) {
		t.Errorf("a limited member got a new refusal: %s", body)
	}
}

func TestMergeWindowDecisionsNameNoStagingThatTheirReaderMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, database, "alice", "bob")
	apitest.CreateTestProject(t, handler, "PUB", "PRIV")
	apitest.SeedExec(t, database, "repository visibility", `update projects set default_repo='acme/widgets' where key='PUB';
		update projects set owner='alice', visibility='private' where key='PRIV'`)
	seedRelationshipHead(t, database, "acme/widgets", 7007, "hidden-head", "PRIV-7007")
	seedReadPullRequest(t, database, "acme/widgets", 3, "visible-holder")
	seedReadPullRequest(t, database, "acme/widgets", 8, "held-head")
	started := time.Date(2026, 12, 7, 15, 0, 0, 0, time.UTC)
	visibleMember := mergebot.Member{Number: 8, Head: "held-head"}
	mixedStaging := stagingDayRow(t, database, "acme/widgets", started, []mergebot.Member{{Number: 7007, Head: "hidden-head"}, visibleMember})
	readableStaging := stagingDayRow(t, database, "acme/widgets", started.Add(2*time.Hour), []mergebot.Member{visibleMember})
	for _, staging := range []uuid.UUID{mixedStaging, readableStaging} {
		apitest.SeedExec(t, database, "a staging in flight", `update merge_bot_stagings set ended_at=null where id=$1`, staging)
		apitest.SeedExec(t, database, "the staging's end", `update merge_bot_stagings set ended_at=started_at+interval '1 hour' where id=$1`, staging)
	}
	mixed, readable, absent := mixedStaging.String(), readableStaging.String(), uuid.Must(uuid.NewV7()).String()
	apitest.SeedExec(t, database, "events of a missing staging and another kind with a hidden staging's id", `insert into merge_window_events
		(repo, number, head, kind, source, source_id, event_at) values
		('acme/widgets', 8, 'held-head', 'group_started', 'dispatch', $1::text, $3::timestamptz),
		('acme/widgets', 8, 'held-head', 'group_ended', 'dispatch', $1::text, $3::timestamptz + interval '1 hour'),
		('acme/widgets', 8, 'held-head', 'result', 'dispatch', $2::text, $3::timestamptz + interval '2 hours')`,
		absent, mixed, started.Add(4*time.Hour))
	apitest.SeedExec(t, database, "decisions of the staging events", `update merge_window_events set decided_at=event_at+interval '1 second', verdict='held',
		changed=true, holders='[{"number":3,"head":"visible-holder"}]', mergeable='MERGEABLE' where repo='acme/widgets' and event_at>=$1`, started)
	read := func(login string) ([]byte, []api.MergeWindowDecisionEventV2ForTest) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?repo=acme/widgets&day=2026-12-07", nil, login)
		apitest.RequireTaken(t, "read the staging events as "+login, response, http.StatusOK)
		body := bytes.Clone(response.Body.Bytes())
		var answer struct {
			Events []api.MergeWindowDecisionEventV2ForTest `json:"events"`
		}
		if err := json.Unmarshal(body, &answer); err != nil {
			t.Fatal(err)
		}
		slices.SortStableFunc(answer.Events, func(a, b api.MergeWindowDecisionEventV2ForTest) int {
			return cmp.Or(a.EventAt.Compare(b.EventAt), cmp.Compare(a.Number, b.Number))
		})
		return body, answer.Events
	}
	stored := []struct {
		number            int
		kind              string
		after             time.Duration
		sourceID, partial string
	}{
		{8, "group_started", 0, mixed, ""},
		{7007, "group_started", 0, mixed, ""},
		{8, "group_ended", time.Hour, mixed, ""},
		{7007, "group_ended", time.Hour, mixed, ""},
		{8, "group_started", 2 * time.Hour, readable, readable},
		{8, "group_ended", 3 * time.Hour, readable, readable},
		{8, "group_started", 4 * time.Hour, absent, ""},
		{8, "group_ended", 5 * time.Hour, absent, ""},
		{8, "result", 6 * time.Hour, mixed, mixed},
	}
	allRows, whole := read("alice")
	if len(whole) != len(stored) {
		t.Fatalf("the reader of every project reads %d staging events, want %d: %s", len(whole), len(stored), allRows)
	}
	var wantPartial []api.MergeWindowDecisionEventV2ForTest
	for i, want := range stored {
		event := whole[i]
		if event.Number != want.number || event.Kind != want.kind || event.SourceID != want.sourceID ||
			!event.EventAt.Equal(started.Add(want.after)) || event.DecidedAt == nil || event.Verdict != "held" {
			t.Errorf("staging event %d of the reader of every project = %+v, want %+v", i, event, want)
		}
		if want.number != 7007 {
			event.SourceID = want.partial
			wantPartial = append(wantPartial, event)
		}
	}
	if body, got := read("bob"); !reflect.DeepEqual(got, wantPartial) {
		t.Errorf("a partial reader's staging events = %s, want the readable events of %s with only the ids of hidden and missing stagings empty", body, allRows)
	}
	apitest.SeedExec(t, database, "every project public", `update projects set visibility='public' where key='PRIV'`)
	if public, _ := read("bob"); !bytes.Equal(public, allRows) {
		t.Errorf("with every project public the answer = %s, want the stored ids: %s", public, allRows)
	}
}

func TestMergeWindowDecisionsRouteRefusesAsTheMergeBotDayReads(t *testing.T) {
	t.Parallel()
	handler, db := testserver.NewTestHandlerWithStore(t)
	apitest.SeedPeople(t, db, "alice")
	for _, query := range []string{"repo=acme/widgets&day=2026-12-07", "repo=acme/widgets&day=bad"} {
		apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+query, nil, ""), http.StatusUnauthorized, "NO_IDENTITY")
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
		apitest.AssertRankRouteRefusal(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/merge-window/decisions?"+tc.query, nil, "alice"), http.StatusBadRequest, tc.code)
	}
}
