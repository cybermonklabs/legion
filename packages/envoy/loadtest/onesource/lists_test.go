package onesource_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
	"github.com/sjawhar/envoy/loadtest/signin"
)

func connected(t *testing.T) *pgx.Conn {
	t.Helper()
	return connectedTo(t, storetest.Open(t))
}

func connectedTo(t *testing.T, database *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(context.Background(), database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

func TestTheItemsOfAListStandAtTheirPlacesByRows(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	const made = `select 'item-' || n as id, '' as who, %s::bigint as rows from generate_series(1, %d) n`
	for _, c := range []struct {
		name, ranked string
		want         []string
	}{
		{"many items", fmt.Sprintf(made, "n", 200), []string{"#1 item-200", "#2 item-199", "#20 item-181", "#100 item-101"}},
		{"few items stand at one place once", fmt.Sprintf(made, "n", 3), []string{"#1 item-3", "#2 item-2"}},
		{"an item with no row is none", fmt.Sprintf(made, "greatest(0, n - 98)", 100), []string{"#1 item-100"}},
	} {
		targets, err := onesource.List{Name: "a list", Ranked: c.ranked}.Pick(context.Background(), conn, nil, onesource.Times{})
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		var got []string
		for i, target := range targets {
			got = append(got, target.Place+" "+target.ID)
			if target.Largest != (i == 0) {
				t.Errorf("%s: %s counts as the largest: %v", c.name, target.Place, target.Largest)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v; want %v", c.name, got, c.want)
		}
	}
	if _, err := (onesource.List{Name: "a list", Ranked: fmt.Sprintf(made, "0", 5)}).Pick(context.Background(), conn, nil, onesource.Times{}); err == nil {
		t.Error("a list with no row was picked from")
	}
}

func TestAListThatOnlyTheServerCanCountIsRankedByItsAnswers(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows := map[string]int{"one": 3, "two": 9, "three": 0}[r.URL.Query().Get("of")]
		_ = json.NewEncoder(w).Encode(map[string]any{"items": make([]int, rows), "total": 1})
	}))
	defer server.Close()
	list := onesource.List{
		Name: "a list", Counted: true, Rows: "items", Ranked: `select '' as id, unnest(array['one', 'two', 'three']) as who, 0::bigint as rows`,
		Request: func(t onesource.Target, _ onesource.Times) onesource.Call {
			return onesource.Call{Method: http.MethodGet, Path: "/?of=" + t.Who, Person: "somebody"}
		},
	}
	targets, err := list.Pick(context.Background(), conn, onesource.NewClient(server.URL, "", &signin.People{}), onesource.Times{})
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0].Who != "two" {
		t.Errorf("%d items, the first with the most rows: %v", len(targets), len(targets) > 0 && targets[0].Who == "two")
	}
}

func TestTheOpenQuestionsAreRankedByThoseThatWereOpenThen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	newest := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	mustExec(t, conn, `create temp table asks (project_key text, author jsonb, state text, created_at timestamptz, answer jsonb, resolution jsonb)`)
	for _, ask := range []struct {
		project         string
		created, closed int
		how             string
	}{{"OLD", 20, 10, "answer"}, {"OLD", 20, 10, "resolution"}, {"OLD", 1, 0, ""}, {"NEW", 5, 0, ""}, {"NEW", 5, 0, ""}, {"GONE", 40, 30, "answer"}, {"GONE", 40, 30, "answer"}, {"GONE", 40, 30, "answer"}} {
		closing, state := map[string]any{"answer": nil, "resolution": nil}, "open"
		if ask.how != "" {
			closing[ask.how], state = map[string]any{"at": newest.AddDate(0, 0, -ask.closed)}, "closed"
		}
		mustExec(t, conn, `insert into pg_temp.asks values ($1, jsonb_build_object('kind', 'session', 'id', $1::text), $2, $3, $4, $5)`, ask.project, state, newest.AddDate(0, 0, -ask.created), closing["answer"], closing["resolution"])
	}
	for _, list := range onesource.Lists("somebody") {
		want := map[bool]string{true: "OLD", false: "NEW"}[strings.HasSuffix(string(list.Name), " 14 days ago")]
		if !strings.HasPrefix(string(list.Name), "the open questions") || strings.HasSuffix(string(list.Name), " 45 days ago") {
			continue
		}
		targets, err := list.Pick(ctx, conn, nil, onesource.Times{Newest: newest})
		if err != nil || len(targets) == 0 || targets[0].ID != want {
			t.Errorf("%s: %d items, %v; want %s to be the largest", list.Name, len(targets), err, want)
		}
	}
}

func TestTheAnswersOfAnAgentAreRankedByWhatWasDeliveredToIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	conn := connected(t)
	now := time.Now()
	mustExec(t, conn, `drop view if exists public.event_delivery cascade; create temp table held (type text, actor jsonb, payload jsonb, created_at timestamptz, published_destinations text[])`)
	for _, event := range []struct {
		kind, by, of string
		ago          time.Duration
		topics       []string
	}{
		{"comment.created", "user", "1", time.Hour, []string{"notifications.agent.more", "notifications.agent.fewer", "notifications.dispatch.issue.X-1.comment.created"}},
		{"comment.created", "user", "1", time.Hour, []string{"notifications.agent.fewer"}},
		{"ask.answered", "user", "2", time.Hour, []string{"notifications.agent.more"}},
		{"ask.answered", "user", "3", 90 * time.Hour, []string{"notifications.agent.old"}},
		{"ask.answered", "user", "4", 90 * time.Hour, []string{"notifications.agent.old"}},
		{"ask.answered", "user", "5", 90 * time.Hour, []string{"notifications.agent.old"}},
		{"comment.created", "session", "6", time.Hour, []string{"notifications.agent.by-agents"}},
		{"comment.created", "session", "7", time.Hour, []string{"notifications.agent.by-agents"}},
		{"comment.created", "session", "8", time.Hour, []string{"notifications.agent.by-agents"}},
	} {
		mustExec(t, conn, `insert into pg_temp.held values ($1, jsonb_build_object('kind', $2::text), jsonb_build_object('id', $3::text), $4, $5)`, event.kind, event.by, event.of, now.Add(-event.ago), event.topics)
	}
	lists := onesource.Lists("somebody")
	list := lists[slices.IndexFunc(lists, func(l onesource.List) bool { return l.Name == "an agent's answers" })]
	for _, c := range []struct{ name, sql string }{
		{"a build whose events hold no delivery", `create table public.event_delivery as select * from pg_temp.held; create temp table events as select type, actor, payload, created_at from pg_temp.held`},
		{"a build from before the view", `drop table public.event_delivery, pg_temp.events; alter table pg_temp.held rename to events`},
	} {
		mustExec(t, conn, c.sql)
		targets, err := list.Pick(ctx, conn, nil, onesource.Times{Newest: now, Since: now.Add(-72 * time.Hour)})
		if err != nil || len(targets) == 0 || targets[0].ID != "more" {
			t.Errorf("%s: %d items, %v; want the session with two delivered items first", c.name, len(targets), err)
		}
		if slices.ContainsFunc(targets, func(t onesource.Target) bool { return t.ID == "old" || t.ID == "by-agents" }) {
			t.Errorf("%s: a session is ranked by what its list leaves out", c.name)
		}
		if sessions, err := onesource.WithAnswers(ctx, conn, onesource.Times{Newest: now, Since: now.Add(-72 * time.Hour)}); err != nil || !slices.Equal(sessions, []string{"more", "fewer"}) {
			t.Errorf("%s: the sessions with answers are %q, %v; want the two that got one of a person, the one with two items first", c.name, sessions, err)
		}
	}
}

func TestEachRankingOfTheCheckRunsOnTheTablesThatTheOriginalBuildHas(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	for _, list := range onesource.Lists("somebody") {
		if list.Name == "the stream of a short answer" {
			continue
		}
		targets, err := list.Pick(context.Background(), conn, nil, onesource.Times{Since: time.Now(), Newest: time.Now()})
		if err == nil && len(targets) == 1 && targets[0].Place == "0 of 100 seen nowhere else" {
			continue
		}
		if err == nil || !strings.HasPrefix(err.Error(), "no row for") {
			t.Errorf("%s: %v; want an empty database to give no row", list.Name, err)
		}
	}
}

func oneRowEach(t *testing.T, none func(*http.Request) bool) *httptest.Server {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rows := `[{}]`
		if none(r) {
			rows = `[]`
		}
		for _, object := range []string{"/v2/", "/me/answers", "/people/", "/agents/", "/asks/open"} {
			if strings.Contains(r.URL.Path, object) {
				rows = fmt.Sprintf(`{"items": %[1]s, "rows": %[1]s, "asks": %[1]s}`, rows)
				break
			}
		}
		_, _ = io.WriteString(w, rows)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestOnlyATrialLeavesOutAListWithoutARow(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `set session_replication_role = replica;
		insert into people (email) values ('reader@example.invalid');
		insert into comments (author, body, artifact_id) values ('{"kind": "user", "id": "reader@example.invalid"}', 'x', gen_random_uuid())`)
	server := oneRowEach(t, func(*http.Request) bool { return false })
	for lacking, want := range map[bool]string{false: "no row for the questions of an issue", true: "no open issue for the writes"} {
		var log bytes.Buffer
		station := &onesource.Station{Log: onesource.NewLog(&log, time.Now), Now: time.Now, Lacking: lacking}
		err := onesource.ChooseOn(t.Context(), station, conn, onesource.NewClient(server.URL, "", &signin.People{}))
		if fmt.Sprint(err) != want || strings.Contains(log.String(), `"this copy has no row for a list, so the trial leaves it out","list":"the questions of a document"`) != lacking {
			t.Errorf("a trial %v: %v, want %q; the log says %s", lacking, err, want, log.String())
		}
	}
}

func TestATrialLeavesOutAListWhoseLargestItemShowsNothing(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `set session_replication_role = replica;
		insert into people (email) values ('reader@example.invalid');
		insert into comments (author, body, artifact_id) values ('{"kind": "user", "id": "reader@example.invalid"}', 'x', gen_random_uuid());
		insert into asks (issue_key, project_key, author, question, created_at)
			select 'BAR-1', 'BAR', '{"kind": "session", "id": "s"}', 'x', now() - age from unnest(array['60 days', '0 days']::interval[]) age`)
	server := oneRowEach(t, func(r *http.Request) bool { return r.URL.Query().Has("as_of") })
	var log bytes.Buffer
	station := &onesource.Station{Log: onesource.NewLog(&log, time.Now), Now: time.Now, Lacking: true}
	err := onesource.ChooseOn(t.Context(), station, conn, onesource.NewClient(server.URL, "", &signin.People{}))
	if fmt.Sprint(err) != "no open issue for the writes" {
		t.Fatal(err)
	}
	for list, want := range map[string]bool{"the open questions of a project": false, "the open questions of a project, 14 days ago": true} {
		if strings.Contains(log.String(), `"list":"`+list+`"`) != want {
			t.Errorf("%s is left out: want %v; the log says %s", list, want, log.String())
		}
	}
}

func TestASessionOfTheRosterIsNoneThatIsSeenNowhereElse(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	mustExec(t, conn, `set session_replication_role = replica;
		insert into ask_followers (ask_id, session_id, since) values (gen_random_uuid(), 'unseen', now()), (gen_random_uuid(), 'listed', now());
		insert into route_roster (answered, sessions, sent_at, expires_at) values (true, '[{"session_id": "another"}, {"session_id": "listed"}]', now(), now())`)
	for _, list := range onesource.Lists("somebody") {
		if list.Name != "the known sessions" {
			continue
		}
		targets, err := list.Pick(context.Background(), conn, nil, onesource.Times{})
		if err != nil || len(targets) != 1 || targets[0].Place != "1 of 100 seen nowhere else" {
			t.Errorf("picked %+v, %v; want the one session that only a follow knows", targets, err)
		}
	}
}

func TestTheTimesCountBackFromTheNewestAnswer(t *testing.T) {
	t.Parallel()
	conn := connected(t)
	now := time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)
	mustExec(t, conn, `create temp table asks (answer jsonb, created_at timestamptz)`)
	for _, c := range []struct {
		name          string
		stay          time.Duration
		answered      time.Time
		newest, since time.Time
	}{
		{"a copy of yesterday", onesource.AnswersStay, now.Add(-24 * time.Hour), now.Add(-24 * time.Hour), now.Add(-96 * time.Hour)},
		{"an answer of tomorrow", onesource.AnswersStay, now.Add(24 * time.Hour), now, now.Add(-72 * time.Hour)},
		{"a copy of last week", onesource.AnswersStay, now.Add(-7 * 24 * time.Hour), now.Add(-7 * 24 * time.Hour), now.Add(-138 * time.Hour)},
		{"a copy of last week, for a run that measures its lists within 14 hours", 14 * time.Hour, now.Add(-137 * time.Hour), now.Add(-137 * time.Hour), now.Add(-153 * time.Hour)},
	} {
		mustExec(t, conn, `truncate pg_temp.asks`)
		mustExec(t, conn, `insert into pg_temp.asks values (jsonb_build_object('at', $1::timestamptz), $1::timestamptz - interval '9 days'), (null, $1::timestamptz - interval '8 days')`, c.answered)
		times, err := onesource.ReadTimes(context.Background(), conn, now, c.stay)
		if err != nil {
			t.Fatal(err)
		}
		if !times.Newest.Equal(c.newest) || !times.Since.Equal(c.since) {
			t.Errorf("%s: %v and %v; want %v and %v", c.name, times.Newest, times.Since, c.newest, c.since)
		}
	}
}

func TestAListThatGoesByAgeTellsItsRows(t *testing.T) {
	t.Parallel()
	said := map[onesource.Word]string{
		"an agent's answers": `{"items": [{"id": "0197c5a4-1111-7abc-8def-0123456789ab", "at": "2027-01-02T00:00:00Z", "text": "a-planted-word"}, {"id": "short", "at": "2027-01-02T00:00:01Z"}]}`,
		"the priorities":     `{"items": [{"work": {"closed_last_7_days": 3}}, {"work": {"closed_last_7_days": 4}}]}`,
	}
	for _, list := range slices.Concat(onesource.Lists("somebody"), onesource.Others("somebody")) {
		body, tells := said[list.Name]
		if (list.Tell != nil) != tells {
			t.Errorf("%s tells its rows: %v", list.Name, !tells)
		}
		if !tells {
			continue
		}
		var item onesource.Item
		if err := list.Tell([]byte(body), &item); err != nil {
			t.Fatal(err)
		}
		if list.Name == "the priorities" && (item.Aged == nil || *item.Aged != 7) || list.Name != "the priorities" && !slices.Equal(item.IDs, []string{"456789ab@" + strconv.FormatInt(time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC).Unix(), 36), "short@" + strconv.FormatInt(time.Date(2027, 1, 2, 0, 0, 1, 0, time.UTC).Unix(), 36)}) {
			t.Errorf("%s tells %+v", list.Name, item)
		}
		for _, other := range []string{`[]`, `{"items": [{"work": 1, "at": 2}]}`} {
			if err := list.Tell([]byte(other), &item); err == nil || strings.Contains(err.Error(), "planted") {
				t.Errorf("%s takes %s: %v", list.Name, other, err)
			}
		}
	}
}

func answersList(t *testing.T) onesource.List {
	t.Helper()
	lists := onesource.Lists("somebody")
	return lists[slices.IndexFunc(lists, func(l onesource.List) bool { return l.Name == "an agent's answers" })]
}

func TestACopyThatWasReadyLongAfterItsNewestAnswerStillGivesAnswers(t *testing.T) {
	t.Parallel()
	ctx, conn := context.Background(), connected(t)
	ready := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)
	newest, begins := ready.Add(-30*time.Hour), ready.Add(3*time.Hour)
	mustExec(t, conn, `create temp table asks (answer jsonb, created_at timestamptz)`)
	mustExec(t, conn, `insert into pg_temp.asks values (jsonb_build_object('at', $1::timestamptz), $1)`, newest)
	mustExec(t, conn, `create temp table events (type text, actor jsonb, payload jsonb, created_at timestamptz, published_destinations text[])`)
	mustExec(t, conn, `insert into pg_temp.events values ('ask.answered', '{"kind": "user"}', '{"id": "1"}', $1, '{notifications.agent.one}')`, newest)
	times, err := onesource.ReadTimes(ctx, conn, begins, onesource.AnswersStay)
	if err != nil {
		t.Fatal(err)
	}
	list := answersList(t)
	if why := list.Without(times, begins); why != "" {
		t.Errorf("the list has no comparison: %s", why)
	}
	if targets, err := list.Pick(ctx, conn, nil, times); err != nil || len(targets) != 1 || targets[0].ID != "one" {
		t.Errorf("found %+v, %v; want the agent that had the newest answer", targets, err)
	}
	mustExec(t, conn, `insert into pg_temp.events select 'comment.created', '{"kind": "user"}', jsonb_build_object('id', n), $1, array['notifications.agent.many'] from generate_series(1, 3) n`, newest)
	mustExec(t, conn, `insert into pg_temp.events select 'comment.created', '{"kind": "user"}', jsonb_build_object('id', n), $1, array['notifications.agent.s' || n] from generate_series(1, 250) n`, newest)
	if sessions, err := onesource.WithAnswers(ctx, conn, times); err != nil || len(sessions) != 200 || sessions[0] != "many" {
		t.Errorf("%d sessions, %v; want 200 with the one first that has the most answers", len(sessions), err)
	}
	if why := list.Without(times, begins.Add(60*time.Hour)); why != "" {
		t.Errorf("60 hours later the list has no comparison: %s", why)
	}
}

func TestAListWithoutEnoughAnswersOrWithTooOldAStartHasNoComparison(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name          string
		newest, since time.Duration
		want          onesource.Word
	}{
		{"enough", 30 * time.Hour, 102 * time.Hour, ""},
		{"just enough", 30 * time.Hour, 42 * time.Hour, ""},
		{"a minute too few", 30 * time.Hour, 42*time.Hour - time.Minute, "fewer than 12 hours of the copy's answers lie after its start"},
		{"made-up rows of last month", 720 * time.Hour, 138 * time.Hour, "fewer than 12 hours of the copy's answers lie after its start"},
		{"a start that the server still takes", 60 * time.Hour, 167 * time.Hour, ""},
		{"a start that it soon refuses", 60 * time.Hour, 167*time.Hour + time.Minute, "its start is so long ago that the server refuses it"},
	} {
		times := onesource.Times{Newest: now.Add(-c.newest), Since: now.Add(-c.since)}
		if got := answersList(t).Without(times, now); got != c.want {
			t.Errorf("%s: %q; want %q", c.name, got, c.want)
		}
		for _, list := range onesource.Lists("somebody") {
			if why := list.Without(times, now); why != "" && list.Name != "an agent's answers" {
				t.Errorf("%s: %s has no comparison: %s", c.name, list.Name, why)
			}
		}
	}
}

func TestAListWithoutAComparisonIsNamedAndNotMeasured(t *testing.T) {
	t.Parallel()
	now, old := time.Date(2027, 1, 13, 12, 0, 0, 0, time.UTC), answersList(t)
	fine := onesource.Times{Newest: now.Add(-30 * time.Hour), Since: now.Add(-102 * time.Hour)}
	refused := onesource.Times{Newest: now.Add(-30 * time.Hour), Since: now.Add(-168 * time.Hour)}
	left := []onesource.Item{{Subject: string(old.Name), None: "its start is so long ago that the server refuses it"}}
	every := onesource.Lists("somebody")
	var all []onesource.Asked
	for _, list := range every {
		all = append(all, onesource.Asked{List: list, Target: onesource.Target{ID: "one"}})
	}
	for name, c := range map[string]struct {
		times   onesource.Times
		only    []onesource.Word
		lists   int
		without []onesource.Item
	}{
		"each list has one":           {fine, nil, len(every), nil},
		"one has none":                {refused, nil, len(every) - 1, left},
		"some lists alone are wanted": {refused, []onesource.Word{old.Name, "another"}, len(every) - 1, nil},
	} {
		can, without := onesource.Parted("somebody", c.times, now)
		if len(can) != c.lists || len(c.only) == 0 && !reflect.DeepEqual(without, c.without) || slices.ContainsFunc(can, func(l onesource.List) bool { return l.Name == old.Name }) != (c.lists == len(every)) {
			t.Errorf("%s: %d lists to choose for, and without a comparison %+v; want %d and %+v", name, len(can), without, c.lists, c.without)
		}
		station := &onesource.Station{Now: func() time.Time { return now }}
		onesource.ChooseAt(station, "somebody", c.times, all)
		asked, without := onesource.Comparable(station, c.only...)
		if len(asked) != c.lists || !reflect.DeepEqual(without, c.without) || slices.ContainsFunc(asked, func(one onesource.Asked) bool { return one.List.Name == old.Name }) != (c.lists == len(every)) {
			t.Errorf("%s: %d lists are measured, and %+v named; want %d and %+v", name, len(asked), without, c.lists, c.without)
		}
	}
}

func TestTheRowsOfAnAnswerAreCounted(t *testing.T) {
	t.Parallel()
	list := func(rows string) onesource.List {
		for _, l := range onesource.Lists("") {
			if l.Rows == rows {
				return l
			}
		}
		return onesource.List{}
	}
	for _, c := range []struct {
		rows, body string
		want       int64
	}{
		{"", `[1, 2, 3]`, 3},
		{"items", `{"items": [1, 2], "total": 7}`, 2},
		{"rows", `{"rows": []}`, 0},
		{"asks items", `{"asks": [1, 2, 3]}`, 3},
		{"asks items", `{"items": [1, 2], "asks_open": 7}`, 2},
		{"frames", "id: 1\nevent: step\ndata: x\n\nevent: step\ndata: event: no\n\n: beat\n\nevent: ended\ndata: x\n\n", 3},
		{"frames", "event: step\ndata: x\n\nevent: ended\ndata: x\n\n", 2},
	} {
		if got, err := list(c.rows).RowsIn([]byte(c.body)); err != nil || got != c.want {
			t.Errorf("%q in %q: %d, %v; want %d", c.rows, c.body, got, err, c.want)
		}
	}
	for _, body := range []string{`{"other": [1]}`, `{"items": "the-secret"}`, `[1]`, `the-secret`} {
		if _, err := list("items").RowsIn([]byte(body)); err == nil || strings.Contains(err.Error(), "the-secret") {
			t.Errorf("%q: %v; want a refusal that quotes no answer", body, err)
		}
	}
}
