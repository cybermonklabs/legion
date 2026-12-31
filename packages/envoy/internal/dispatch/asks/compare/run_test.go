package compare

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEachRunEndsWithTheOutcomeOfWhatItFound(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	var conversation string
	if err := w.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (slug, name, kind, created_by, session_id) values ('notes', 'Notes', 'file', '{"kind":"session","id":"asking-session"}', 'asking-session')
		returning id::text`).Scan(&conversation); err != nil {
		t.Fatal(err)
	}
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
		name    string
		change  func(*New)
		finder  Finder
		judge   Judge
		started Started
		row     row
		read    string
		warned  string
	}{
		{name: "a private project", change: private, finder: notSearched, judge: notAsked,
			started: Started{State: "not_made", Reason: "private"}, row: row{Outcome: "not_made", Reason: "private"}, read: "not_made private"},
		{name: "a private project on a server without a model", change: private, finder: notSearched,
			started: Started{State: "not_made", Reason: "private"}, row: row{Outcome: "not_made", Reason: "private"}, read: "not_made private"},
		{name: "a file of an agent's conversation", change: func(q *New) { q.Project, q.IssueKey, q.ArtifactID = "", nil, &conversation },
			finder: notSearched, judge: notAsked,
			started: Started{State: "not_made", Reason: "private"}, row: row{Outcome: "not_made", Reason: "private"}, read: "not_made private"},
		{name: "a server without a model", finder: notSearched,
			started: Started{State: "not_made", Reason: "off"}, row: row{Outcome: "not_made", Reason: "off"}, read: "not_made off"},
		{name: "a finder that fails", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, broken }), judge: notAsked,
			row: row{Outcome: "not_made", Reason: "search"}, read: "not_made search", warned: "search: broken"},
		{name: "a judge that fails", finder: finds(own), judge: judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) { return Judgment{}, broken }),
			row: row{Outcome: "not_made", Reason: "model"}, read: "not_made model", warned: "model: broken"},
		{name: "a judge that has no time left by its quota", finder: finds(own), judge: judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) { return Judgment{}, tooLate }),
			row: row{Outcome: "not_made", Reason: "time"}, read: "not_made time", warned: "time: no room in the quota: context deadline exceeded"},
		{name: "a finder whose own time ends", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, tooLate }), judge: notAsked,
			row: row{Outcome: "not_made", Reason: "search"}, read: "not_made search", warned: "search: no room in the quota: context deadline exceeded"},
		{name: "a finder that is busy", finder: finderFunc(func(context.Context, Sought) ([]string, error) { return nil, fmt.Errorf("search: %w", ErrBusy) }), judge: notAsked,
			row: row{Outcome: "not_made", Reason: "time"}, read: "not_made time", warned: "time: search: " + ErrBusy.Error()},
		{name: "a finder that finds nothing", finder: finds(), judge: notAsked, row: row{Outcome: "no_match"}, read: "clear"},
		{name: "a finder that finds a question that is gone", finder: finds(uuid.NewString()), judge: notAsked, row: row{Outcome: "no_match"}, read: "clear"},
		{name: "a judge that names none", finder: finds(own, agents), judge: names(), row: row{Outcome: "no_match"}, read: "clear"},
		{name: "a judge that names an agent's answer", finder: finds(own, agents), judge: names(1), row: row{Outcome: "agent_only"}, read: "clear"},
		{name: "a judge that names the person's own answer", finder: finds(agents, own), judge: names(0, 1),
			row: row{Outcome: "refused", Question: "May I push it with password: [redacted]"}, read: "repeat"},
		{name: "a refused question with options", change: func(q *New) {
			q.Options = []model.AskOption{{Label: "Push", Description: "with password: hunter2hunter2"}, {Label: "Hold"}}
		}, finder: finds(own), judge: names(0),
			row: row{Outcome: "refused", Question: "May I push it with password: [redacted]\n- Push — with password: [redacted]\n- Hold"}, read: "repeat"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			w.T, w.Finder, w.Judge = t, test.finder, test.judge
			comparisons := *w.Comparisons
			w.Comparisons = &comparisons
			q := newQuestion()
			if test.change != nil {
				test.change(&q)
			}
			if test.started.State == "" {
				test.started.State = "running"
			}
			test.started.ID, test.row.Session = q.ID, session
			if started := w.start(q); started != test.started {
				t.Errorf("the start answered %+v, want %+v", started, test.started)
			}
			if stored := w.row(q.ID); stored != test.row {
				t.Errorf("the row is %+v, want %+v", stored, test.row)
			}
			if reading := w.read(q.ID); strings.TrimSpace(reading.State+" "+reading.Reason) != test.read {
				t.Errorf("the read gave %+v, want %s", reading, test.read)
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

func TestARunThatOutlastsItsTimeIsNotMade(t *testing.T) {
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
			if stored, want := w.row(id), (row{Session: session, Outcome: "not_made", Reason: "time"}); stored != want {
				t.Errorf("the row is %+v, want %+v", stored, want)
			}
		})
	}
}

func TestARunKeepsWhatItComparedAndHowLongItTook(t *testing.T) {
	w := newWorld(t)
	own, agents := w.own(), w.agents()
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		w.clock.Advance(700 * time.Millisecond)
		return []string{agents, uuid.NewString(), own}, nil
	})
	w.Judge = judgeFunc(func(context.Context, Question, []Earlier) (Judgment, error) {
		w.clock.Advance(3 * time.Second)
		return Judgment{Named: []int{1}, Model: "a-model", Prompt: "0123456789ab"}, nil
	})
	q := newQuestion()
	q.AskedOf = new(dana)
	w.start(q)
	var earlier, named []string
	var model, prompt, build, project, issue, askedOf string
	var search, judged int64
	var created, finished time.Time
	if err := w.database.Pool.QueryRow(t.Context(), `
		select earlier::text[], named::text[], model, prompt_version, build_commit, project_key, issue_key, asked_of, search_ms, model_ms, created_at, finished_at
		from ask_comparisons where id = $1`, q.ID).Scan(&earlier, &named, &model, &prompt, &build, &project, &issue, &askedOf, &search, &judged, &created, &finished); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(earlier, []string{agents, own}) || !reflect.DeepEqual(named, []string{own}) {
		t.Errorf("the row holds the earlier questions %v and the named %v, want %v and %v", earlier, named, []string{agents, own}, []string{own})
	}
	if model != "a-model" || prompt != "0123456789ab" || build != "abc123" || project != "DEMO" || issue != "DEMO-41" || askedOf != dana {
		t.Errorf("the row holds %s %s %s %s %s %s", model, prompt, build, project, issue, askedOf)
	}
	if search != 700 || judged != 3000 || !created.Equal(noon) || !finished.Equal(noon.Add(3700*time.Millisecond)) {
		t.Errorf("the row holds a search of %d ms, a judge of %d ms, and the times %s and %s", search, judged, created, finished)
	}
	for _, field := range []string{`"level":"INFO"`, `"outcome":"refused"`, `"reason":""`, `"project":"DEMO"`, `"search_ms":700`, `"model_ms":3000`, `"build":"abc123"`} {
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
	q := newQuestion()
	q.Parent, q.Options = new("OTHER-1"), []model.AskOption{{Label: "Yes", Description: secret}, {Label: "No"}}
	w.start(q)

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

func TestTwoStartsWithOneIDRunOnce(t *testing.T) {
	w := newWorld(t)
	own := w.own()
	searched := make(chan struct{}, 8)
	w.Finder = finderFunc(func(context.Context, Sought) ([]string, error) {
		searched <- struct{}{}
		return []string{own}, nil
	})
	w.Judge = names(0)
	q := newQuestion()
	answers, ctx := make(chan error, 2), testwait.Context(t)
	for range 2 {
		go func() {
			started, err := w.Start(ctx, q, func(run func(context.Context)) { run(ctx) })
			if err == nil && started != (Started{ID: q.ID, State: "running"}) {
				err = errors.New("the start answered " + started.State)
			}
			answers <- err
		}()
	}
	for range 2 {
		if err := testwait.Receive(t, "a start to answer", answers); err != nil {
			t.Error(err)
		}
	}
	if len(searched) != 1 {
		t.Errorf("two starts searched %d times, want once", len(searched))
	}
	before := w.row(q.ID)
	taken := q
	taken.Session = "another-session"
	if _, err := w.Start(t.Context(), taken, func(func(context.Context)) { t.Error("the start of another session ran") }); !errors.Is(err, ErrNotFound) {
		t.Errorf("the start of another session with the id gave %v, want ErrNotFound", err)
	}
	if after := w.row(q.ID); after != before || w.rows() != 1 {
		t.Errorf("the row is %+v of %d, want %+v alone", after, w.rows(), before)
	}
}

func TestAComparisonWhoseServerStopsIsNotMadeOnceItsTimeIsOver(t *testing.T) {
	w := newWorld(t)
	stopping, stop := context.WithCancel(context.Background())
	defer stop()
	w.lifetime = stopping
	w.Finder = finderFunc(func(ctx context.Context, _ Sought) ([]string, error) {
		stop()
		return nil, ctx.Err()
	})
	w.Judge = names()
	id := w.compared()
	if stored := w.row(id); stored.Outcome != "running" {
		t.Errorf("the row is %+v, want one that still runs", stored)
	}
	w.clock.Advance(15*time.Second - time.Millisecond)
	if reading := w.read(id); reading.State != "running" {
		t.Errorf("before fifteen seconds the read gave %+v, want running", reading)
	}
	w.clock.Advance(time.Millisecond)
	if reading := w.read(id); reading.State != "not_made" || reading.Reason != "time" {
		t.Errorf("after fifteen seconds the read gave %+v, want not_made for its time", reading)
	}
	if said := w.outcomes(id); said != "" {
		t.Errorf("the log says %q of a comparison that has no outcome", said)
	}
}
