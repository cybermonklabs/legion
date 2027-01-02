//go:build testhooks

package asks_test

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	apigoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
)

const (
	wrongCopyAt     = `2001-02-03T04:05:06Z`
	wrongAnswer     = `{"user":"mallory@example.com","selected":["Wrong"],"text":"A wrong answer.","at":"` + wrongCopyAt + `","act":{"session":"session-of-mallory"}}`
	wrongResolution = `{"kind":"retracted","reason":"A wrong reason.","actor":{"kind":"user","id":"mallory@example.com"},"at":"` + wrongCopyAt + `"}`

	followsInTheGraphAlone = "session-follows-marshlantern"
	followsInTheTableAlone = "session-follows-in-the-table-alone"
)

type readSource string

const (
	fromFacts    readSource = "facts"
	fromEvents   readSource = "events"
	fromDocument readSource = "document"
)

type copiedRead struct {
	target string
	past   bool
	source readSource
}

func readsNow(source readSource, targets ...string) []copiedRead {
	reads := []copiedRead{}
	for _, target := range targets {
		reads = append(reads, copiedRead{target: target, source: source})
	}
	return reads
}

func readsInThePast(source readSource, targets ...string) []copiedRead {
	reads := readsNow(source, targets...)
	for index := range reads {
		reads[index].past = true
	}
	return reads
}

type statement struct {
	sql       string
	arguments []any
}

func withNoTrigger(t *testing.T, database *store.Store, statements ...statement) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `set local session_replication_role = replica`); err != nil {
			return err
		}
		for _, change := range statements {
			changed, err := tx.Exec(t.Context(), change.sql, change.arguments...)
			if err != nil {
				return err
			}
			if changed.RowsAffected() == 0 {
				t.Errorf("this changes nothing: %s", change.sql)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write wrong values: %v", err)
	}
}

var (
	wrongCopies = []statement{
		{`update asks set answer = $1 where state = 'answered'`, []any{wrongAnswer}},
		{`update asks set resolution = $1 where state = 'resolved'`, []any{wrongResolution}},
		{`insert into ask_followers (ask_id, session_id, node_kind, node_address) select id, $1, 'ask', id::text from asks`, []any{followsInTheTableAlone}},
		{`update ask_followers set since = $1::text::timestamptz`, []any{wrongCopyAt}},
		{`update going_requests set words = 'mallory asks this', card_person = 'mallory@example.com',
			created_at = now() + interval '1 day', ends_at = now() + interval '1 day'`, nil},
		{`insert into going_events (request_id, sequence, name, data, created_at) select id, 101, 'end', '{"wrong":true}', 'epoch' from going_requests`, nil},
	}
	wrongFacts = []statement{
		{`select by_hand.write_answer(id::text, case state when 'open' then 'answered' else state end,
			case when state <> 'resolved' then $1::jsonb end, resolution) from asks`, []any{wrongAnswer}},
		{`select by_hand.unfollow(id, $1) from asks`, []any{followsInTheGraphAlone}},
		{`select by_hand.write('ask', ask_id::text, since, jsonb_build_object('kind', 'session', 'id', session_id), array[('session', session_id, null, null)::by_hand.node],
			array[('followed_by', 'session', session_id)::by_hand.fact]) from ask_followers where session_id = $1`, []any{followsInTheTableAlone}},
		{`update graph_tuples set at = $1::text::timestamptz where from_kind = 'ask' and kind in ('answer_state', 'followed_by')`, []any{wrongCopyAt}},
		{`update graph_tuples set to_id = replace(to_id, 'marshlantern', 'mallory') where from_kind = 'interaction' and kind = 'frame'`, nil},
	}
	wrongEvents = []statement{
		{`update events set payload = payload || jsonb_build_object('author', jsonb_build_object('kind', 'session', 'id', $3::text))
				|| case when jsonb_typeof(payload->'answer') = 'object' then jsonb_build_object('answer', $1::jsonb) else '{}' end
				|| case when jsonb_typeof(payload->'resolution') = 'object' then jsonb_build_object('resolution', $2::jsonb) else '{}' end
			where type like 'ask.%' and payload ? 'question'`, []any{wrongAnswer, wrongResolution, followsInTheTableAlone}},
	}
)

var (
	ofOneRequest     = regexp.MustCompile(`"(as_of|search_id)":"[^"]*"|"(age_seconds|limit|took_ms)":[0-9]+`)
	ofOneAnswersPoll = regexp.MustCompile(`"(from|since)":"[^"]*"`)
)

func comparableAnswer(t *testing.T, rig *testserver.BrokerTokenRig, target string) string {
	t.Helper()
	body := apitest.WantStatus(t, "GET "+target, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, apitest.SightControl), http.StatusOK).Body.String()
	body = ofOneRequest.ReplaceAllString(body, "")
	if strings.HasPrefix(target, "/api/v1/agents/") || strings.HasPrefix(target, "/api/v2/agents/") {
		body = ofOneAnswersPoll.ReplaceAllString(body, "")
	}
	return body
}

func requireSameAnswers(t *testing.T, before, after map[string]string) {
	t.Helper()
	for _, target := range slices.Sorted(maps.Keys(before)) {
		want, got := before[target], after[target]
		if got == want {
			continue
		}
		at := 0
		for at < min(len(got), len(want)) && got[at] == want[at] {
			at++
		}
		from := max(0, at-120)
		t.Errorf("GET %s reads a copy: with the copies changed it answers\n%.400s\nand before\n%.400s", target, got[from:], want[from:])
	}
}

func answerShortly(t *testing.T, rig *testserver.BrokerTokenRig, of answeredProject, ending ...going.Event) string {
	t.Helper()
	run, err := api.ServerRecordGoingRequestForTest(rig.Served, t.Context(), model.Actor{Kind: "user", ID: apitest.SightControl}, of.Key, "Which marshlantern is open?")
	if err != nil {
		t.Fatalf("ask for a short answer: %v", err)
	}
	found := going.Hit{Kind: "ask", ID: of.asked, Title: "Is it marshlantern reopened?", Href: "/issues/" + of.reopened}
	if err := api.ServerRecordGoingSourcesForTest(rig.Served, t.Context(), run.ID, []going.Hit{found}, nil, nil); err != nil {
		t.Fatalf("store what the short answer found: %v", err)
	}
	for _, part := range append([]going.Event{going.Text("The marshlantern of the other issue."), going.Item(found)}, ending...) {
		if _, err := apigoing.AppendGoingEventForTest(t.Context(), rig.Database.Pool, run.ID, part); err != nil {
			t.Fatalf("store the part %s of the short answer: %v", part.Name, err)
		}
	}
	return run.ID
}

func projectAnsweredEveryWay(t *testing.T) (*testserver.BrokerTokenRig, answeredProject, asof.Cut) {
	t.Helper()
	rig, project := askingProject(t)
	of := answerEveryWay(t, rig, project, "marshlantern")
	of.shortAnswer = answerShortly(t, rig, of, going.End(6, 1))
	past := apitest.DatabaseCut(t, rig.Database)
	underTheIssue := func(question string) string {
		t.Helper()
		return apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.WantStatus(t, "ask under the issue", apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+of.Issue+"/asks",
			map[string]any{"question": question, "under": "dispatch://" + of.Issue, "actor": apitest.SessionActor()}), http.StatusCreated)).ID
	}
	settle := func(ask, how string, body map[string]any) {
		t.Helper()
		apitest.WantStatus(t, how+" a question", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/"+how, body, apitest.SightOutsider), http.StatusOK)
	}
	for _, ask := range []string{of.waiting, underTheIssue("Is it marshlantern answered under the issue?")} {
		settle(ask, "answer", map[string]any{"text": "The " + wordOfEveryAnswer + " marshlantern later.", "expected_edited_at": nil})
	}
	settle(underTheIssue("Is it marshlantern resolved under the issue?"), "resolve",
		map[string]any{"kind": "resolved", "reason": "The " + wordOfEveryAnswer + " marshlantern resolved later."})
	apitest.FillTextVersionsPast(t, rig.Database, past)
	return rig, of, past
}

// answersOf names the source of each read, and gives a function that sends them all. Each call asks for
// another number of rows, so that no list comes from the memory of the server.
func answersOf(t *testing.T, rig *testserver.BrokerTokenRig, past asof.Cut, reads []copiedRead) (map[string]readSource, func() map[string]string) {
	t.Helper()
	sources := map[string]readSource{}
	for _, read := range reads {
		target := read.target
		if read.past {
			target = testserver.WithAsOf(t, target, past)
		}
		sources[target] = read.source
	}
	round := 0
	return sources, func() map[string]string {
		t.Helper()
		bodies := map[string]string{}
		round++
		for _, target := range slices.Sorted(maps.Keys(sources)) {
			bodies[target] = comparableAnswer(t, rig, strings.Replace(target, "limit=200", "limit="+strconv.Itoa(200-round), 1))
		}
		return bodies
	}
}

func requireNothingReadsTheCopies(t *testing.T, readsOf func(of answeredProject) []copiedRead) {
	t.Helper()
	rig, of, past := projectAnsweredEveryWay(t)
	sources, answers := answersOf(t, rig, past, readsOf(of))
	before := answers()
	withNoTrigger(t, rig.Database, wrongCopies...)
	got := answers()
	requireSameAnswers(t, before, got)
	for _, step := range []struct {
		source readSource
		wrong  []statement
	}{{fromFacts, wrongFacts}, {fromEvents, wrongEvents}} {
		withNoTrigger(t, rig.Database, step.wrong...)
		changed := answers()
		for _, target := range slices.Sorted(maps.Keys(sources)) {
			if sources[target] == step.source && changed[target] == got[target] {
				t.Errorf("GET %s shows nothing of the wrong %s, so it cannot tell whether it reads the copies: %.600s", target, step.source, changed[target])
			}
		}
	}
}

// withoutTheOldColumns gives another name to each column and each table that repeats a fact and goes, so
// that a statement that still names one fails. The function that gives a short answer its keys names one
// until the release that drops them, and gets the new name.
func withoutTheOldColumns(t *testing.T, database *store.Store) {
	t.Helper()
	facts.DropHandWrittenRows(t, database.Pool)
	var keys []string
	if err := database.Pool.QueryRow(t.Context(), `
		select array(select pg_get_functiondef(oid) from pg_proc
			where pronamespace = 'public'::regnamespace and proname like 'going\_requests\_row\_security\_%' and prosrc ~ '\mwords\M')`).Scan(&keys); err != nil {
		t.Fatalf("read the functions that give a short answer its keys: %v", err)
	}
	if len(keys) != 1 {
		t.Fatalf("%d functions of the keys of a short answer name its words, want the one that this test changes", len(keys))
	}
	for _, statement := range []string{
		`alter table asks rename column answer to gone_answer`,
		`alter table asks rename column resolution to gone_resolution`,
		`alter table ask_followers rename to gone_ask_followers`,
		`alter table going_events rename to gone_going_events`,
		`alter table going_requests rename column words to gone_words`,
		`alter table going_requests rename column created_at to gone_created_at`,
		`alter table going_requests rename column ends_at to gone_ends_at`,
		`alter table going_requests rename column card_person to gone_card_person`,
		regexp.MustCompile(`\bwords\b`).ReplaceAllString(keys[0], "gone_words"),
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%.200s: %v", statement, err)
		}
	}
}

func requireEachReadWorksWithoutTheOldColumns(t *testing.T, readsOf func(of answeredProject) []copiedRead) {
	t.Helper()
	rig, of, past := projectAnsweredEveryWay(t)
	_, answers := answersOf(t, rig, past, readsOf(of))
	before := answers()
	withoutTheOldColumns(t, rig.Database)
	requireSameAnswers(t, before, answers())
}

func readsInAQuestion(of answeredProject) []copiedRead {
	reads := []copiedRead{}
	for _, ask := range of.marks[1:] {
		reads = append(reads, readsNow(fromFacts, "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v2/asks/"+ask+"?include=thread")...)
		reads = append(reads, readsInThePast(fromEvents, "/api/v1/asks/"+ask)...)
	}
	return reads
}

func TestNothingReadsACopyThatGoesInAQuestion(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInAQuestion)
}

func TestEachReadWorksWithoutTheOldColumnsInAQuestion(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInAQuestion)
}

func readsInAListOfQuestions(of answeredProject) []copiedRead {
	issue, text := "/issues/"+of.Issue, "/api/v1/artifacts/"+of.spec+"/text"
	return slices.Concat(
		readsNow(fromFacts,
			"/api/v1"+issue+"/asks?state=all", "/api/v1"+issue+"/asks?state=all&thread=1", "/api/v1"+issue+"/asks?state=answered&order=activity",
			"/api/v2"+issue+"/asks?state=all&limit=200", "/api/v2"+issue+"/ask-threads?state=all&include=thread",
			"/api/v2"+issue+"/tree?view=conversation", "/api/v2"+issue+"/workflow",
			"/api/v1"+issue+"/decisions", "/api/v2"+issue+"/decisions?include=open_questions",
			"/api/v1/issues/"+of.closed+"/asks?state=all", "/api/v1/issues/"+of.reopened+"/asks?state=all",
			"/api/v1/artifacts/"+of.Document+"/asks?state=all", "/api/v2/asks?state=answered&source=artifact:"+of.spec, text,
			"/api/v2/asks?state=answered&project="+of.Key, "/api/v2/asks?state=resolved&project="+of.Key),
		readsNow(fromDocument, "/api/v1/artifacts/"+of.spec+"/blocks"),
		readsInThePast(fromEvents,
			"/api/v1"+issue+"/asks?state=all", "/api/v1"+issue+"/asks?state=all&thread=1",
			"/api/v1/issues/"+of.closed+"/asks?state=all",
			text),
	)
}

func TestNothingReadsACopyThatGoesInAListOfQuestions(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInAListOfQuestions)
}

func TestEachReadWorksWithoutTheOldColumnsInAListOfQuestions(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInAListOfQuestions)
}

func readsInTheInbox(answeredProject) []copiedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/inbox", "/api/v2/me/inbox", "/api/v2/me/inbox?waiting_on=anyone", "/api/v1/me/replies?state=inbox&limit=200",
			"/api/v2/me/threads", "/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"),
		readsInThePast(fromEvents, "/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone"),
	)
}

func TestNothingReadsACopyThatGoesInTheInbox(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInTheInbox)
}

func TestEachReadWorksWithoutTheOldColumnsInTheInbox(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInTheInbox)
}

func readsInASearch(answeredProject) []copiedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/search?limit=50&q="+wordOfEveryAnswer, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer,
			"/api/v2/search-results?kind=ask&limit=50&q="+wordOfEveryAnswer),
		readsInThePast(fromEvents, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer),
	)
}

func TestNothingReadsACopyThatGoesInASearch(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInASearch)
}

func TestEachReadWorksWithoutTheOldColumnsInASearch(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInASearch)
}

func readsInTheOpenQuestions(of answeredProject) []copiedRead {
	bySession, ofProject := "/api/v1/asks/open?author_session="+askingInBothProjects, "/api/v1/asks/open?project="+of.Key
	return slices.Concat(
		readsNow(fromFacts, bySession, ofProject, "/api/v2/asks?state=open&project="+of.Key),
		readsInThePast(fromFacts, bySession, ofProject),
	)
}

func TestNothingReadsACopyThatGoesInTheOpenQuestions(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInTheOpenQuestions)
}

func TestEachReadWorksWithoutTheOldColumnsInTheOpenQuestions(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInTheOpenQuestions)
}

func readsInTheAnswers(of answeredProject) []copiedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/me/answers?limit=200", "/api/v2/me/answers?limit=200", "/api/v1/me/agreements?limit=200",
			"/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v2/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
		readsInThePast(fromEvents, "/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
	)
}

func TestNothingReadsACopyThatGoesInTheAnswers(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInTheAnswers)
}

func TestEachReadWorksWithoutTheOldColumnsInTheAnswers(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInTheAnswers)
}

func readsInTheFollowers(of answeredProject) []copiedRead {
	followed := of.marks[2]
	sessions := "?id=" + followsInTheGraphAlone + "&id=" + followsInTheTableAlone
	edges := "/references?from=" + url.QueryEscape("dispatch://"+of.Issue+"/ask/"+followed)
	return slices.Concat(
		readsNow(fromFacts, "/api/v2/asks/"+followed+"?include=thread", "/api/v1/agents/known"+sessions, "/api/v2/known-sessions"+sessions,
			"/api/v1/agents/"+followsInTheGraphAlone+"/answers", "/api/v2/agents/"+followsInTheGraphAlone+"/answers",
			"/api/v1"+edges, "/api/v2"+edges),
		readsInThePast(fromEvents, "/api/v1/agents/"+followsInTheGraphAlone+"/answers"),
	)
}

func TestNothingReadsACopyThatGoesInTheFollowers(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInTheFollowers)
}

func TestEachReadWorksWithoutTheOldColumnsInTheFollowers(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInTheFollowers)
}

func readsInTheEvents(of answeredProject) []copiedRead {
	issue, spec := "/issues/"+of.Issue+"/events", "/artifacts/"+of.Document+"/events"
	return slices.Concat(
		readsNow(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v2"+issue+"?limit=200", "/api/v1"+spec, "/api/v2"+spec,
			"/api/v1/events/log?after=0", "/api/v2/events?limit=100"),
		readsInThePast(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v1"+spec, "/api/v1/events/log?after=0"),
	)
}

func TestNothingReadsACopyThatGoesInTheEvents(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInTheEvents)
}

func TestEachReadWorksWithoutTheOldColumnsInTheEvents(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInTheEvents)
}

func readsInAShortAnswer(of answeredProject) []copiedRead {
	node := "/references?from=" + url.QueryEscape("dispatch://interaction/"+of.shortAnswer)
	return readsNow(fromFacts, "/api/v2/going-requests/"+of.shortAnswer+"/stream", "/api/v1"+node, "/api/v2"+node)
}

func TestNothingReadsACopyThatGoesInAShortAnswer(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, readsInAShortAnswer)
}

func TestEachReadWorksWithoutTheOldColumnsInAShortAnswer(t *testing.T) {
	t.Parallel()
	requireEachReadWorksWithoutTheOldColumns(t, readsInAShortAnswer)
}

// TestNothingReadsACopyThatGoesWhenAQuestionGetsOtherWords: the triggers on the words of a question write
// its text for the search, which has its answer too.
func TestNothingReadsACopyThatGoesWhenAQuestionGetsOtherWords(t *testing.T) {
	t.Parallel()
	rig, of, _ := projectAnsweredEveryWay(t)
	answered := of.marks[2]
	read := func(target string) string { return comparableAnswer(t, rig, target) }
	before := apitest.DecodeBody[struct {
		Answer json.RawMessage `json:"answer"`
	}](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/asks/"+answered, nil, apitest.SightControl)).Answer
	withNoTrigger(t, rig.Database, wrongCopies...)
	apitest.WantStatus(t, "give an open question other words", apitest.DispatchRequest(t, rig.Handler, http.MethodPatch, "/api/v2/asks/"+of.asked,
		map[string]any{"question": "Is it marshlantern under quillfeather words?"}, apitest.SightControl), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "give an answered question other words", `update asks set question = 'Is it marshlantern in quillfeather words?' where id = $1`, answered)

	const search = "/api/v1/search/results?kind=ask&limit=50&q="
	for _, ask := range []string{of.asked, answered} {
		if found := read(search + "quillfeather"); !strings.Contains(found, ask) {
			t.Errorf("a search for the new words does not find the question %s: %.600s", ask, found)
		}
	}
	if found := read(search + wordOfEveryAnswer); !strings.Contains(found, answered) {
		t.Errorf("a search for the answer does not find the question: %.600s", found)
	}
	if found := read(search + "wrong"); strings.Contains(found, answered) {
		t.Errorf("a search finds the question by the answer of its row: %.600s", found)
	}
	var ofTheGraph bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select k.search = search_vector('', search_text(k.question || ' ' || ask_search_suffix(k.options, v.answer)))
		from asks k join ask_answers v on v.ask_id = k.id where k.id = $1`, answered).Scan(&ofTheGraph); err != nil {
		t.Fatalf("read the search text of the question: %v", err)
	}
	if !ofTheGraph {
		t.Error("the search text in the row of the question does not have the answer of the graph")
	}
	if after := read("/api/v1/asks/" + answered); !strings.Contains(after, string(before)) {
		t.Errorf("the question reads\n%.600s\nwith other words, want its answer %s", after, before)
	}
}

func TestEachReadWorksWithoutTheOldColumnsAfterEachWrite(t *testing.T) {
	t.Parallel()
	rig, of, _ := projectAnsweredEveryWay(t)
	pool, person := rig.Database.Pool, model.Actor{
		Kind: "user", ID: apitest.SightControl, Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}},
	}
	withoutTheOldColumns(t, rig.Database)
	send := func(what, method, target string, body map[string]any) string {
		t.Helper()
		return apitest.WantStatus(t, what, apitest.DispatchRequest(t, rig.Handler, method, target, body, apitest.SightControl), http.StatusOK).Body.String()
	}

	ask := testserver.OpenAskAs(t, rig.Handler, of.Issue, askingInBothProjects, "Is it marshlantern without the old columns?")
	first := apitest.DecodeBody[struct {
		Answer struct {
			At string `json:"at"`
		} `json:"answer"`
	}](t, apitest.WantStatus(t, "answer", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "The first marshlantern.", "expected_edited_at": nil}, apitest.SightControl), http.StatusOK)).Answer.At
	send("change the answer", http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "The second marshlantern.", "expected_edited_at": nil, "expected_answer_at": first})
	followed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+followsInTheGraphAlone, nil, apitest.SightControl)
	if followed.Code >= http.StatusMultipleChoices {
		t.Fatalf("follow: %d %s", followed.Code, followed.Body)
	}
	resolved := testserver.OpenAskAs(t, rig.Handler, of.Issue, askingInBothProjects, "Is it marshlantern to resolve?")
	send("resolve", http.MethodPost, "/api/v1/asks/"+resolved+"/resolve", map[string]any{"kind": "resolved", "reason": "The marshlantern reason."})
	ended, cancelled := answerShortly(t, rig, of, going.End(6, 1)), answerShortly(t, rig, of)
	send("cancel a short answer", http.MethodPut, "/api/v2/going-requests/"+cancelled+"/cancellation", map[string]any{"reason": "stopped"})

	requirement, at := uuid.NewString(), time.Now().UTC().Truncate(time.Microsecond)
	fact := func(fact graphstore.Tuple) graphstore.Tuple {
		fact.FromKind, fact.FromID, fact.At, fact.Who, fact.SourceEvent, fact.Asserted = graphstore.KindRequirement, requirement, at, person, graphstore.NoEvent, true
		return fact
	}
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, []graphstore.Node{{
			Type: graphstore.TypeRequirement, ID: requirement, Visibility: graphstore.VisibilityProject, State: graphstore.StateSettled,
			Project: of.Key, Attributes: graphstore.NoAttributes{}, MadeAt: at, MadeBy: person, SourceEvent: graphstore.NoEvent, Changed: true,
		}}, []graphstore.Tuple{
			fact(graphstore.Tuple{Kind: graphstore.LinkOfIssue, ToKind: graphstore.KindIssue, ToID: of.Issue}),
			fact(graphstore.Tuple{Kind: graphstore.LinkPartOf, ToKind: graphstore.KindAsk, ToID: ask}),
			fact(graphstore.Tuple{Attribute: graphstore.AttributeText, ToKind: graphstore.KindValue, ToID: "The marshlantern stays lit."}),
		})
	}); err != nil {
		t.Fatalf("save a requirement under the answered question: %v", err)
	}

	elsewhere := apitest.CreateInteractionIssue(t, rig.Handler, "MOVED", "Another project", "A spec").Key
	apitest.SeedExec(t, rig.Database, "move the question that the short answers found", `update asks set issue_key = $2 where id = $1`, of.asked, elsewhere)
	testserver.OneBackgroundRound(t, rig.Database, rig.Deps.Docs.(*docs.Service))
	if _, err := graphcensus.StoreCensus(t.Context(), pool.Config().ConnString()); err != nil {
		t.Errorf("the census of the graph: %v", err)
	}
	if _, err := graphcensus.ProjectCensus(t.Context(), pool); err != nil {
		t.Errorf("the census of the projects: %v", err)
	}

	for target, want := range map[string]string{
		"/api/v1/asks/" + ask:                               "The second marshlantern.",
		"/api/v2/asks/" + ask + "?include=thread":           followsInTheGraphAlone,
		"/api/v1/asks/" + resolved:                          "The marshlantern reason.",
		"/api/v2/going-requests/" + ended + "/stream":       "event: end",
		"/api/v2/going-requests/" + cancelled + "/stream":   going.AnswerStopped,
		"/api/v1/search/results?kind=ask&limit=50&q=second": ask,
	} {
		if got := comparableAnswer(t, rig, target); !strings.Contains(got, want) {
			t.Errorf("GET %s reads %.600s, want %q in it", target, got, want)
		}
	}
}
