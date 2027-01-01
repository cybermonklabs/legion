//go:build testhooks

package asks_test

import (
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
		{`update asks set answer = $1 where answer is not null`, []any{wrongAnswer}},
		{`update asks set resolution = $1 where resolution is not null`, []any{wrongResolution}},
		{`delete from ask_followers where session_id = $1`, []any{followsInTheGraphAlone}},
		{`insert into ask_followers (ask_id, session_id, node_kind, node_address) select id, $1, 'ask', id::text from asks`, []any{followsInTheTableAlone}},
		{`update ask_followers set since = $1::text::timestamptz`, []any{wrongCopyAt}},
	}
	wrongFacts = []statement{
		{`select by_hand.write_answer(id::text, case state when 'open' then 'answered' else state end,
			case when state <> 'resolved' then $1::jsonb end, resolution) from asks`, []any{wrongAnswer}},
		{`select by_hand.unfollow(id, $1) from asks`, []any{followsInTheGraphAlone}},
		{`select by_hand.write('ask', ask_id::text, since, jsonb_build_object('kind', 'session', 'id', session_id), array[('session', session_id, null, null)::by_hand.node],
			array[('followed_by', 'session', session_id)::by_hand.fact]) from ask_followers where session_id = $1`, []any{followsInTheTableAlone}},
		{`update graph_tuples set at = $1::text::timestamptz where from_kind = 'ask' and kind in ('answer_state', 'followed_by')`, []any{wrongCopyAt}},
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

func requireNothingReadsTheCopies(t *testing.T, readsOf func(of answeredProject) []copiedRead) {
	t.Helper()
	rig, project := askingProject(t)
	of := answerEveryWay(t, rig, project, "marshlantern")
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

	sources := map[string]readSource{}
	for _, read := range readsOf(of) {
		target := read.target
		if read.past {
			target = testserver.WithAsOf(t, target, past)
		}
		sources[target] = read.source
	}
	targets := slices.Sorted(maps.Keys(sources))
	round := 0
	answers := func() map[string]string {
		t.Helper()
		bodies := map[string]string{}
		round++
		for _, target := range targets {
			notKeptInMemory := strings.Replace(target, "limit=200", "limit="+strconv.Itoa(200-round), 1)
			bodies[target] = comparableAnswer(t, rig, notKeptInMemory)
		}
		return bodies
	}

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
		for _, target := range targets {
			if sources[target] == step.source && changed[target] == got[target] {
				t.Errorf("GET %s shows nothing of the wrong %s, so it cannot tell whether it reads the copies: %.600s", target, step.source, changed[target])
			}
		}
	}
}

func TestNothingReadsACopyThatGoesInAQuestion(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		reads := []copiedRead{}
		for _, ask := range of.marks[1:] {
			reads = append(reads, readsNow(fromFacts, "/api/v1/asks/"+ask, "/api/v2/asks/"+ask, "/api/v2/asks/"+ask+"?include=thread")...)
			reads = append(reads, readsInThePast(fromEvents, "/api/v1/asks/"+ask)...)
		}
		return reads
	})
}

func TestNothingReadsACopyThatGoesInAListOfQuestions(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		issue, text := "/issues/"+of.Issue, "/api/v1/artifacts/"+of.spec+"/text"
		return slices.Concat(
			readsNow(fromFacts,
				"/api/v1"+issue+"/asks?state=all", "/api/v1"+issue+"/asks?state=all&thread=1", "/api/v1"+issue+"/asks?state=answered&order=activity",
				"/api/v2"+issue+"/asks?state=all&limit=200", "/api/v2"+issue+"/ask-threads?state=all&include=thread",
				"/api/v2"+issue+"/tree", "/api/v2"+issue+"/tree?view=conversation", "/api/v2"+issue+"/workflow",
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
	})
}

func TestNothingReadsACopyThatGoesInTheInbox(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(answeredProject) []copiedRead {
		return slices.Concat(
			readsNow(fromFacts, "/api/v1/inbox", "/api/v2/me/inbox", "/api/v2/me/inbox?waiting_on=anyone", "/api/v1/me/replies?state=inbox&limit=200",
				"/api/v2/me/threads", "/api/v1/me/asks/by-session", "/api/v2/me/asks/by-session"),
			readsInThePast(fromEvents, "/api/v1/inbox", "/api/v2/me/inbox?waiting_on=anyone"),
		)
	})
}

func TestNothingReadsACopyThatGoesInASearch(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(answeredProject) []copiedRead {
		return slices.Concat(
			readsNow(fromFacts, "/api/v1/search?limit=50&q="+wordOfEveryAnswer, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer,
				"/api/v2/search-results?kind=ask&limit=50&q="+wordOfEveryAnswer),
			readsInThePast(fromEvents, "/api/v1/search/results?kind=ask&limit=50&q="+wordOfEveryAnswer),
		)
	})
}

func TestNothingReadsACopyThatGoesInTheOpenQuestions(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		bySession, ofProject := "/api/v1/asks/open?author_session="+askingInBothProjects, "/api/v1/asks/open?project="+of.Key
		return slices.Concat(
			readsNow(fromFacts, bySession, ofProject, "/api/v2/asks?state=open&project="+of.Key),
			readsInThePast(fromFacts, bySession, ofProject),
		)
	})
}

func TestNothingReadsACopyThatGoesInTheAnswers(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		return slices.Concat(
			readsNow(fromFacts, "/api/v1/me/answers?limit=200", "/api/v2/me/answers?limit=200", "/api/v1/me/agreements?limit=200",
				"/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v2/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
			readsInThePast(fromEvents, "/api/v1/agents/"+askingInBothProjects+"/answers", "/api/v1/agents/"+of.session+"/answers"),
		)
	})
}

func TestNothingReadsACopyThatGoesInTheFollowers(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		followed := of.marks[2]
		sessions := "?id=" + followsInTheGraphAlone + "&id=" + followsInTheTableAlone
		edges := "/references?from=" + url.QueryEscape("dispatch://"+of.Issue+"/ask/"+followed)
		return slices.Concat(
			readsNow(fromFacts, "/api/v1/asks/"+followed+"/followers", "/api/v1/agents/known"+sessions, "/api/v2/known-sessions"+sessions,
				"/api/v1/agents/"+followsInTheGraphAlone+"/answers", "/api/v2/agents/"+followsInTheGraphAlone+"/answers",
				"/api/v1"+edges, "/api/v2"+edges),
			readsInThePast(fromEvents, "/api/v1/agents/"+followsInTheGraphAlone+"/answers"),
		)
	})
}

func TestNothingReadsACopyThatGoesInTheEvents(t *testing.T) {
	t.Parallel()
	requireNothingReadsTheCopies(t, func(of answeredProject) []copiedRead {
		issue, spec := "/issues/"+of.Issue+"/events", "/artifacts/"+of.Document+"/events"
		return slices.Concat(
			readsNow(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v2"+issue+"?limit=200", "/api/v1"+spec, "/api/v2"+spec,
				"/api/v1/events/log?after=0", "/api/v2/events?limit=100"),
			readsInThePast(fromEvents, "/api/v1"+issue+"?limit=200", "/api/v1"+spec, "/api/v1/events/log?after=0"),
		)
	})
}
