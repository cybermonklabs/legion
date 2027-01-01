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
	itsParts = `delete from going_events;
		insert into going_events (request_id, sequence, name, data, created_at) values ('` + keptShort + `', 1, 'text', '{"text": "a planted word"}', '2026-01-01 00:00:01');
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted) values
			('interaction', '` + keptShort + `', 'frame', 'value', '{"sequence": 1, "name": "text", "data": {"text": "a planted word"}}', '2026-01-01 00:00:01', '{}', 0, true);`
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
	s.Marks.Names = onesource.NamesOf()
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
		{`update graph_nodes set state = 'gone' where id = '` + keptComment + `'`, "", []string{against}, []string{keptComment, `"node"`}},
		{`update graph_nodes set attributes = attributes || '{"source": "going_requests"}' where id = '` + keptRun + `'`, "", []string{against}, []string{keptRun, `"node"`}},
		{`update graph_tuples set to_kind = 'person' where kind = 'followed_by'`, "", []string{against}, []string{keptAsk, `"followers"`}},
		{`update graph_tuples set to_kind = 'page' where kind = 'owned_by'`, "", []string{against, against}, []string{keptAsk, keptComment, `"document"`}},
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

func TestADeletionOfMainIsLeftOutOnlyWhereTheListOfTheRunNamesIt(t *testing.T) {
	t.Parallel()
	const (
		unseen  = "the migration deletes values that nobody compares"
		missing = "a migration that the list names did not run here"
		others  = "29990101000001_drop_others"
		ours    = "29990101000002_items"
		ran     = `insert into schema_migrations (version, name) values (29990101000001, '29990101000001_drop_others.up.sql'), (29990101000002, '29990101000002_items.up.sql');`
		back    = `drop table if exists of_others, and_more; delete from schema_migrations where version > 29990101000000`
		both    = `drop table of_others, and_more;`
		left    = `"what":"left out, since a migration of main deletes it","table":"`
	)
	whole, more := onesource.Deletion{Table: "of_others", Migration: others}, onesource.Deletion{Table: "and_more", Migration: others}
	s := withRows(t)
	s.Marks.Names = onesource.NamesOf()
	for _, c := range []struct {
		name, change string
		list         []onesource.Deletion
		want         []string
		named        []string
	}{
		{"both are on the list", ran + both, []onesource.Deletion{whole, more}, nil, []string{left + `of_others","migration":"` + others + `","columns":2}`, left + `and_more","migration":"` + others + `","columns":1}`}},
		{"one is not on the list", ran + both, []onesource.Deletion{whole}, []string{unseen}, []string{`"table":"and_more","column":"words","compared":"nothing"}`, `"table":"of_others","column":"words","compared":"nothing, since the list of this run`}},
		{"no list", ran + both, nil, []string{unseen}, nil},
		{"one column of a table that stays, and the list names the table", ran + `alter table of_others drop column words`, []onesource.Deletion{whole}, []string{unseen}, nil},
		{"one column of a table that stays", ran + `alter table of_others drop column words`, []onesource.Deletion{{Table: "of_others", Column: "words", Migration: others}}, nil, []string{left + `of_others","migration":"` + others + `","column":"words","columns":1}`}},
		{"another column too", ran + `alter table of_others drop column words, drop column more`, []onesource.Deletion{{Table: "of_others", Column: "words", Migration: others}}, []string{unseen}, nil},
		{"nothing is deleted", ran, []onesource.Deletion{whole}, nil, []string{left + `of_others","migration":"` + others + `","columns":0}`}},
		{"the migration did not run", ran + both, []onesource.Deletion{whole, {Table: "and_more", Migration: "29990101000003_another"}}, []string{missing}, []string{`"migration":"29990101000003_another"`}},
		{"our migration did not run", both + ran + `delete from schema_migrations where version = 29990101000002`, []onesource.Deletion{whole, more}, []string{missing}, []string{`did not run here","migration":"` + ours + `"`}},
		{"the migration ran before", `drop table of_others`, []onesource.Deletion{{Table: "of_others", Migration: "29990101000000_earlier"}}, []string{missing, missing}, nil},
	} {
		mustExec(t, s.conn, noRows+keptRows+shortRows+`create table of_others (words text, more text); create table and_more (words text); insert into of_others values ('a-planted-word', 'planted');
			insert into schema_migrations (version, name) values (29990101000000, '29990101000000_earlier.up.sql') on conflict do nothing`)
		var log bytes.Buffer
		saver := *s.Saver
		saver.Later = []string{"answer.act"}
		k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: onesource.NewLog(&log, time.Now)}, Saver: saver, Builds: []onesource.Build{"older", "head"}, ShortAnswers: 3, MainDeletes: c.list, Ours: []string{ours}}
		wrong, err := onesource.TablesOf(context.Background(), k, []string{openAsk}, func() { mustExec(t, s.conn, c.change) })
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		mustExec(t, s.conn, back)
		var got []string
		for _, one := range wrong {
			got = append(got, string(one))
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q; want %q\n%s", c.name, got, c.want, log.String())
		}
		for _, word := range c.named {
			if !strings.Contains(log.String(), word) {
				t.Errorf("%s: the log does not name %s: %s", c.name, word, log.String())
			}
		}
		if strings.Contains(log.String(), "planted") {
			t.Errorf("%s: the log holds a text of a row: %s", c.name, log.String())
		}
	}
}

func TestARunThatAsksForNoShortAnswerStillComparesThoseOfTheCopy(t *testing.T) {
	t.Parallel()
	const (
		deletes = `alter table going_requests rename column words to other; alter table going_requests rename column project to another; alter table going_events rename to other_events;`
		back    = `alter table going_requests rename column other to words; alter table going_requests rename column another to project; alter table other_events rename to going_events;`
	)
	s := withRows(t)
	for _, c := range []struct {
		name, change string
		want         []onesource.Word
		lost         []string
	}{
		{"all of it is in the graph", "", nil, nil},
		{"each part is gone", `delete from graph_tuples where kind = 'frame';`, nil, []string{"part", "part_created_at"}},
		{"the time of a part is another one", `update graph_tuples set at = at + interval '1 microsecond' where kind = 'frame';`, nil, []string{"part_created_at"}},
		{"the project is another one", `update graph_nodes set project_key = 'TWO' where id = '` + keptShort + `';`,
			[]onesource.Word{"a value of a deleted column is not in the graph"}, nil},
		{"its node is gone", `update graph_nodes set state = 'gone' where id = '` + keptShort + `';`,
			[]onesource.Word{"a column of a row says something else than the graph", "a value of a deleted column is not in the graph"}, []string{"card_person", "created_at", "ends_at", "part", "part_created_at", "words"}},
	} {
		mustExec(t, s.conn, noRows+keptRows+shortRows+itsParts)
		var log bytes.Buffer
		k := &onesource.Keep{Station: &onesource.Station{Database: s.Database, Log: onesource.NewLog(&log, time.Now)}, Saver: *s.Saver, Builds: []onesource.Build{"older", "head"}}
		var lost []onesource.Difference
		wrong, err := onesource.TablesOf(context.Background(), k, nil, func() {
			var err error
			if lost, err = onesource.Lost(context.Background(), k, func() { mustExec(t, s.conn, c.change+deletes) }); err != nil {
				t.Error(err)
			}
		})
		mustExec(t, s.conn, back)
		var fields []string
		for _, one := range lost {
			fields = append(fields, one.Fields...)
		}
		slices.Sort(fields)
		if err != nil || !slices.Equal(wrong, c.want) || !slices.Equal(fields, c.lost) {
			t.Errorf("%s: %q, lost %q, %v; want %q and %q:\n%s", c.name, wrong, fields, err, c.want, c.lost, log.String())
		}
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
	given := func(change func(*onesource.Given)) map[string]onesource.Given {
		one := onesource.Given{Selected: "a", Text: "a-planted-word", Person: "Answers@one.example", Session: "s", At: `"2026-01-02T03:04:05.12Z"`, Act: `{"scopes":["person"],"session":"s"}`}
		change(&one)
		return map[string]onesource.Given{keptAsk: one}
	}
	same := given(func(*onesource.Given) {})
	for name, c := range map[string]struct {
		given         map[string]onesource.Given
		shown, change string
		later         []string
		kept          bool
	}{
		"it is kept":                      {same, shown, one, nil, true},
		"the graph has another one":       {same, shown, "", nil, false},
		"the row has another one":         {same, s.answers[path], one, nil, false},
		"both have another one":           {given(func(g *onesource.Given) { g.Selected = "c" }), shown, one, nil, false},
		"both have another text":          {given(func(g *onesource.Given) { g.Text = "another" }), shown, one, nil, false},
		"both have another time":          {given(func(g *onesource.Given) { g.At = `"2026-01-02T03:04:05.13Z"` }), shown, one, nil, false},
		"both have another person":        {given(func(g *onesource.Given) { g.Person = "another@one.example" }), shown, one, nil, false},
		"both have another act":           {given(func(g *onesource.Given) { g.Act = `{"scopes":["person"],"session":"another"}` }), shown, one, nil, false},
		"an act that names no session":    {given(func(g *onesource.Given) { g.Session, g.Act = "", `{"scopes":["person"],"session":"s"}` }), shown, one, nil, false},
		"a person gave it":                {given(func(g *onesource.Given) { g.Session, g.Act = "", "null" }), shown, one, nil, false},
		"the row has another text":        {same, strings.Replace(shown, `"text": "a-planted-word"`, `"text": "another"`, 1), one, nil, false},
		"the row has another person":      {same, strings.Replace(shown, "Answers@One", "another@one", 1), one, nil, false},
		"the graph has another text":      {same, shown, one + `update graph_tuples set to_id = 'another' where kind = 'answer';`, nil, false},
		"the graph has another time":      {same, shown, one + `update graph_tuples set to_id = '2026-01-02T03:04:05.13Z' where kind = 'answered_at';`, nil, false},
		"the graph has another person":    {same, shown, one + `update graph_tuples set to_id = 'another@one.example' where kind = 'answered_by';`, nil, false},
		"the graph lacks the act":         {same, shown, one + noAct, nil, false},
		"the graph has no act yet":        {same, shown, one + noAct, []string{"answer.act"}, true},
		"the row lacks the act":           {same, strings.Replace(shown, `"act"`, `"other"`, 1), one, []string{"answer.act"}, false},
		"the graph has no node":           {same, shown, one + noNode, nil, false},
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
		return onesource.Act{Name: "follow", Began: began.Add(after), Took: took, Err: err}
	}
	good, slow := act(time.Second, time.Second, nil), act(time.Second, 3*time.Second, nil)
	var others []onesource.Act
	for _, name := range onesource.BesideActs {
		if name != good.Name {
			others = append(others, onesource.Act{Name: name, Began: began, Took: time.Second})
		}
	}
	for name, c := range map[string]struct {
		acts []onesource.Act
		want []onesource.Word
	}{
		"well":             {[]onesource.Act{good}, nil},
		"it never ran":     {nil, []onesource.Word{"an act through the older build never met the migration"}},
		"before the start": {[]onesource.Act{act(-time.Minute, time.Second, nil)}, []onesource.Word{"an act through the older build never met the migration"}},
		"one failed":       {[]onesource.Act{good, act(time.Second, time.Second, onesource.Refuse("no"))}, []onesource.Word{"an act through the older build failed"}},
		"one waited":       {[]onesource.Act{good, slow}, []onesource.Word{"an act through the older build waited for longer than it may"}},
	} {
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&bytes.Buffer{}, time.Now)}, Longest: 2 * time.Second}
		if got := onesource.WrongActs(k, slices.Concat(others, c.acts), began, ended); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q; want %q", name, got, c.want)
		}
	}
}

func TestALongListOfRowsSaysThatItIsCut(t *testing.T) {
	t.Parallel()
	for n, cut := range map[int]bool{40: false, 41: true} {
		var log bytes.Buffer
		k := &onesource.Keep{Station: &onesource.Station{Log: onesource.NewLog(&log, time.Now)}, Saver: onesource.Saver{Marks: onesource.NewMarks()}}
		onesource.Say(k, slices.Repeat([]onesource.Difference{{Kind: "comment", ID: keptComment, Fields: []string{"node"}}}, n))
		if said := strings.Contains(log.String(), `"what":"the list of these rows is cut","kind":"comment","named":40,"not_named":1`); said != cut || strings.Count(log.String(), `"a row that differs"`) != 40 {
			t.Errorf("%d rows: the log says %v that it is cut, want %v:\n%s", n, said, cut, log.String())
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

func TestAListIsAskedByTheNameThatTheServerKnows(t *testing.T) {
	t.Parallel()
	knows, asked := "author_session", []string{}
	client := &onesource.Client{Base: "http://a-server", Agent: "token", HTTP: &http.Client{Transport: answering(func(r *http.Request) *http.Response {
		recorder := httptest.NewRecorder()
		for _, key := range []string{"author_session", "agent"} {
			if r.URL.Query().Has(key) {
				asked = append(asked, key)
			}
		}
		if !r.URL.Query().Has(knows) {
			recorder.WriteHeader(http.StatusBadRequest)
			_, _ = recorder.WriteString(`{"code":"QUERY_KEY_UNKNOWN"}`)
		}
		return recorder.Result()
	})}}
	lists := onesource.Lists("somebody@example.com")
	own := lists[slices.IndexFunc(lists, func(l onesource.List) bool { return l.Name == "an agent's own questions" })]
	call := own.Request(onesource.Target{ID: "ses-1"}, onesource.Times{})
	call.Person = ""
	for _, step := range []struct {
		knows string
		want  []string
	}{
		{"author_session", []string{"author_session"}},
		{"agent", []string{"author_session", "agent"}},
		{"agent", []string{"agent"}},
		{"author_session", []string{"agent", "author_session"}},
		{"author_session", []string{"author_session"}},
	} {
		knows, asked = step.knows, nil
		if _, err := client.Do(t.Context(), call); err != nil || !slices.Equal(asked, step.want) {
			t.Errorf("a server that knows %s was asked by %v, %v; want %v", step.knows, asked, err, step.want)
		}
	}
	knows, asked = "neither", nil
	if _, err := client.Do(t.Context(), call); err == nil || !slices.Equal(asked, []string{"author_session", "agent"}) {
		t.Errorf("a server that knows neither name was asked by %v, %v", asked, err)
	}
}

type answering func(*http.Request) *http.Response

func (a answering) RoundTrip(r *http.Request) (*http.Response, error) { return a(r), nil }
