//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type v2ReadAtACut struct {
	name, v1, v2 string
	// rows is the member of the /api/v1 answer that holds its rows, "" where the answer is the array itself.
	rows string
	// same names each member that both answers give, by its /api/v1 name.
	same map[string]string
	// limits are the page sizes the /api/v2 list is paged by.
	limits []int
	// uncounted is true of a list whose total is null.
	uncounted bool
}

func (read v2ReadAtACut) with(pair string) v2ReadAtACut {
	read.v1, read.v2 = withRawPair(read.v1, pair), withRawPair(read.v2, pair)
	return read
}

func v2ReadsAtACut(issue, session string) []v2ReadAtACut {
	answers := map[string]string{"total": "total", "session_id": "session_id", "since": "from"}
	hits := map[string]string{"total": "total", "reachable": "reachable", "query": "query", "degraded": "degraded"}
	words := "q=" + apitest.AsOfSearchWord + "&keywords_only=true"
	reads := []v2ReadAtACut{
		{name: "answers", v1: "/api/v1/agents/" + session + "/answers", v2: "/api/v2/agents/" + session + "/answers",
			rows: "items", same: answers, limits: []int{1, 2}},
		{name: "answers cut at max_chars", v1: "/api/v1/agents/" + session + "/answers?max_chars=60", v2: "/api/v2/agents/" + session + "/answers?max_chars=60",
			rows: "items", same: answers},
		{name: "checks", v1: "/api/v1/issues/" + issue + "/results", v2: "/api/v2/issues/" + issue + "/checks",
			rows: "checks", same: map[string]string{"issue": "issue", "verification_artifact_id": "verification_artifact_id"}, limits: []int{1}},
		{name: "events", v1: "/api/v1/events/log", v2: "/api/v2/events", limits: []int{7}, uncounted: true},
	}
	for _, old := range []string{"/api/v1/search/results", "/api/v1/search"} {
		for name, narrowing := range map[string]string{
			"whole": "", "of one kind": "&kind=comment", "of one project": "&project=" + apitest.AsOfProject, "of an author": "&author=alice", "of a status": "&status=triage",
		} {
			reads = append(reads, v2ReadAtACut{name: old + " " + name, v1: old + "?" + words + narrowing, v2: "/api/v2/search-results?" + words + narrowing,
				rows: "results", same: hits, limits: []int{1, 2}})
		}
		reads = append(reads, v2ReadAtACut{name: old + " with meaning", v1: old + "?q=" + apitest.AsOfSearchWord, v2: "/api/v2/search-results?q=" + apitest.AsOfSearchWord,
			rows: "results", same: hits, limits: []int{1}})
	}
	return reads
}

type v2AnswerAtACut struct {
	root   map[string]any
	rows   []any
	absent []string
}

func readAtACut(t *testing.T, rig *testserver.AsOfRig, caller apitest.AsOfReader, target, rows string, cut asof.Cut) v2AnswerAtACut {
	t.Helper()
	answer := rig.Read(t, caller, target, false)
	if answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("%s: GET %s answered %d with %s %q, want 200 as of the cut %s: %s", caller.Name, target, answer.Status,
			contracts.DispatchAsOfHeader, answer.Header.Get(contracts.DispatchAsOfHeader), cut, apitest.AbbreviateAnswer(answer.Body))
	}
	body, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil {
		t.Fatalf("%s: GET %s: %v: %s", caller.Name, target, err, apitest.AbbreviateAnswer(answer.Body))
	}
	read := v2AnswerAtACut{absent: apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))}
	if rows == "" {
		read.rows, _ = body.([]any)
		return read
	}
	read.root, _ = body.(map[string]any)
	read.rows, _ = read.root[rows].([]any)
	return read
}

func v2Pointers(v1 []string, rows string) []string {
	var named []string
	for _, pointer := range v1 {
		if rows == "" {
			pointer = "/items" + pointer
		} else if rest, under := strings.CutPrefix(pointer, "/"+rows); under {
			pointer = "/items" + rest
		}
		named = append(named, pointer)
	}
	return named
}

func requireTheSameReadAtACut(t *testing.T, rig *testserver.AsOfRig, caller apitest.AsOfReader, read v2ReadAtACut, cut asof.Cut) v2AnswerAtACut {
	t.Helper()
	old := readAtACut(t, rig, caller, read.v1, read.rows, cut)
	whole := readAtACut(t, rig, caller, read.v2, "items", cut)
	if len(whole.rows) != len(old.rows) || !reflect.DeepEqual(whole.rows, old.rows) {
		difference, _ := apitest.FirstDifference("", any(old.rows), any(whole.rows))
		t.Errorf("%s: GET %s answers %d rows, want the %d of GET %s: %s", caller.Name, read.v2, len(whole.rows), len(old.rows), read.v1, difference)
	}
	if want := v2Pointers(old.absent, read.rows); !slices.Equal(whole.absent, want) {
		t.Errorf("%s: GET %s leaves out %v, want what GET %s leaves out, %v", caller.Name, read.v2, whole.absent, read.v1, want)
	}
	for member, renamed := range read.same {
		if !reflect.DeepEqual(whole.root[renamed], old.root[member]) {
			t.Errorf("%s: GET %s answers %s %v, want the %s of GET %s, %v", caller.Name, read.v2, renamed, whole.root[renamed], member, read.v1, old.root[member])
		}
	}
	for _, limit := range read.limits {
		var paged []any
		for offset := 0; ; offset += limit {
			target := withRawPair(read.v2, "limit="+strconv.Itoa(limit)+"&offset="+strconv.Itoa(offset))
			page := readAtACut(t, rig, caller, target, "items", cut)
			want := any(json.Number(strconv.Itoa(len(old.rows))))
			if read.uncounted {
				want = nil
			}
			if page.root["total"] != want {
				t.Errorf("%s: GET %s answers total %v, want %v", caller.Name, target, page.root["total"], want)
			}
			for _, pointer := range page.absent {
				if !slices.Contains(whole.absent, pointer) {
					t.Errorf("%s: GET %s leaves out %s, which the whole read gives", caller.Name, target, pointer)
				}
			}
			if len(page.rows) == 0 {
				break
			}
			paged = append(paged, page.rows...)
		}
		if len(paged) != len(old.rows) || !reflect.DeepEqual(paged, old.rows) {
			difference, _ := apitest.FirstDifference("", any(old.rows), any(paged))
			t.Errorf("%s: the pages of %d of GET %s hold %d rows, want the %d of GET %s: %s", caller.Name, limit, read.v2, len(paged), len(old.rows), read.v1, difference)
		}
	}
	return whole
}

func TestEachV2ReadAtACutAnswersWhatItsV1ReadAnswers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	for _, body := range []string{"The second message to the session.", "The third message to the session, before the cut."} {
		sent := apitest.DecodeBody[model.Message](t, apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+world.Parent+"/messages",
			map[string]any{"body": body, "target": "session:" + apitest.AsOfListenerSession, "delivery": "btw"}, "alice"))
		testserver.SettledMessageDelivery(t, rig.Database, sent.ID, 1)
	}
	for _, result := range []map[string]any{
		apitest.ResultBody("k1", "fail", apitest.HeadCommit, map[string]any{"failed": 1, "observed": "One case failed before the cut."}),
		apitest.ResultBody("k2", "pass", apitest.HeadCommit, nil),
	} {
		if recorded := testserver.RecordResult(t, rig.Handler, world.Parent, result); recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
	}
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time().Add(time.Second))
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	reads := v2ReadsAtACut(world.Parent, apitest.AsOfListenerSession)
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			sent := read.with("as_of=" + url.QueryEscape(cut.String()))
			held := 0
			for _, caller := range rig.Callers(t) {
				held = max(held, len(requireTheSameReadAtACut(t, rig, caller, sent, cut).rows))
			}
			requireTheSameReadAtACut(t, rig, rig.CutCaller(t, cut), read, cut)
			if held < 2 {
				t.Errorf("GET %s holds %d rows at the cut, want two or more: no page boundary stands inside it", read.v2, held)
			}
		})
	}

	caller := rig.Callers(t)[1]
	refusals := map[string]string{"NOT_FOUND": "ISSUE_NOT_FOUND"}
	for _, named := range []struct {
		name, asOf string
		refused    bool
	}{
		{"a time in the future", cut.Time().Add(24 * time.Hour).Format(time.RFC3339), true},
		{"no time", apitest.MalformedAsOf, true},
		{"a time with no offset", "2026-12-31T00:00:00", true},
		{"a time before the history began", "2001-01-01T00:00:00Z", false},
		{"an empty time", "", false},
	} {
		t.Run(named.name, func(t *testing.T) {
			for _, read := range reads {
				sent := read.with("as_of=" + url.QueryEscape(named.asOf))
				old, answer := rig.Read(t, caller, sent.v1, false), rig.Read(t, caller, sent.v2, false)
				var was, is apitest.RefusalAnswer
				_ = json.Unmarshal(old.Body, &was)
				_ = json.Unmarshal(answer.Body, &is)
				want := was.Code
				if renamed, changed := refusals[want]; changed {
					want = renamed
				}
				if answer.Status != old.Status || is.Code != want {
					t.Errorf("GET %s answers %d %s, want the %d %s of GET %s", sent.v2, answer.Status, apitest.AbbreviateAnswer(answer.Body),
						old.Status, apitest.AbbreviateAnswer(old.Body), sent.v1)
				}
				if named.refused && was.Code != contracts.DispatchInvalidAsOf {
					t.Errorf("GET %s answers %d %s, want 400 %s", sent.v1, old.Status, apitest.AbbreviateAnswer(old.Body), contracts.DispatchInvalidAsOf)
				}
			}
		})
	}
}

func TestAV2ReadAtACutRefusesTheFormsItDoesNotAnswerThen(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASVF", "name": "Forms at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVF", "title": "Forms at a cut"}).Key
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.FillTextVersionsPast(t, database, cut)
	for _, row := range []struct{ target, form string }{
		{"/api/v2/issues/" + issue + "/checks?at=" + apitest.HeadCommit, "at"},
		{"/api/v2/issues/ASVF-999/checks?at=" + apitest.HeadCommit, "at"},
		{"/api/v2/issues/" + issue + "/checks?at=main", "at"},
		{"/api/v2/search-results?q=forms&to=2026-12-31T00:00:00Z", "to"},
		{"/api/v2/search-results?q=forms&project=ASVF&project=OTHER", "second project"},
	} {
		past := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, row.target, cut))
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(past.Body, &refusal)
		if past.Status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, row.form) {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 %s naming %s", row.target, past.Status, past.Body, contracts.DispatchAsOfNotServed, row.form)
		}
	}
	for _, target := range []string{
		"/api/v2/search-results?q=forms&project=ASVF&project=ASVF", "/api/v2/search-results?q=forms&from=2026-01-01T00:00:00Z",
	} {
		past := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		if past.Status != http.StatusOK || past.Header.Get(contracts.DispatchAsOfHeader) != cut.String() || !strings.Contains(string(past.Body), issue) {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want 200 as of the cut with %s", target, past.Status, past.Body, issue)
		}
	}
}

func TestTheV2AnswersWindowCountsFromTheServersClock(t *testing.T) {
	t.Parallel()
	ahead := 100 * time.Hour
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		Clock: clocktest.WithNow(clock.Real(), func() time.Time { return time.Now().Add(ahead) }),
	})
	read := apitest.DocumentRead(t, handler, "/api/v2/agents/"+apitest.AsOfListenerSession+"/answers")
	var answer struct {
		From time.Time `json:"from"`
	}
	if err := json.Unmarshal(read.Body, &answer); err != nil || read.Status != http.StatusOK {
		t.Fatalf("the answers: status=%d body=%s (%v)", read.Status, read.Body, err)
	}
	if want := time.Now().Add(ahead - conversations.SessionAnswersWindowForTest); answer.From.Sub(want).Abs() > time.Hour {
		t.Errorf("from is %s, want 72 hours before the server's clock, about %s", answer.From, want)
	}
}

func TestAV2EventLogPageStopsAtTheCut(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASVL", "name": "The log at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVL", "title": "A log read at a cut"}).Key
	comment := func(body string) {
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": body}, "alice")
	}
	comment("Written before the cut.")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	for index := range 3 {
		comment(fmt.Sprintf("Written after the cut, %d.", index))
	}
	testserver.SettleServed(t, served)
	var newest, highest int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id) filter (where created_at <= $1), max(id) from events`, cut.Time()).Scan(&newest, &highest); err != nil || newest == highest {
		t.Fatalf("the log's newest event at the cut is %d and now %d (%v), want a later one now", newest, highest, err)
	}
	ids := func(query string) []int64 {
		t.Helper()
		read := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, "/api/v2/events?"+query, cut))
		var page struct {
			Items []model.Event `json:"items"`
		}
		if err := json.Unmarshal(read.Body, &page); err != nil || read.Status != http.StatusOK || page.Items == nil {
			t.Fatalf("GET /api/v2/events?%s as of the cut: status=%d body=%s (%v)", query, read.Status, read.Body, err)
		}
		held := []int64{}
		for _, event := range page.Items {
			held = append(held, event.ID)
		}
		return held
	}
	for query, want := range map[string][]int64{
		"sort=-id&limit=1":                                   {newest},
		fmt.Sprintf("before=%d&limit=1", highest+1):          {newest},
		fmt.Sprintf("after=%d", newest-1):                    {newest},
		fmt.Sprintf("after=%d", newest):                      {},
		fmt.Sprintf("after=%d", newest+1):                    {},
		fmt.Sprintf("after=%d&before=%d", newest, highest+1): {},
	} {
		if got := ids(query); !slices.Equal(got, want) {
			t.Errorf("GET /api/v2/events?%s as of the cut holds the events %v, want %v", query, got, want)
		}
	}
	past := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, fmt.Sprintf("/api/v2/events?after=%d", highest+1), cut))
	var refusal apitest.RefusalAnswer
	if _ = json.Unmarshal(past.Body, &refusal); past.Status != http.StatusBadRequest || refusal.Code != "POSITION_INVALID" {
		t.Errorf("an after above the log's highest id, as of the cut: status=%d body=%s, want 400 POSITION_INVALID", past.Status, past.Body)
	}
}
