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
)

const (
	wrongAt         = `2001-02-03T04:05:06Z`
	wrongAnswer     = `{"user":"mallory@example.com","selected":["Wrong"],"text":"A wrong answer.","at":"` + wrongAt + `","act":{"session":"session-of-mallory"}}`
	wrongResolution = `{"kind":"retracted","reason":"A wrong reason.","actor":{"kind":"user","id":"mallory@example.com"},"at":"` + wrongAt + `"}`

	followsMarshlantern = "session-follows-marshlantern"
	followsByAWrongFact = "session-follows-by-a-wrong-fact"
)

type readSource string

const (
	fromFacts    readSource = "facts"
	fromEvents   readSource = "events"
	fromDocument readSource = "document"
)

type sourcedRead struct {
	target string
	past   bool
	source readSource
}

func readsNow(source readSource, targets ...string) []sourcedRead {
	reads := []sourcedRead{}
	for _, target := range targets {
		reads = append(reads, sourcedRead{target: target, source: source})
	}
	return reads
}

func readsInThePast(source readSource, targets ...string) []sourcedRead {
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
	wrongFacts = []statement{
		{`select by_hand.write_answer(ask.id::text, case ask.state when 'open' then 'answered' else ask.state end,
			case when ask.state <> 'resolved' then $1::jsonb end, held.resolution) from asks ask left join ask_answers held on held.ask_id = ask.id`, []any{wrongAnswer}},
		{`select by_hand.unfollow(id, $1) from asks`, []any{followsMarshlantern}},
		{`select by_hand.follow(id, $1) from asks`, []any{followsByAWrongFact}},
		{`update graph_tuples set at = $1::text::timestamptz where from_kind = 'ask' and kind in ('answer_state', 'followed_by')`, []any{wrongAt}},
		{`update graph_tuples set to_id = replace(to_id, 'marshlantern', 'mallory') where from_kind = 'interaction' and kind = 'frame'`, nil},
	}
	wrongEvents = []statement{
		{`update events set payload = payload || jsonb_build_object('author', jsonb_build_object('kind', 'session', 'id', $3::text))
				|| case when jsonb_typeof(payload->'answer') = 'object' then jsonb_build_object('answer', $1::jsonb) else '{}' end
				|| case when jsonb_typeof(payload->'resolution') = 'object' then jsonb_build_object('resolution', $2::jsonb) else '{}' end
			where type like 'ask.%' and payload ? 'question'`, []any{wrongAnswer, wrongResolution, followsByAWrongFact}},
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
func answersOf(t *testing.T, rig *testserver.BrokerTokenRig, past asof.Cut, reads []sourcedRead) (map[string]readSource, func() map[string]string) {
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

// requireEachReadShowsItsSource changes the facts, and then the events, to wrong ones: each read that says it reads the one
// answers otherwise then.
func requireEachReadShowsItsSource(t *testing.T, readsOf func(of answeredProject) []sourcedRead) {
	t.Helper()
	rig, of, past := projectAnsweredEveryWay(t)
	sources, answers := answersOf(t, rig, past, readsOf(of))
	before := answers()
	for _, step := range []struct {
		source readSource
		wrong  []statement
	}{{fromFacts, wrongFacts}, {fromEvents, wrongEvents}} {
		withNoTrigger(t, rig.Database, step.wrong...)
		changed := answers()
		for _, target := range slices.Sorted(maps.Keys(sources)) {
			if sources[target] == step.source && changed[target] == before[target] {
				t.Errorf("GET %s shows nothing of the wrong %s: %.600s", target, step.source, changed[target])
			}
		}
	}
}

func readsInAQuestion(of answeredProject) []sourcedRead {
	reads := []sourcedRead{}
	for _, ask := range of.marks[1:] {
		reads = append(reads, readsNow(fromFacts, "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v2/asks/"+ask+"?include=thread")...)
		reads = append(reads, readsInThePast(fromEvents, "/api/v1/asks/"+ask)...)
	}
	return reads
}

func TestEachReadShowsItsSourceInAQuestion(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInAQuestion)
}

func readsInAListOfQuestions(of answeredProject) []sourcedRead {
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

func TestEachReadShowsItsSourceInAListOfQuestions(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInAListOfQuestions)
}

func readsInTheInbox(answeredProject) []sourcedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/inbox", "/api/v2/me/inbox", "/api/v2/me/inbox?waiting_on=anyone", "/api/v1/me/replies?state=inbox&limit=200",
			"/api/v2/me/threads", "/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"),
		readsInThePast(fromEvents, "/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone"),
	)
}

func TestEachReadShowsItsSourceInTheInbox(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInTheInbox)
}

func readsInASearch(answeredProject) []sourcedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/search?limit=50&q="+wordOfEveryAnswer, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer,
			"/api/v2/search-results?kind=ask&limit=50&q="+wordOfEveryAnswer),
		readsInThePast(fromEvents, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer),
	)
}

func TestEachReadShowsItsSourceInASearch(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInASearch)
}

func readsInTheOpenQuestions(of answeredProject) []sourcedRead {
	bySession, ofProject := "/api/v1/asks/open?author_session="+askingInBothProjects, "/api/v1/asks/open?project="+of.Key
	return slices.Concat(
		readsNow(fromFacts, bySession, ofProject, "/api/v2/asks?state=open&project="+of.Key),
		readsInThePast(fromFacts, bySession, ofProject),
	)
}

func TestEachReadShowsItsSourceInTheOpenQuestions(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInTheOpenQuestions)
}

func readsInTheAnswers(of answeredProject) []sourcedRead {
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/me/answers?limit=200", "/api/v2/me/answers?limit=200", "/api/v1/me/agreements?limit=200",
			"/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v2/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
		readsInThePast(fromEvents, "/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
	)
}

func TestEachReadShowsItsSourceInTheAnswers(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInTheAnswers)
}

func readsInTheFollowers(of answeredProject) []sourcedRead {
	followed := of.marks[2]
	sessions := "?id=" + followsMarshlantern + "&id=" + followsByAWrongFact
	edges := "/references?from=" + url.QueryEscape("dispatch://"+of.Issue+"/ask/"+followed)
	return slices.Concat(
		readsNow(fromFacts, "/api/v1/asks/"+followed+"/followers", "/api/v1/agents/known"+sessions, "/api/v2/known-sessions"+sessions,
			"/api/v1/agents/"+followsMarshlantern+"/answers", "/api/v2/agents/"+followsMarshlantern+"/answers",
			"/api/v1"+edges, "/api/v2"+edges),
		readsInThePast(fromEvents, "/api/v1/agents/"+followsMarshlantern+"/answers"),
	)
}

func TestEachReadShowsItsSourceInTheFollowers(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInTheFollowers)
}

func readsInTheEvents(of answeredProject) []sourcedRead {
	issue, spec := "/issues/"+of.Issue+"/events", "/artifacts/"+of.Document+"/events"
	return slices.Concat(
		readsNow(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v2"+issue+"?limit=200", "/api/v1"+spec, "/api/v2"+spec,
			"/api/v1/events/log?after=0", "/api/v2/events?limit=100"),
		readsInThePast(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v1"+spec, "/api/v1/events/log?after=0"),
	)
}

func TestEachReadShowsItsSourceInTheEvents(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInTheEvents)
}

func readsInAShortAnswer(of answeredProject) []sourcedRead {
	node := "/references?from=" + url.QueryEscape("dispatch://interaction/"+of.shortAnswer)
	return readsNow(fromFacts, "/api/v2/going-requests/"+of.shortAnswer+"/stream", "/api/v1"+node, "/api/v2"+node)
}

func TestEachReadShowsItsSourceInAShortAnswer(t *testing.T) {
	t.Parallel()
	requireEachReadShowsItsSource(t, readsInAShortAnswer)
}

// TestAQuestionWithOtherWordsKeepsItsAnswerInTheSearch: the triggers on the words of a question write
// its text for the search, which has its answer too.
func TestAQuestionWithOtherWordsKeepsItsAnswerInTheSearch(t *testing.T) {
	t.Parallel()
	rig, of, _ := projectAnsweredEveryWay(t)
	answered := of.marks[2]
	read := func(target string) string { return comparableAnswer(t, rig, target) }
	before := apitest.DecodeBody[struct {
		Answer json.RawMessage `json:"answer"`
	}](t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/asks/"+answered, nil, apitest.SightControl)).Answer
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

func TestEachReadShowsWhatEachWriteStored(t *testing.T) {
	t.Parallel()
	rig, of, _ := projectAnsweredEveryWay(t)
	pool, person := rig.Database.Pool, model.Actor{
		Kind: "user", ID: apitest.SightControl, Credential: &model.Credential{Scopes: []string{model.ScopePerson, model.ScopeApprove}},
	}
	send := func(what, method, target string, body map[string]any) string {
		t.Helper()
		return apitest.WantStatus(t, what, apitest.DispatchRequest(t, rig.Handler, method, target, body, apitest.SightControl), http.StatusOK).Body.String()
	}

	ask := testserver.OpenAskAs(t, rig.Handler, of.Issue, askingInBothProjects, "Is it marshlantern after each write?")
	first := apitest.DecodeBody[struct {
		Answer struct {
			At string `json:"at"`
		} `json:"answer"`
	}](t, apitest.WantStatus(t, "answer", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "The first marshlantern.", "expected_edited_at": nil}, apitest.SightControl), http.StatusOK)).Answer.At
	send("change the answer", http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"text": "The second marshlantern.", "expected_edited_at": nil, "expected_answer_at": first})
	followed := apitest.DispatchRequest(t, rig.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+followsMarshlantern, nil, apitest.SightControl)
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
		"/api/v1/asks/" + ask + "/followers":                followsMarshlantern,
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
