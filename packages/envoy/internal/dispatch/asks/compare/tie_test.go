package compare

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestACreateEndsItsComparisonByHowItStands(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	stopped := func(context.Context, Sought) ([]string, error) { return nil, context.Canceled }
	for _, test := range []struct {
		name   string
		finder finderFunc
		judge  Judge
		stops  bool
		unread bool
		want   string
		says   string
	}{
		{name: "it still runs", finder: stopped, stops: true, want: "not_made time", says: "not_made time"},
		{name: "it still runs and the command could not read it", finder: stopped, stops: true, unread: true, want: "not_made unread", says: "not_made unread"},
		{name: "it is refused, which the command did not see", finder: finds(own), judge: names(0), want: "not_made time", says: "refused, not_made time"},
		{name: "it is refused and the command could not read it", finder: finds(own), judge: names(0), unread: true, want: "not_made unread", says: "refused, not_made unread"},
		{name: "it found nothing", finder: finds(), judge: names(), want: "no_match", says: "no_match"},
		{name: "it found nothing and the command could not read it", finder: finds(), judge: names(), unread: true, want: "not_made unread", says: "no_match, not_made unread"},
		{name: "it found an agent's answer", finder: finds(agents), judge: names(0), want: "agent_only", says: "agent_only"},
		{name: "it was not made", finder: finds(), want: "not_made off", says: "not_made off"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			comparisons := *w.Comparisons
			w.T, w.Comparisons = t, &comparisons
			w.Finder, w.Judge = test.finder, test.judge
			if test.stops {
				w.Judge = names()
				ended, end := context.WithCancel(context.Background())
				end()
				w.lifetime = ended
			}
			id, ask := w.compared(), uuid.NewString()
			tied := w.create(Tie{Comparison: strings.ToUpper(id), Unread: test.unread, Ask: ask})
			if tied == nil || tied.ID != id || strings.TrimSpace(tied.Outcome+" "+tied.Reason) != test.want || tied.RefusalUnknown {
				t.Fatalf("the create left %+v, want %s in the row %s", tied, test.want, id)
			}
			outcome, reason, _ := strings.Cut(test.want, " ")
			if stored, want := w.row(id), (row{Session: session, Outcome: outcome, Reason: reason, Ask: ask}); stored != want {
				t.Errorf("the row is %+v, want %+v", stored, want)
			}
			if said := w.outcomes(id); said != test.says {
				t.Errorf("the log says %q, want %q", said, test.says)
			}
		})
	}
}

func TestACreateThatNamesNoComparisonWritesNoRow(t *testing.T) {
	w := newWorld(t)
	for _, tie := range []Tie{{}, {Unread: true}} {
		tie.Ask = uuid.NewString()
		if tied := w.create(tie); tied != nil {
			t.Errorf("the create %+v left %+v, want nothing", tie, tied)
		}
	}
	if count := w.rows(); count != 0 || w.lines.Len() != 0 {
		t.Errorf("there are %d rows and the log lines %q, want none", count, w.lines)
	}
}

func TestACreateWhoseComparisonDidNotStartSaysSo(t *testing.T) {
	w := newWorld(t)
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		t.Error("a start after its create ran")
		return nil, nil
	})
	w.Judge = names()
	for _, unread := range []bool{false, true} {
		q, ask := newQuestion(), uuid.NewString()
		tied := w.create(Tie{Comparison: q.ID, Unread: unread, Ask: ask})
		if tied.ID != q.ID || tied.Outcome != "not_made" || tied.Reason != "start" {
			t.Fatalf("the create left %+v, want not_made for its start", tied)
		}
		if started, want := w.start(q), (Started{ID: q.ID, State: "not_made", Reason: "start"}); started != want {
			t.Errorf("the start that came late answered %+v, want %+v", started, want)
		}
		if stored, want := w.row(q.ID), (row{Session: session, Outcome: "not_made", Reason: "start", Ask: ask}); stored != want {
			t.Errorf("the row is %+v, want %+v", stored, want)
		}
		if said := w.outcomes(q.ID); said != "not_made start" {
			t.Errorf("the log says %q", said)
		}
	}
	if tied := w.create(Tie{Comparison: "no-id", Ask: uuid.NewString()}); tied.Outcome != "not_made" || tied.Reason != "start" || uuid.Validate(tied.ID) != nil {
		t.Errorf("a create that names what is no id left %+v", tied)
	}
}

func TestAForcedCreateNamesTheRefusalItGoesPast(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(w.own()), names(0)
	begin := func(id string) New {
		q := newQuestion()
		q.ID = id
		return q
	}
	refused := func(id string) string { w.start(begin(id)); return id }
	alone := refused("abcdef01-0000-4000-8000-000000000001")
	twin := refused("abcdef02-0000-4000-8000-000000000001")
	refused("abcdef02-0000-4000-8000-000000000002")
	w.Judge = names()
	cleared := "abcdef03-0000-4000-8000-000000000001"
	w.start(begin(cleared))
	for _, test := range []struct {
		name, id string
		refusal  string
		unknown  bool
	}{
		{name: "no id"},
		{name: "a whole id", id: alone, refusal: alone},
		{name: "a whole id in capitals", id: strings.ToUpper(alone), refusal: alone},
		{name: "the first eight digits", id: alone[:8], refusal: alone},
		{name: "the first eight digits in capitals", id: strings.ToUpper(alone[:8]), refusal: alone},
		{name: "the whole id of one of two that begin alike", id: twin, refusal: twin},
		{name: "the first eight digits of two", id: twin[:8], unknown: true},
		{name: "the first seven digits", id: alone[:7], unknown: true},
		{name: "a comparison that refused nothing", id: cleared, unknown: true},
		{name: "an unknown id", id: uuid.NewString(), unknown: true},
		{name: "what is no id", id: "%", unknown: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ask := uuid.NewString()
			tied := w.create(Tie{Force: true, Comparison: test.id, Ask: ask})
			if tied == nil || tied.Outcome != "forced" || tied.Reason != "" || tied.RefusalUnknown != test.unknown {
				t.Fatalf("the create left %+v, want forced, with an unknown refusal: %t", tied, test.unknown)
			}
			if stored, want := w.row(tied.ID), (row{Session: session, Outcome: "forced", Ask: ask, Refusal: test.refusal, Unknown: test.unknown}); stored != want {
				t.Errorf("the row is %+v, want %+v", stored, want)
			}
			if said := w.outcomes(tied.ID); said != "forced" {
				t.Errorf("the log says %q", said)
			}
			if _, err := w.Read(t.Context(), tied.ID, session, everyone); !errors.Is(err, ErrNotFound) {
				t.Errorf("a read of the forced row gave %v, want ErrNotFound", err)
			}
		})
	}
	if stored := w.row(alone); stored.Outcome != "refused" || stored.Question == "" || stored.Ask != "" {
		t.Errorf("the refusal is %+v, want it as it was", stored)
	}
}

func TestTiedIsWrittenAsTheCommandReadsIt(t *testing.T) {
	for want, tied := range map[string]Tied{
		`{"id":"a","outcome":"no_match"}`:                      {ID: "a", Outcome: "no_match"},
		`{"id":"a","outcome":"not_made","reason":"time"}`:      {ID: "a", Outcome: "not_made", Reason: "time"},
		`{"id":"a","outcome":"forced","refusal_unknown":true}`: {ID: "a", Outcome: "forced", RefusalUnknown: true},
	} {
		if encoded, err := json.Marshal(tied); err != nil || string(encoded) != want {
			t.Errorf("%+v is written %s, %v, want %s", tied, encoded, err, want)
		}
	}
}

func TestAVerdictAfterTheCreateChangesNothing(t *testing.T) {
	w := newWorld(t)
	w.Finder = finds(w.own())
	q, ask := newQuestion(), uuid.NewString()
	w.Judge = judgeFunc(func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
		w.create(Tie{Comparison: q.ID, Ask: ask})
		return names(0)(ctx, question, earlier)
	})
	w.start(q)
	if stored, want := w.row(q.ID), (row{Session: session, Outcome: "not_made", Reason: "time", Ask: ask}); stored != want {
		t.Errorf("the row is %+v, want %+v", stored, want)
	}
	if said := w.outcomes(q.ID); said != "not_made time" {
		t.Errorf("the log says %q", said)
	}
}

func TestAVerdictWaitsForACreateThatIsNotCommitted(t *testing.T) {
	for _, commits := range []bool{true, false} {
		w := newWorld(t)
		w.Finder = finds(w.own())
		q, ask := newQuestion(), uuid.NewString()
		tx := w.begin()
		w.Judge = judgeFunc(func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
			w.tie(tx, Tie{Comparison: q.ID, Ask: ask})
			return names(0)(ctx, question, earlier)
		})
		ran := make(chan bool, 1)
		go func() {
			_, err := w.Start(context.Background(), q, func(run func(context.Context)) { run(context.Background()) })
			ran <- err == nil
		}()
		storetest.WaitForStatementBehindBeforeAnswer(t, w.database, tx, endByRun, "the run", ran)
		want := row{Session: session, Outcome: "not_made", Reason: "time", Ask: ask}
		if commits {
			w.commit(tx)
		} else {
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			want = row{Session: session, Outcome: "refused", Question: "May I push it with password: [redacted]"}
		}
		<-ran
		if stored := w.row(q.ID); stored != want {
			t.Errorf("where the create commits: %t, the row is %+v, want %+v", commits, stored, want)
		}
	}
}

func TestACreateKeepsAVerdictThatIsNotCommitted(t *testing.T) {
	w := newWorld(t)
	own := w.own()
	for _, test := range []struct {
		outcome            string
		question           *string
		named              []string
		want, reason, says string
	}{
		{outcome: "no_match", named: []string{}, want: "no_match"},
		{outcome: "refused", question: new("May I push it?"), named: []string{own}, want: "not_made", reason: "time", says: "not_made time"},
	} {
		id, ask := uuid.NewString(), uuid.NewString()
		if _, err := w.database.Pool.Exec(t.Context(), `
			insert into ask_comparisons (id, created_at, project_key, issue_key, session) values ($1, $2, 'DEMO', 'DEMO-41', $3)`, id, noon, session); err != nil {
			t.Fatal(err)
		}
		ending, creating := w.begin(), w.begin()
		if _, err := ending.Exec(t.Context(), endByRun, id, test.outcome, "", test.question, noon, test.named, test.named, "", "", 1, 2); err != nil {
			t.Fatal(err)
		}
		answered := make(chan *Tied, 1)
		go func() {
			tied, err := w.TieToAsk(context.Background(), creating, Tie{
				Comparison: id, Ask: ask, Session: session, Project: inDemo, IssueKey: new("DEMO-41"), Viewer: everyone,
			})
			if err != nil {
				t.Error(err)
			}
			answered <- tied
		}()
		storetest.WaitForStatementBehindBeforeAnswer(t, w.database, ending, endStanding, "the create", answered)
		w.commit(ending)
		tied := <-answered
		w.commit(creating)
		w.LogTied(context.Background(), tied)
		if stored, want := w.row(id), (row{Session: session, Outcome: test.want, Reason: test.reason, Ask: ask}); stored != want {
			t.Errorf("a verdict %s leaves the row %+v, want %+v", test.outcome, stored, want)
		}
		if said := w.outcomes(id); said != test.says {
			t.Errorf("a verdict %s makes the create log %q, want %q", test.outcome, said, test.says)
		}
	}
}

func TestAStartWaitsForACreateThatIsNotCommitted(t *testing.T) {
	w := newWorld(t)
	w.Judge = names()
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		t.Error("the start ran beside its create")
		return nil, nil
	})
	q, ask := newQuestion(), uuid.NewString()
	tx := w.begin()
	w.tie(tx, Tie{Comparison: q.ID, Ask: ask})
	answered := make(chan Started, 1)
	go func() {
		started, err := w.Start(context.Background(), q, func(run func(context.Context)) { run(context.Background()) })
		if err != nil {
			t.Error(err)
		}
		answered <- started
	}()
	storetest.WaitForStatementBehindBeforeAnswer(t, w.database, tx, insertRow, "the start", answered)
	w.commit(tx)
	if started, want := <-answered, (Started{ID: q.ID, State: "not_made", Reason: "start"}); started != want {
		t.Errorf("the start answered %+v, want %+v", started, want)
	}
}

func TestACreateEndsAComparisonThatStartsAtTheSameMoment(t *testing.T) {
	w := newWorld(t)
	id, ask := uuid.NewString(), uuid.NewString()
	starting, creating := w.begin(), w.begin()
	if _, err := starting.Exec(t.Context(), `
		insert into ask_comparisons (id, created_at, project_key, issue_key, session) values ($1, $2, 'DEMO', 'DEMO-41', $3)`, id, noon, session); err != nil {
		t.Fatal(err)
	}
	answered := make(chan *Tied, 1)
	go func() {
		tied, err := w.TieToAsk(context.Background(), creating, Tie{
			Comparison: id, Ask: ask, Session: session, Project: inDemo, IssueKey: new("DEMO-41"), Viewer: everyone,
		})
		if err != nil {
			t.Error(err)
		}
		answered <- tied
	}()
	storetest.WaitForStatementBehindBeforeAnswer(t, w.database, starting, insertRow, "the create", answered)
	w.commit(starting)
	if tied := <-answered; tied == nil || tied.ID != id || tied.Outcome != "not_made" || tied.Reason != "time" {
		t.Errorf("the create left %+v, want the comparison not made for its time", tied)
	}
	w.commit(creating)
	if stored, want := w.row(id), (row{Session: session, Outcome: "not_made", Reason: "time", Ask: ask}); stored != want || w.rows() != 1 {
		t.Errorf("the row is %+v of %d, want %+v alone", stored, w.rows(), want)
	}
}

func TestAComparisonIsTiedToOneQuestion(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(), names()
	id := w.compared()
	first, second := uuid.NewString(), uuid.NewString()
	failed := w.begin()
	w.tie(failed, Tie{Comparison: id, Ask: first})
	if err := failed.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if stored := w.row(id); stored.Ask != "" {
		t.Errorf("a create that failed left the row %+v", stored)
	}
	w.create(Tie{Comparison: id, Ask: first})
	want := row{Session: session, Outcome: "no_match", Ask: first}
	if stored := w.row(id); stored != want || w.rows() != 1 {
		t.Errorf("the create that was sent again left the row %+v of %d, want %+v alone", stored, w.rows(), want)
	}
	tied := w.create(Tie{Comparison: id, Ask: second})
	if tied.ID == id || tied.Outcome != "not_made" || tied.Reason != "start" {
		t.Errorf("a second question left %+v, want a row of its own", tied)
	}
	if stored := w.row(id); stored != want {
		t.Errorf("a second question changed the row to %+v", stored)
	}
}

func TestTheTableHoldsNoRowThatContradictsItself(t *testing.T) {
	w := newWorld(t)
	for constraint, values := range map[string]string{
		"ask_comparisons_reason_of_not_made":  `'no_match', 'time', null, now(), null, false, 'DEMO-41'`,
		"ask_comparisons_question_of_refused": `'refused', null, null, now(), null, false, 'DEMO-41'`,
		"ask_comparisons_finished":            `null, null, null, now(), null, false, 'DEMO-41'`,
		"ask_comparisons_refusal_of_forced":   `null, null, null, null, null, true, 'DEMO-41'`,
		"ask_comparisons_one_refusal":         `'forced', null, null, now(), gen_random_uuid(), true, 'DEMO-41'`,
		"ask_comparisons_one_place":           `null, null, null, null, null, false, null`,
		"ask_comparisons_outcome":             `'unsure', null, null, now(), null, false, 'DEMO-41'`,
		"ask_comparisons_reason":              `'not_made', 'mood', null, now(), null, false, 'DEMO-41'`,
	} {
		_, err := w.database.Pool.Exec(t.Context(), `
			insert into ask_comparisons (id, created_at, session, outcome, reason, question, finished_at, refusal_id, refusal_unknown, issue_key)
			values (gen_random_uuid(), now(), 's', `+values+`)`)
		if err == nil || !strings.Contains(err.Error(), `"`+constraint+`"`) {
			t.Errorf("the values %s gave %v, want a breach of %s", values, err, constraint)
		}
	}
	w.exec(`insert into ask_comparisons (id, created_at, session, issue_key) values (gen_random_uuid(), now(), 's', 'DEMO-41')`)
}
