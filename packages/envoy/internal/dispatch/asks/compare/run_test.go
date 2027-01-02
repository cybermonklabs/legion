package compare

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sync/semaphore"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestEachComparisonEndsWithTheOutcomeOfWhatItFound(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'OTHER'`)
	private := func(q *New) { q.Project, q.IssueKey = "OTHER", new("OTHER-1") }
	broken, tooLate := errors.New("broken"), fmt.Errorf("no room in the quota: %w", context.DeadlineExceeded)
	notAsked := judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) {
		t.Error("the judge was asked")
		return Judgment{}, nil
	})
	notSearched := finderFunc(func(context.Context, Sought) ([]string, error) {
		t.Error("the finder was asked")
		return nil, nil
	})
	for _, test := range []struct {
		name   string
		change func(*New)
		finder Finder
		judge  Judge
		row    stored
		warned string
	}{
		{name: "a private project", change: private, finder: notSearched, judge: notAsked,
			row: stored{Outcome: "not_made", Reason: "private"}},
		{name: "a private project on a server without a model", change: private, finder: notSearched,
			row: stored{Outcome: "not_made", Reason: "private"}},
		{name: "a server without a model", finder: notSearched,
			row: stored{Outcome: "not_made", Reason: "off"}},
		{name: "a finder that fails", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, broken }), judge: notAsked,
			row: stored{Outcome: "not_made", Reason: "search"}, warned: "search: broken"},
		{name: "a judge that fails", finder: finds(own), judge: judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) { return Judgment{}, broken }),
			row: stored{Outcome: "not_made", Reason: "model"}, warned: "model: broken"},
		{name: "a judge that has no time left by its quota", finder: finds(own), judge: judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) { return Judgment{}, tooLate }),
			row: stored{Outcome: "not_made", Reason: "time"}, warned: "time: no room in the quota: context deadline exceeded"},
		{name: "a finder whose own time ends", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, tooLate }), judge: notAsked,
			row: stored{Outcome: "not_made", Reason: "search"}, warned: "search: no room in the quota: context deadline exceeded"},
		{name: "a finder that is busy", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, fmt.Errorf("search: %w", ErrBusy) }), judge: notAsked,
			row: stored{Outcome: "not_made", Reason: "time"}, warned: "time: search: " + ErrBusy.Error()},
		{name: "a finder that finds nothing", finder: finds(), judge: notAsked, row: stored{Outcome: "passed"}},
		{name: "a finder that finds a question that is gone", finder: finds(uuid.NewString()), judge: notAsked, row: stored{Outcome: "passed"}},
		{name: "a judge that names none", finder: finds(own, agents), judge: names(), row: stored{Outcome: "passed"}},
		{name: "a judge that names an agent's answer", finder: finds(own, agents), judge: names(1), row: stored{Outcome: "passed", ByAgent: true}},
		{name: "a judge that names the person's own answer", finder: finds(agents, own), judge: names(0, 1),
			row: stored{Outcome: "refused", Question: "May I push it with password: [redacted]"}},
		{name: "a refused question with options", change: func(q *New) {
			q.Options = []model.AskOption{{Label: "Push", Description: "with password: hunter2hunter2"}, {Label: "Hold"}}
		}, finder: finds(own), judge: names(0),
			row: stored{Outcome: "refused", Question: "May I push it with password: [redacted]\n- Push — with password: [redacted]\n- Hold"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			w.T, w.Finder, w.Judge = t, test.finder, test.judge
			comparisons := *w.Comparisons
			w.Comparisons = &comparisons
			q := w.question()
			if test.change != nil {
				test.change(&q)
			}
			verdict := w.compare(q)
			if verdict.Outcome != test.row.Outcome || verdict.Reason != test.row.Reason || (verdict.Matches != nil) != (test.row.Outcome == "refused") {
				t.Errorf("the verdict is %+v, want %+v", verdict, test.row)
			}
			test.row.Actor = session
			if row := w.row(q.ID); row != test.row {
				t.Errorf("the row is %+v, want %+v", row, test.row)
			}
			if said, want := w.outcomes(q.ID), strings.TrimSpace(test.row.Outcome+" "+test.row.Reason); said != want {
				t.Errorf("the log says %q, want %q", said, want)
			}
			if test.warned != "" {
				test.warned = "dispatch: an ask comparison failed: " + test.warned
			}
			if warned := w.warnings(q.ID); warned != test.warned {
				t.Errorf("the log warns %q, want %q", warned, test.warned)
			}
		})
	}
	if log := w.lines.String(); strings.Contains(log, "push") || strings.Contains(log, "hunter2") {
		t.Errorf("the log holds words of a question:\n%s", log)
	}
}

func TestAComparisonThatOutlastsItsTimeIsNotMade(t *testing.T) {
	w := newWorld(t)
	own := w.own()
	for _, test := range []struct {
		name   string
		finder func(start time.Time) Finder
		judge  func(start time.Time) Judge
	}{
		{name: "the search takes all of it", finder: func(start time.Time) Finder {
			return finderFunc(func(ctx context.Context, _ Sought) ([]string, error) {
				w.clock.Set(start.Add(15 * time.Second))
				<-ctx.Done()
				return nil, ctx.Err()
			})
		}},
		{name: "the judge takes its fourteen seconds", judge: func(start time.Time) Judge {
			return judgeFunc(func(ctx context.Context, _ Question, _ []Earlier) (Judgment, error) {
				w.clock.Set(start.Add(14*time.Second - time.Millisecond))
				if err := ctx.Err(); err != nil {
					t.Errorf("the judge's time ended before fourteen seconds: %v", err)
				}
				w.clock.Set(start.Add(14 * time.Second))
				<-ctx.Done()
				return Judgment{Model: "a-model"}, ctx.Err()
			})
		}},
		{name: "a slow search leaves the judge less", finder: func(start time.Time) Finder {
			return finderFunc(func(context.Context, Sought) ([]string, error) {
				w.clock.Set(start.Add(4 * time.Second))
				return []string{own}, nil
			})
		}, judge: func(start time.Time) Judge {
			return judgeFunc(func(ctx context.Context, _ Question, _ []Earlier) (Judgment, error) {
				w.clock.Set(start.Add(15*time.Second - time.Millisecond))
				if err := ctx.Err(); err != nil {
					t.Errorf("the judge's time ended before the comparison's: %v", err)
				}
				w.clock.Set(start.Add(15 * time.Second))
				<-ctx.Done()
				return Judgment{}, ctx.Err()
			})
		}},
		{name: "a judge gives its verdict too late", judge: func(start time.Time) Judge {
			return judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) {
				w.clock.Set(start.Add(15 * time.Second))
				return Judgment{Named: []int{0}}, nil
			})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			start := w.clock.Now()
			w.Finder = finds(own)
			if test.finder != nil {
				w.Finder = test.finder(start)
			}
			w.Judge = names(0)
			if test.judge != nil {
				w.Judge = test.judge(start)
			}
			id := w.compared()
			if row, want := w.row(id), (stored{Actor: session, Outcome: "not_made", Reason: "time"}); row != want {
				t.Errorf("the row is %+v, want %+v", row, want)
			}
		})
	}
}

func TestAComparisonKeepsWhatItComparedAndHowLongItTook(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	w.Finder = embeddingFinder{
		embed: func() error { w.clock.Advance(90 * time.Millisecond); return nil },
		finderFunc: func(context.Context, Sought) ([]string, error) {
			w.clock.Advance(700 * time.Millisecond)
			return []string{agents, uuid.NewString(), own}, nil
		},
	}
	w.Judge = judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) {
		w.clock.Advance(3 * time.Second)
		return Judgment{Named: []int{1}, Model: "a-model", Prompt: "0123456789ab"}, nil
	})
	q := w.question()
	q.AskedOf = new(dana)
	w.clock.Advance(40 * time.Millisecond)
	w.compare(q)
	var columns, kept string
	if err := w.database.Pool.QueryRow(t.Context(), `
		select concat_ws(' ', project_key, issue_key, actor_kind, force, build_commit, title || spec_sha256, candidates, refuse_score, nudge_score, read_ms, spec),
			detail - 'question'
		from near_copy_checks where id = $1`, q.ID).Scan(&columns, &kept); err != nil {
		t.Fatal(err)
	}
	if want := "DEMO DEMO-41 session f abc123  [] 0 0"; columns != want {
		t.Errorf("the columns hold %q, want %q", columns, want)
	}
	want := fmt.Sprintf(`{"model": "a-model", "named": [%q], "prompt": "0123456789ab", "asked_of": "dana@example.com", "compared": [%q, %q], "embed_ms": 90, "model_ms": 3000, "search_ms": 700}`, own, agents, own)
	if kept != want {
		t.Errorf("the detail holds\n%s, want\n%s", kept, want)
	}
	for _, field := range []string{`"level":"INFO"`, `"outcome":"refused"`, `"reason":""`, `"project":"DEMO"`, `"embed_ms":90`, `"search_ms":700`, `"model_ms":3000`, `"build":"abc123"`} {
		if !strings.Contains(w.lines.String(), field) {
			t.Errorf("the log line lacks %s: %s", field, w.lines)
		}
	}
}

func TestTheFinderAndTheJudgeGetTheQuestionAsItIsToBeCompared(t *testing.T) {
	w := newWorld(t)
	var document string
	if err := w.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (project_key, slug, name, kind, created_by) values ('DEMO', 'plan', 'The plan', 'doc', '{"kind":"user","id":"dana@example.com"}')
		returning id::text`).Scan(&document); err != nil {
		t.Fatal(err)
	}
	secret := "password: hunter2hunter2"
	chosen := w.answered(earlierAsk{
		question: "Where does it go? " + secret,
		options:  []model.AskOption{{Label: "Main", Description: "the default branch"}, {Label: "A tag"}, {Label: "Nowhere"}},
		selected: []string{"Main", "A tag"},
	})
	login := w.answered(earlierAsk{document: document, question: "Please paste the login code.", text: " The code is 482913 ", act: byAgent})
	both := w.answered(earlierAsk{question: "Which build?", options: []model.AskOption{{Label: "The last"}}, selected: []string{"The last"}, text: "Build 482913, " + secret})

	var sought Sought
	var question Question
	var earlier []Earlier
	w.Finder = finderFunc(func(_ context.Context, s Sought) ([]string, error) {
		sought = s
		return []string{chosen, login, both}, nil
	})
	w.Judge = judgeFunc(func(_ context.Context, q Question, e []Earlier) (Judgment, error) {
		question, earlier = q, e
		return Judgment{}, nil
	})
	q := w.question()
	q.Parent, q.Options = new("OTHER-1"), []model.AskOption{{Label: "Yes", Description: secret}, {Label: "No"}}
	w.compare(q)

	if want := (Sought{
		Question: q.Question, Options: q.Options, Project: "DEMO", Issue: q.IssueKey, Parent: q.Parent,
		Viewer: everyone, AnsweredBefore: noon, Limit: 20,
	}); !reflect.DeepEqual(sought, want) {
		t.Errorf("the finder got %+v, want %+v", sought, want)
	}
	texts := func(e Earlier) [4]string {
		return [4]string{e.Place, e.Question.String(), e.Options.String(), e.Answer.String()}
	}
	if question.Place != "DEMO-41" || !question.Asked.Equal(noon) || question.Text.String() != "May I push it with password: [redacted]" ||
		len(question.Options) != 2 || question.Options[0].String() != "Yes — password: [redacted]" || question.Options[1].String() != "No" {
		t.Errorf("the judge got the question %+v", question)
	}
	want := []Earlier{{Ask: chosen, Own: true}, {Ask: login}, {Ask: both, Own: true}}
	wantTexts := [][4]string{
		{"DEMO-40", "Where does it go? password: [redacted]", "Main — the default branch; A tag; Nowhere", "Chose: Main (the default branch); A tag"},
		{"a project document", "Please paste the login code.", "", "Wrote: The code is [redacted]"},
		{"DEMO-40", "Which build?", "The last", "Chose: The last | Wrote: Build 482913, password: [redacted]"},
	}
	if len(earlier) != len(want) {
		t.Fatalf("the judge got %d earlier questions, want %d", len(earlier), len(want))
	}
	for index, e := range earlier {
		if e.Ask != want[index].Ask || e.Own != want[index].Own || texts(e) != wantTexts[index] ||
			!e.Asked.Equal(noon.Add(-48*time.Hour)) || !e.Answered.Equal(noon.Add(-24*time.Hour)) {
			t.Errorf("the earlier question %d is\n%+v, want\n%+v with the texts %q", index, e, want[index], wantTexts[index])
		}
	}
}

func TestAnswersWithoutARowAreNotMade(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(w.own()), names(0)
	w.exec(`alter table near_copy_checks add constraint no_refusal check (outcome <> 'refused') not valid`)
	q := w.question()
	if verdict := w.compare(q); verdict.Outcome != "not_made" || verdict.Reason != "unrecorded" || verdict.Matches != nil {
		t.Errorf("a refusal whose row was refused gave %+v, want not_made, unrecorded", verdict)
	}
	if count := w.rows(); count != 0 || w.outcomes(q.ID) != "" || !strings.Contains(w.warnings(q.ID), "no_refusal") {
		t.Errorf("it left %d rows, the line %q and the warning %q, want the warning alone", count, w.outcomes(q.ID), w.warnings(q.ID))
	}
}

func TestAComparisonThatFindsNoTurnIsNotMade(t *testing.T) {
	w := newWorld(t)
	w.Turns = semaphore.NewWeighted(1)
	own, inner := w.own(), w.question()
	searches := 0
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		searches++
		return []string{own}, nil
	})
	w.Judge = judgeFunc(func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
		if verdict := w.compare(inner); verdict.Outcome != "not_made" || verdict.Reason != "time" {
			t.Errorf("a comparison beside the one that is open gave %+v, want not_made for its time", verdict)
		}
		return names(0)(ctx, question, earlier)
	})
	if verdict := w.compare(w.question()); verdict.Outcome != "refused" || searches != 1 {
		t.Errorf("the open comparison gave %+v after %d searches, want a refusal after one", verdict, searches)
	}
	if row := w.row(inner.ID); row.Reason != "time" {
		t.Errorf("the row of the one without a turn is %+v", row)
	}
	w.Judge = names()
	if verdict := w.compare(w.question()); verdict.Outcome != "passed" {
		t.Errorf("once the turn is free a comparison gave %+v, want passed", verdict)
	}
}

func (w *world) seed(count int, at time.Time, project, outcome, reason, detail string) {
	w.Helper()
	w.exec(`
		insert into near_copy_checks (created_at, kind, project_key, issue_key, actor_kind, actor_id, outcome, reason, force, detail, title, spec_sha256, refuse_score, nudge_score)
		select $1, 'ask', $2, $2 || '-1', 'session', 'another-session', $3, nullif($4, ''), $3 = 'forced', $5, '', '', 0, 0 from generate_series(1, $6)`,
		at, project, outcome, reason, json.RawMessage(detail), count)
}

func TestTheComparisonsOfADayEndAtTheirCeiling(t *testing.T) {
	w := newWorld(t)
	midnight := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const asked = `{"model_ms": 1800}`
	w.seed(5000, midnight.Add(-time.Microsecond), "DEMO", "passed", "", asked)
	w.seed(2500, midnight, "DEMO", "passed", "", asked)
	w.seed(2000, midnight.Add(time.Hour), "OTHER", "passed", "", asked)
	w.seed(499, midnight.Add(time.Hour), "OTHER", "not_made", "time", asked)
	w.seed(1, midnight, "OTHER", "passed", "", `{"search_ms": 40}`)
	w.seed(1, midnight, "OTHER", "not_made", "off", `{}`)
	w.seed(1, midnight, "OTHER", "forced", "", `{}`)
	w.exec(`insert into near_copy_checks (created_at, project_key, issue_key, actor_kind, actor_id, outcome, force, title, spec_sha256, refuse_score, nudge_score)
		values ($1, 'DEMO', 'DEMO-41', 'session', 'another-session', 'passed', false, '', '', 0, 0)`, midnight)
	own := w.own()
	w.Judge = names()
	searches := 0
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		searches++
		return []string{own}, nil
	})
	compare := func(what, outcome, reason string, searched int) {
		t.Helper()
		before, q := searches, w.question()
		if verdict := w.compare(q); verdict.Outcome != outcome || verdict.Reason != reason || searches-before != searched {
			t.Errorf("%s gave %+v after %d searches, want %s %s after %d", what, verdict, searches-before, outcome, reason, searched)
		}
		if row, said := w.row(q.ID), w.outcomes(q.ID); row.Outcome != outcome || row.Reason != reason || said != strings.TrimSpace(outcome+" "+reason) {
			t.Errorf("%s left the row %+v and the line %q, want %s %s", what, row, said, outcome, reason)
		}
	}
	compare("the 5,000th comparison of the day", "passed", "", 1)
	compare("the one after it", "not_made", "day", 0)
	w.clock.Set(midnight.Add(24*time.Hour - time.Microsecond))
	compare("one in the last moment of the day", "not_made", "day", 0)
	judge := w.Judge
	w.Judge = nil
	compare("one on a server without a model", "not_made", "off", 0)
	w.Judge = judge
	w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'DEMO'`)
	compare("one in a private project", "not_made", "private", 0)
	w.exec(`update projects set visibility = 'public' where key = 'DEMO'`)
	w.clock.Set(midnight.Add(24 * time.Hour))
	compare("the first one of the next day", "passed", "", 1)
}

func TestTheCountOfADayReadsNoEarlierRow(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(), names()
	const today, comparisons = 4000, 10
	w.exec(`
		insert into near_copy_checks (created_at, kind, project_key, issue_key, actor_kind, actor_id, outcome, force, detail, title, spec_sha256, refuse_score, nudge_score)
		select now() - ago, 'ask', 'DEMO', 'DEMO-41', 'session', 'another-session', 'passed', false, jsonb_build_object('model_ms', g, 'model', repeat('m', 800)), '', '', 0, 0
		from (
			select g, g * interval '1 minute' + interval '2 days' as ago from generate_series(1, 40000) g
			union all select g, interval '0' from generate_series(1, $1) g
		) earlier_first
		order by ago desc`, today)
	w.exec(`vacuum (analyze) near_copy_checks`)
	w.clock.Set(time.Now())
	one := storetest.Reopened(t, w.database, storetest.SentStoreWithMaxConns(1))
	w.Pool = one.Pool
	read := func() (rows int) {
		t.Helper()
		if _, err := one.Pool.Exec(t.Context(), `select pg_stat_force_next_flush()`); err != nil {
			t.Fatal(err)
		}
		if err := one.Pool.QueryRow(t.Context(), `
			select coalesce(seq_tup_read, 0) + coalesce(idx_tup_fetch, 0) from pg_stat_user_tables where relname = 'near_copy_checks'`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := read()
	for range comparisons {
		w.compare(w.question())
	}
	if rows := read() - before; rows < comparisons*today || rows > comparisons*(today+comparisons) {
		t.Errorf("%d comparisons on one connection read %d rows of near_copy_checks, want the %d of the day at each and none of the 40,000 before it", comparisons, rows, today)
	}
}

func TestAComparisonWhoseAskerOrServerGoesStopsTheJudgeAndWritesNothing(t *testing.T) {
	for name, want := range map[string]error{"the asker": context.Canceled, "the server": ErrStopped} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			w.Finder = finds(w.own())
			asking, asked := context.WithCancel(t.Context())
			lifetime, stop := context.WithCancel(t.Context())
			defer asked()
			defer stop()
			w.Judge = judgeFunc(func(ctx context.Context, _ Question, _ []Earlier) (Judgment, error) {
				if want == ErrStopped {
					stop()
				} else {
					asked()
				}
				<-ctx.Done()
				return Judgment{Named: []int{0}}, nil
			})
			q := w.question()
			if verdict, err := w.Compare(asking, lifetime, q); !errors.Is(err, want) || len(verdict.Waited.Attrs()) != 3 {
				t.Errorf("the comparison gave %+v, %v, want %v beside the three times", verdict, err, want)
			}
			if count := w.rows(); count != 0 || w.outcomes(q.ID) != "" {
				t.Errorf("it left %d rows and the line %q, want neither", count, w.outcomes(q.ID))
			}
		})
	}
}

func TestNoConnectionIsHeldWhileTheJudgeReads(t *testing.T) {
	w := newWorld(t)
	w.Finder = finds(w.own())
	w.Judge = judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) {
		if held := w.database.Pool.Stat().AcquiredConns(); held != 0 {
			t.Errorf("the comparison holds %d connections while the judge reads, want none", held)
		}
		return Judgment{}, nil
	})
	w.compare(w.question())
}
