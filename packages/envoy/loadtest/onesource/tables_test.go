package onesource_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/loadtest/onesource"
)

const (
	keptShort = "00000000-0000-4000-8000-0000000000f1"
	shortRows = `delete from going_requests; delete from graph_nodes where id = '` + keptShort + `';
		insert into going_requests (id, author, project, words, created_at, ends_at, card_person) values ('` + keptShort + `', '{"kind": "session", "id": "s", "owner": "Owner@one.example"}', 'ONE', 'a-planted-word', '2026-01-01', '2026-01-02', 'owner@one.example');
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key) values
			('interaction', '` + keptShort + `', 'interaction', 'project', 'live', '{"source": "going_requests", "words": "a-planted-word", "ends_at": "2026-01-02T00:00:00.000Z"}', '2026-01-01', '{"kind": "session", "id": "s", "owner": "Owner@one.example"}', 0, 'ONE');`
)

func TestTheTablesAreComparedBeforeAndAfterAMigrationAndWithTheGraph(t *testing.T) {
	t.Parallel()
	const (
		moved   = "a column of a row is another one after the migration"
		against = "a column of a row says something else than the graph"
		unseen  = "the migration deletes values that nobody compares"
		lost    = "a value of a deleted column is not in the graph"
		made    = "alter table asks rename column created_at to gone"
		again   = "alter table asks rename column gone to created_at"
	)
	s := withRows(t)
	for _, c := range []struct {
		change, back string
		want         []string
		named        []string
	}{
		{"alter table comments add column more text default 'a-planted-word'", "alter table comments drop column more", nil, nil},
		{"alter table asks drop column urgency", "alter table asks add column urgency text not null default 'planted'", []string{unseen}, []string{`"column":"urgency","compared":"nothing","rows_with_a_value":2`}},
		{"alter table asks drop column urgency, add column another text", "alter table asks drop column another, add column urgency text", []string{unseen}, nil},
		{"alter table asks drop column urgency", "alter table asks add column urgency text not null default 'planted'", nil, []string{`"column":"urgency","compared":"nothing","rows_with_a_value":0`}},
		{"alter table going_request_posts rename to other_posts", "alter table other_posts rename to going_request_posts", []string{unseen}, []string{`"table":"going_request_posts"`}},
		{made, again, nil, []string{`"column":"created_at","compared":"its values from before the migration, with the graph"`}},
		{made + `; update graph_nodes set made_at = made_at + interval '1 microsecond' where id = '` + keptAsk + `'`, again, []string{lost}, []string{keptAsk, `"field":"created_at"`}},
		{made + `; update graph_nodes set made_at = made_at + interval '1 microsecond' where id = '` + openAsk + `'`, again, nil, nil},
		{"delete from graph_tuples where kind = 'answer_act'", "", nil, nil},
		{`update comments set body = 'planted' where id = '` + otherComment + `'`, "", []string{moved}, []string{otherComment, `"body"`}},
		{`update asks set state = 'open', answer = null where id = '` + keptAsk + `'`, "", []string{moved, against}, []string{keptAsk, `"state"`}},
		{`update asks set state = 'open', resolution = null where id = '` + openAsk + `'`, "", []string{against}, []string{openAsk, `"state"`}},
		{`delete from going_runs`, "", []string{moved}, []string{keptRun, `"(no row)"`}},
		{`update going_runs set author_login = 'another'`, "", []string{moved, against}, []string{keptRun, `"author_login"`, `"author"`}},
		{`update going_runs set project_key = 'TWO'`, "", []string{moved, against}, []string{keptRun, `"project_key"`, `"project"`}},
		{`update graph_nodes set project_key = 'TWO' where id = '` + keptRun + `'`, "", []string{against}, []string{keptRun, `"project"`}},
		{`delete from graph_nodes where id = '` + keptRun + `'`, "", []string{against}, []string{keptRun, `"node"`}},
		{`update going_requests set author = '{"kind": "session", "id": "another"}'`, "", []string{moved, against}, []string{keptShort, `"author"`}},
		{`update going_requests set project = 'TWO'`, "", []string{moved, against}, []string{keptShort, `"project"`}},
		{`update going_requests set words = 'planted'`, "", []string{moved, against}, []string{keptShort, `"words"`}},
		{`update going_requests set ends_at = ends_at + interval '1 microsecond'`, "", []string{moved, against}, []string{keptShort, `"ends_at"`}},
		{`update going_requests set created_at = created_at + interval '1 microsecond'`, "", []string{moved, against}, []string{keptShort, `"created_at"`}},
		{`update going_requests set card_person = null`, "", []string{moved, against}, []string{keptShort, `"card_person"`}},
		{"alter table going_requests rename column words to other; alter table ask_followers rename to followers_gone; alter table asks rename column answer to gone", "alter table going_requests rename column other to words; alter table followers_gone rename to ask_followers; alter table asks rename column gone to answer", nil, nil},
	} {
		mustExec(t, s.conn, noRows+keptRows+shortRows)
		var log bytes.Buffer
		saver := *s.Saver
		saver.Later = []string{"answer.act"}
		k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: onesource.NewLog(&log, time.Now)}, Saver: saver, Builds: []onesource.Build{"older", "head"}, ShortAnswers: 3}
		wrong, err := onesource.TablesOf(context.Background(), k, []string{openAsk}, func() { mustExec(t, s.conn, c.change) })
		if err != nil {
			t.Fatalf("%s: %v", c.change, err)
		}
		if c.back != "" {
			mustExec(t, s.conn, c.back)
		}
		var got []string
		for _, one := range wrong {
			got = append(got, string(one))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q; want %q\n%s", c.change, got, c.want, log.String())
		}
		for _, word := range c.named {
			if !strings.Contains(log.String(), word) {
				t.Errorf("%s: the log does not name %s: %s", c.change, word, log.String())
			}
		}
		if controls := strings.Count(log.String(), `"as_wanted":true`); controls != 4 && (len(c.want) == 0 || controls != 3) || strings.Contains(log.String(), `"as_wanted":false`) {
			t.Errorf("%s: %d of the 4 controls are as wanted: %s", c.change, controls, log.String())
		}
		if strings.Contains(log.String(), "planted") {
			t.Errorf("%s: the log holds a text of a row: %s", c.change, log.String())
		}
	}
}

func TestARunWithoutShortAnswersSaysThatAnotherRunComparesTheirColumns(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	mustExec(t, s.conn, shortRows)
	var log bytes.Buffer
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: onesource.NewLog(&log, time.Now)}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
	wrong, err := onesource.TablesOf(context.Background(), k, nil, func() {
		mustExec(t, s.conn, "alter table going_requests rename column words to other; alter table going_requests rename column author to another; alter table going_events rename to other_events")
	})
	if err != nil || len(wrong) != 0 || strings.Count(log.String(), `"compared":"nothing in this run: a run with -short-answers compares it"`) != 7 {
		t.Errorf("%q, %v; want no fault, and a word for each of the 7 columns:\n%s", wrong, err, log.String())
	}
}

func TestAControlThatCannotShowAChangeIsAFault(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
	const unseen, noRow = onesource.Word("the comparison of the table does not name the row that the control changed, and it alone"), onesource.Word("no row is there for the control")
	for _, c := range []struct {
		name, before, change string
		want                 []onesource.Word
	}{
		{"the column that the control changes goes", "select 1", "alter table comments rename column author to another", []onesource.Word{unseen}},
		{"no row is in any of the three tables", "alter table comments rename column another to author;" + noRows, "select 1", []onesource.Word{noRow, noRow, noRow}},
	} {
		mustExec(t, s.conn, c.before)
		if got, err := onesource.TablesOf(context.Background(), k, nil, func() { mustExec(t, s.conn, c.change) }); err != nil || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestARowThatGoesBeforeItIsSavedIsAFault(t *testing.T) {
	t.Parallel()
	s := withRows(t)
	for change, want := range map[string][]onesource.Word{
		`delete from going_runs`: {"rows of the copy went before they were saved"},
		`insert into comments (id, author, body, issue_key) values (gen_random_uuid(), '{}', '', 'ONE-1')`: nil,
	} {
		mustExec(t, s.conn, noRows+keptRows)
		k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver}
		if got, err := onesource.WentEarly(context.Background(), k, func() { mustExec(t, s.conn, change) }); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s: %q, %v; want %q", change, got, err, want)
		}
	}
}

func TestAnAnswerThatWasGivenBesideTheMigrationHasToBeInTheRowAndInTheGraph(t *testing.T) {
	t.Parallel()
	const (
		path   = "/api/v1/asks/" + keptAsk
		lost   = "an answer that was given beside the migration is not kept"
		one    = `update graph_tuples set to_id = '["a"]' where kind = 'selected';`
		noAct  = `delete from graph_tuples where kind = 'answer_act';`
		noNode = `delete from graph_nodes where id = '` + keptAsk + `';`
	)
	s := withRows(t)
	shown := strings.Replace(s.answers[path], `["b", "a"]`, `["a"]`, 1)
	if shown == s.answers[path] {
		t.Fatal("the answer that the server shows has another form")
	}
	by := func(selected string, agent bool) map[string]onesource.Given {
		return map[string]onesource.Given{keptAsk: {Selected: selected, Agent: agent}}
	}
	for name, c := range map[string]struct {
		given         map[string]onesource.Given
		shown, change string
		later         []string
		kept          bool
	}{
		"it is kept":                      {by("a", true), shown, one, nil, true},
		"the graph has another one":       {by("a", true), shown, "", nil, false},
		"the row has another one":         {by("a", true), s.answers[path], one, nil, false},
		"both have another one":           {by("c", true), shown, one, nil, false},
		"a person gave it":                {by("a", false), shown, one, nil, false},
		"the graph lacks the act":         {by("a", true), shown, one + noAct, nil, false},
		"the graph has no act yet":        {by("a", true), shown, one + noAct, []string{"answer.act"}, true},
		"the row lacks the act":           {by("a", true), strings.Replace(shown, `"act"`, `"other"`, 1), one, []string{"answer.act"}, false},
		"the graph has no node":           {by("a", true), shown, one + noNode, nil, false},
		"no question was answered at all": {nil, shown, one, nil, false},
	} {
		mustExec(t, s.conn, noRows+keptRows+c.change)
		s.answers[path] = c.shown
		k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver}
		k.Saver.Later = c.later
		wrong, err := onesource.WrongAnswers(context.Background(), k, c.given)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if want := !c.kept; slices.Contains(wrong, onesource.Word(lost)) != want {
			t.Errorf("%s: %q", name, wrong)
		}
	}
}

func TestAnActHasToMeetTheMigrationToGoWellAndNotToWait(t *testing.T) {
	t.Parallel()
	began := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ended := began.Add(time.Minute)
	act := func(after, took time.Duration, err error) onesource.Act {
		return onesource.Act{Name: "an act", Began: began.Add(after), Took: took, Err: err}
	}
	good, slow := act(time.Second, time.Second, nil), act(time.Second, 3*time.Second, nil)
	for name, c := range map[string]struct {
		acts []onesource.Act
		want []onesource.Word
	}{
		"well":             {[]onesource.Act{good}, nil},
		"before the start": {[]onesource.Act{act(-time.Minute, time.Second, nil)}, []onesource.Word{"an act through the older build never met the migration"}},
		"one failed":       {[]onesource.Act{good, act(time.Second, time.Second, onesource.Refuse("no"))}, []onesource.Word{"an act through the older build failed"}},
		"one waited":       {[]onesource.Act{good, slow}, []onesource.Word{"an act through the older build waited for longer than it may"}},
	} {
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&bytes.Buffer{}, time.Now)}, Longest: 2 * time.Second}
		if got := onesource.WrongActs(k, c.acts, began, ended); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q; want %q", name, got, c.want)
		}
	}
}

func TestAFactThatTheProgramDoesNotCompareIsNoLaterFact(t *testing.T) {
	t.Parallel()
	k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&bytes.Buffer{}, time.Now)}, Builds: []onesource.Build{"older", "head"}}
	k.Saver.Later = []string{"answer.acts"}
	if err := k.Run(t.Context()); err == nil || !strings.Contains(err.Error(), "-later-fact names no fact") {
		t.Errorf("a fact with another name gives %v", err)
	}
}

func TestNoServerCleansWhileTheProgramHoldsTheLeaseAndOneThatDoesAlreadyEndsTheRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := withRows(t)
	k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: s.Log}, Saver: *s.Saver}
	free, err := onesource.HoldTheCleaning(ctx, k)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := onesource.HoldTheCleaning(ctx, k); err == nil || !strings.Contains(err.Error(), "cleans this database already") {
		t.Errorf("a second hold gives %v", err)
	}
	free()
	for range 100 {
		if free, err = onesource.HoldTheCleaning(ctx, k); err == nil {
			free()
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Errorf("after the end of the hold: %v", err)
}

func TestAReadIsSentAgainOnlyWhereTheMomentExplainsItsFailure(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		answers []int
		asked   int
		says    string
	}{
		{[]int{200}, 1, ""}, {[]int{503, 429, 500, 200}, 4, ""}, {[]int{404, 200}, 1, "HTTP 404"}, {[]int{500, 500, 500, 500, 500, 500, 200}, 6, "HTTP 500"},
	} {
		synctest.Test(t, func(t *testing.T) {
			asked := 0
			client := &onesource.Client{Base: "http://a-server", Agent: "token", HTTP: &http.Client{Transport: answering(func(*http.Request) *http.Response {
				recorder := httptest.NewRecorder()
				recorder.WriteHeader(c.answers[asked])
				asked++
				return recorder.Result()
			})}}
			_, err := client.Again(t.Context(), onesource.Call{Method: http.MethodGet, Path: "/"})
			if asked != c.asked || (err == nil) != (c.says == "") || err != nil && !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v: asked %d times, %v; want %d times and %q", c.answers, asked, err, c.asked, c.says)
			}
		})
	}
}

type answering func(*http.Request) *http.Response

func (a answering) RoundTrip(r *http.Request) (*http.Response, error) { return a(r), nil }
