//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var eventMembersOfV2 = []string{"eligible", "unmet_blockers"}

type pastRead struct {
	name, v1, v2 string
	v1Rows       string
	sameMembers  []string
	pageSize     int
	nullTotal    bool
	events       bool
}

func (read pastRead) with(pair string) pastRead {
	read.v1, read.v2 = withRawPair(read.v1, pair), withRawPair(read.v2, pair)
	return read
}

func pastReads(issue, document string) []pastRead {
	hits := []string{"total", "reachable", "query", "degraded"}
	words := "q=" + apitest.AsOfSearchWord + "&keywords_only=true"
	reads := []pastRead{
		{name: "the event log", v1: "/api/v1/events/log", v2: "/api/v2/events", pageSize: 7, nullTotal: true, events: true},
		{name: "an issue's events", v1: "/api/v1/issues/" + issue + "/events", v2: "/api/v2/issues/" + issue + "/events", pageSize: 7, events: true},
		{name: "a document's events", v1: "/api/v1/artifacts/" + document + "/events", v2: "/api/v2/artifacts/" + document + "/events", pageSize: 1, events: true},
		{name: "a search by meaning", v1: "/api/v1/search/results?q=" + apitest.AsOfSearchWord, v2: "/api/v2/search-results?q=" + apitest.AsOfSearchWord,
			v1Rows: "results", sameMembers: hits, pageSize: 1},
	}
	for name, narrowing := range map[string]string{
		"": "", " of one kind": "&kind=comment", " of one project": "&project=" + apitest.AsOfProject, " of an author": "&author=alice", " of a status": "&status=triage",
	} {
		reads = append(reads, pastRead{name: "a search by words" + name, v1: "/api/v1/search/results?" + words + narrowing,
			v2: "/api/v2/search-results?" + words + narrowing, v1Rows: "results", sameMembers: hits, pageSize: 2})
	}
	return reads
}

type pastAnswer struct {
	root   map[string]any
	rows   []any
	absent []string
}

func answerAt(t *testing.T, rig *testserver.AsOfRig, caller apitest.AsOfReader, target, rows string, cut asof.Cut) pastAnswer {
	t.Helper()
	answer := rig.Read(t, caller, target, false)
	body, err := apitest.DecodeAsOfBody(answer.Body)
	if err != nil || answer.Status != http.StatusOK || answer.Header.Get(contracts.DispatchAsOfHeader) != cut.String() {
		t.Fatalf("%s: GET %s: status=%d %s=%q (%v): %s, want 200 as of %s", caller.Name, target, answer.Status, contracts.DispatchAsOfHeader,
			answer.Header.Get(contracts.DispatchAsOfHeader), err, apitest.AbbreviateAnswer(answer.Body), cut)
	}
	read := pastAnswer{absent: apitest.AbsentPointers(answer.Header.Get(contracts.DispatchAsOfAbsentHeader))}
	if rows == "" {
		read.rows, _ = body.([]any)
		return read
	}
	read.root, _ = body.(map[string]any)
	read.rows, _ = read.root[rows].([]any)
	return read
}

func withoutPayloadMembers(rows []any, members []string) (left []any, held map[string]int) {
	left, held = slices.Clone(rows), map[string]int{}
	for index, row := range rows {
		event, _ := row.(map[string]any)
		payload, object := event["payload"].(map[string]any)
		if !object {
			continue
		}
		event, payload = maps.Clone(event), maps.Clone(payload)
		for _, member := range members {
			if _, given := payload[member]; given {
				delete(payload, member)
				held[member]++
			}
		}
		event["payload"], left[index] = payload, event
	}
	return left, held
}

func pointersUnderItems(v1 []string, rows string) []string {
	var named []string
	for _, pointer := range v1 {
		if rows != "" {
			pointer = strings.TrimPrefix(pointer, "/"+rows)
		}
		named = append(named, "/items"+pointer)
	}
	return named
}

func requireTheV1Answer(t *testing.T, rig *testserver.AsOfRig, caller apitest.AsOfReader, read pastRead, cut asof.Cut) []any {
	t.Helper()
	old := answerAt(t, rig, caller, read.v1, read.v1Rows, cut)
	whole := answerAt(t, rig, caller, read.v2, "items", cut)
	rows := whole.rows
	if read.events {
		rows, _ = withoutPayloadMembers(rows, eventMembersOfV2)
	}
	if len(rows) != len(old.rows) || !reflect.DeepEqual(rows, old.rows) {
		difference, _ := apitest.FirstDifference("", any(old.rows), any(rows))
		t.Errorf("%s: GET %s answers %d rows, want the %d of GET %s: %s", caller.Name, read.v2, len(rows), len(old.rows), read.v1, difference)
	}
	if want := pointersUnderItems(old.absent, read.v1Rows); !slices.Equal(whole.absent, want) {
		t.Errorf("%s: GET %s leaves out %v, want what GET %s leaves out, %v", caller.Name, read.v2, whole.absent, read.v1, want)
	}
	for _, member := range read.sameMembers {
		if !reflect.DeepEqual(whole.root[member], old.root[member]) {
			t.Errorf("%s: GET %s answers %s %v, want the %v of GET %s", caller.Name, read.v2, member, whole.root[member], old.root[member], read.v1)
		}
	}
	var paged []any
	for offset := 0; read.pageSize > 0; offset += read.pageSize {
		target := withRawPair(read.v2, fmt.Sprintf("limit=%d&offset=%d", read.pageSize, offset))
		page := answerAt(t, rig, caller, target, "items", cut)
		want := any(json.Number(strconv.Itoa(len(old.rows))))
		if read.nullTotal {
			want = nil
		}
		if page.root["total"] != want {
			t.Errorf("%s: GET %s answers total %v, want %v", caller.Name, target, page.root["total"], want)
		}
		if len(page.rows) == 0 {
			break
		}
		paged = append(paged, page.rows...)
	}
	if read.pageSize > 0 && !reflect.DeepEqual(paged, whole.rows) {
		difference, _ := apitest.FirstDifference("", any(whole.rows), any(paged))
		t.Errorf("%s: the pages of %d of GET %s hold %d rows, want the %d of the whole read: %s", caller.Name, read.pageSize, read.v2, len(paged), len(whole.rows), difference)
	}
	return whole.rows
}

func TestTheV2LogsAndSearchAtAPastTimeAnswerWhatV1Answers(t *testing.T) {
	t.Parallel()
	rig := testserver.NewAsOfRig(t)
	world := testserver.SeedAsOfWorld(t, rig.Handler, rig.Database)
	world.SeedHiddenComment(t, rig.Handler, rig.Database)
	document := apitest.AsOfUpload(t, rig.Handler, "/api/v1/projects/"+apitest.AsOfProject, "field-notes.md", "# Field notes\n\nThe first line.\n").ID
	note := func(body string) {
		apitest.AsOfWrite(t, rig.Handler, http.MethodPost, "/api/v1/artifacts/"+document+"/comments", map[string]any{"body": body}, "alice")
	}
	note("A note before the cut.")
	rig.Settle(t)
	cut := rig.Cut(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time().Add(time.Second))
	note("A note after the cut.")
	world.WriteAfterTheCut(t, rig.Database, rig.Handler)
	rig.Settle(t)
	apitest.FillTextVersionsPast(t, rig.Database, cut)

	reads := pastReads(world.Parent, document)
	callers, atTheCut := rig.Callers(t), rig.CutCaller(t, cut)
	for _, read := range reads {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()
			sent := read.with("as_of=" + url.QueryEscape(cut.String()))
			held := 0
			for index, caller := range callers {
				if index > 0 {
					sent.pageSize = 0
				}
				held = max(held, len(requireTheV1Answer(t, rig, caller, sent, cut)))
			}
			rows := requireTheV1Answer(t, rig, atTheCut, read, cut)
			if held < 2 {
				t.Errorf("GET %s holds %d rows at the cut, want two or more", read.v2, held)
			}
			if read.nullTotal {
				_, given := withoutPayloadMembers(rows, eventMembersOfV2)
				for _, member := range eventMembersOfV2 {
					if given[member] == 0 {
						t.Errorf("no event of GET %s holds %s, which GET %s leaves out", read.v2, member, read.v1)
					}
				}
			}
		})
	}
	for name, value := range map[string]string{
		"a time to come": cut.Time().Add(24 * time.Hour).Format(time.RFC3339), "no time": apitest.MalformedAsOf, "a time with no offset": "2026-12-31T00:00:00",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, read := range reads {
				sent := read.with("as_of=" + url.QueryEscape(value))
				for _, target := range []string{sent.v1, sent.v2} {
					answer := rig.Read(t, callers[1], target, false)
					var refusal apitest.RefusalAnswer
					_ = json.Unmarshal(answer.Body, &refusal)
					if answer.Status != http.StatusBadRequest || refusal.Code != contracts.DispatchInvalidAsOf {
						t.Errorf("GET %s answers %d %s, want 400 %s", target, answer.Status, apitest.AbbreviateAnswer(answer.Body), contracts.DispatchInvalidAsOf)
					}
				}
			}
		})
	}
}

func TestTheV2LogsAtATimeBeforeTheirOwner(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASVB", "name": "Before the owner"}, "alice")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVB", "title": "An issue made later"}).Key
	document := apitest.AsOfUpload(t, handler, "/api/v1/projects/ASVB", "later.md", "# Later\n").ID
	testserver.SettleServed(t, served)
	old := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, "/api/v1/issues/"+issue+"/events", cut))
	if old.Status != http.StatusOK || strings.TrimSpace(string(old.Body)) != "[]" {
		t.Errorf("the /api/v1 events of the issue before it was made: status=%d body=%s, want an empty list", old.Status, old.Body)
	}
	for target, want := range map[string]string{
		"/api/v2/issues/" + issue + "/events":       "ISSUE_NOT_FOUND",
		"/api/v2/artifacts/" + document + "/events": "ARTIFACT_NOT_FOUND",
	} {
		answer := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(answer.Body, &refusal)
		if answer.Status != http.StatusNotFound || refusal.Code != want || strings.Contains(string(answer.Body), "later") {
			t.Errorf("GET %s before it was made: status=%d body=%s, want 404 %s", target, answer.Status, answer.Body, want)
		}
	}
}

func TestTheV2SearchAtAPastTimeRefusesTheFormsItDoesNotAnswerThen(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASVF", "name": "Forms at a cut"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVF", "title": "Forms at a cut"}).Key
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	apitest.FillTextVersionsPast(t, database, cut)
	for target, form := range map[string]string{
		"/api/v2/search-results?q=forms&to=2026-12-31T00:00:00Z":    "to",
		"/api/v2/search-results?q=forms&project=ASVF&project=OTHER": "second project",
	} {
		past := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(past.Body, &refusal)
		if past.Status != http.StatusBadRequest || refusal.Code != contracts.DispatchAsOfNotServed || !strings.HasPrefix(refusal.Error, form) {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want 400 %s naming %s", target, past.Status, past.Body, contracts.DispatchAsOfNotServed, form)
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

func TestTheV2LogsStopAtTheCut(t *testing.T) {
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
	var newest, highest, last int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id) filter (where created_at <= $1), max(id), max(seq) filter (where created_at <= $1 and issue_key = $2) from events`,
		cut.Time(), issue).Scan(&newest, &highest, &last); err != nil || newest == highest {
		t.Fatalf("the log's newest event at the cut is %d and now %d (%v), want a later one now", newest, highest, err)
	}
	log, events := "/api/v2/events?", "/api/v2/issues/"+issue+"/events?"
	idsOf := func(target string) []int64 {
		t.Helper()
		read := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		var page struct {
			Items []model.Event `json:"items"`
		}
		if err := json.Unmarshal(read.Body, &page); err != nil || read.Status != http.StatusOK || page.Items == nil {
			t.Fatalf("GET %s as of the cut: status=%d body=%s (%v)", target, read.Status, read.Body, err)
		}
		held := []int64{}
		for _, event := range page.Items {
			held = append(held, event.ID)
		}
		return held
	}
	for target, want := range map[string][]int64{
		log + "sort=-id&limit=1":                                   {newest},
		log + fmt.Sprintf("before=%d&limit=1", highest+1):          {newest},
		log + fmt.Sprintf("after=%d", newest-1):                    {newest},
		log + fmt.Sprintf("after=%d", newest):                      {},
		log + fmt.Sprintf("after=%d", newest+1):                    {},
		log + fmt.Sprintf("after=%d&before=%d", newest, highest+1): {},
		log + fmt.Sprintf("after=%d", highest+1):                   {},
		log + fmt.Sprintf("after=%d", int64(math.MaxInt64)):        {},
		events + "sort=-seq&limit=1":                               {newest},
		events + fmt.Sprintf("before=%d&limit=1", last+3):          {newest},
		events + fmt.Sprintf("after=%d", last-1):                   {newest},
		events + fmt.Sprintf("after=%d", last):                     {},
	} {
		if got := idsOf(target); !slices.Equal(got, want) {
			t.Errorf("GET %s as of the cut holds the events %v, want %v", target, got, want)
		}
	}
	for _, target := range []string{"/api/v1/events/log", "/api/v1/issues/" + issue + "/events"} {
		old := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target+fmt.Sprintf("?after=%d", highest+1), cut))
		if old.Status != http.StatusOK || strings.TrimSpace(string(old.Body)) != "[]" {
			t.Errorf("GET %s after every position as of the cut: status=%d body=%s, want an empty list", target, old.Status, old.Body)
		}
	}
	names := regexp.MustCompile(fmt.Sprintf(`(^|[^0-9A-Za-z:.-])%d($|[^0-9A-Za-z.-])`, highest))
	for _, target := range []string{log + "after=" + strconv.FormatInt(highest+1, 10), log + "after=-1", log + "after=latest"} {
		past := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		delete(past.Header, "Date")
		if names.Match(past.Body) || names.MatchString(fmt.Sprint(past.Header)) {
			t.Errorf("GET %s as of the cut names %d, the log's highest id now: %v %s", target, highest, past.Header, past.Body)
		}
	}
	for _, refused := range []string{
		testserver.WithAsOf(t, log+"after=-1", cut), testserver.WithAsOf(t, log+"after=latest", cut), log + fmt.Sprintf("after=%d", highest+1),
		testserver.WithAsOf(t, events+"after=-1", cut), testserver.WithAsOf(t, events+fmt.Sprintf("after=%d", last+1), cut),
	} {
		answer := apitest.DocumentRead(t, handler, refused)
		var refusal apitest.RefusalAnswer
		if _ = json.Unmarshal(answer.Body, &refusal); answer.Status != http.StatusBadRequest || refusal.Code != "POSITION_INVALID" {
			t.Errorf("GET %s: status=%d body=%s, want 400 POSITION_INVALID", refused, answer.Status, answer.Body)
		}
	}
}

func TestTheV2LogsAndSearchAtAPastTimeStayTheSameAfterALaterEvent(t *testing.T) {
	t.Parallel()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{"key": "ASVM", "name": "Answers that stand"}, "alice")
	issue := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVM", "title": "An issue read at a cut"}).Key
	document := apitest.AsOfUpload(t, handler, "/api/v1/projects/ASVM", "standing.md", "# Standing\n").ID
	comment := func(body string) {
		for _, owner := range []string{"issues/" + issue, "artifacts/" + document} {
			apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/"+owner+"/comments", map[string]any{"body": body}, "alice")
		}
	}
	comment("Written before the cut.")
	testserver.SettleServed(t, served)
	cut := apitest.DatabaseCut(t, database)
	apitest.AwaitDatabasePast(t, database, cut.Time())
	comment("Written after the cut, before the first reads.")
	testserver.SettleServed(t, served)
	apitest.FillTextVersionsPast(t, database, cut)
	var newest, last int64
	if err := database.Pool.QueryRow(t.Context(), `select max(id), max(seq) filter (where issue_key = $2) from events where created_at <= $1`,
		cut.Time(), issue).Scan(&newest, &last); err != nil {
		t.Fatalf("read the newest event at the cut: %v", err)
	}
	targets := map[string]int{
		fmt.Sprintf("/api/v2/events?after=%d", newest):                  http.StatusOK,
		fmt.Sprintf("/api/v2/events?after=%d", newest+1):                http.StatusOK,
		fmt.Sprintf("/api/v2/events?after=%d", newest+1_000_000):        http.StatusOK,
		fmt.Sprintf("/api/v2/events?before=%d", int64(math.MaxInt64)):   http.StatusOK,
		"/api/v2/events?after=latest":                                   http.StatusBadRequest,
		"/api/v2/issues/" + issue + "/events":                           http.StatusOK,
		fmt.Sprintf("/api/v2/issues/%s/events?after=%d", issue, last+1): http.StatusBadRequest,
		"/api/v2/issues/ASVM-2/events":                                  http.StatusNotFound,
		"/api/v2/artifacts/" + document + "/events":                     http.StatusOK,
		"/api/v2/search-results?q=stand&to=2026-12-31T00:00:00Z":        http.StatusBadRequest,
		"/api/v2/search-results?q=stand&project=ASVM&project=OTHER":     http.StatusBadRequest,
	}
	first := map[string]apitest.AsOfAnswer{}
	for target, status := range targets {
		first[target] = apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut))
		if first[target].Status != status {
			t.Errorf("GET %s as of the cut: status=%d body=%s, want %d", target, first[target].Status, first[target].Body, status)
		}
	}
	comment("Written after the first reads.")
	if made := apitest.AsOfIssue(t, handler, map[string]any{"project": "ASVM", "title": "An issue made after the first reads"}).Key; made != "ASVM-2" {
		t.Fatalf("the later issue is %s, want ASVM-2", made)
	}
	testserver.SettleServed(t, served)
	for target, was := range first {
		if again := apitest.DocumentRead(t, handler, testserver.WithAsOf(t, target, cut)); !reflect.DeepEqual(again, was) {
			t.Errorf("GET %s as of the cut changed with a later event:\nfirst status=%d header=%v body=%s\nagain status=%d header=%v body=%s", target,
				was.Status, was.Header, was.Body, again.Status, again.Header, again.Body)
		}
	}
}
