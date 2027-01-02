package compare

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestARefusalShowsTheEarlierQuestionAndItsWholeMaskedAnswer(t *testing.T) {
	w := newWorld(t)
	chosen := w.answered(earlierAsk{
		question: "Where does it go?", options: []model.AskOption{{Label: "Main"}, {Label: "password: hunter2hunter2"}},
		selected: []string{"Main", "password: hunter2hunter2"},
	})
	written := w.answered(earlierAsk{question: "May I push with password: hunter2hunter2", text: "Yes, with password: hunter2hunter2", act: byAgent})
	w.Finder, w.Judge = finds(written, chosen), names(0, 1)
	verdict := w.compare(w.question())
	encoded, err := json.MarshalIndent(verdict, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "id": "` + verdict.ID + `",
  "outcome": "refused",
  "would_go_to": "sam@example.com",
  "matches": [
    {
      "ask": "` + chosen + `",
      "issue_key": "DEMO-40",
      "href": "dispatch://DEMO-40/ask/` + chosen + `",
      "question": "Where does it go?",
      "chosen": [
        "Main",
        "password: [redacted]"
      ],
      "written": null,
      "answered_at": "2026-11-30T12:00:00Z",
      "answered_by": {
        "user": "dana@example.com"
      },
      "other_person": true
    },
    {
      "ask": "` + written + `",
      "issue_key": "DEMO-40",
      "href": "dispatch://DEMO-40/ask/` + written + `",
      "question": "May I push with password: [redacted]",
      "chosen": [],
      "written": "Yes, with password: [redacted]",
      "answered_at": "2026-11-30T12:00:00Z",
      "answered_by": {
        "user": "dana@example.com",
        "act": {
          "session": "another-session"
        }
      },
      "other_person": true
    }
  ]
}`
	if string(encoded) != want {
		t.Errorf("the verdict is\n%s\nwant\n%s", encoded, want)
	}
}

func TestARefusalSaysWhomTheNewQuestionWouldGoTo(t *testing.T) {
	w := newWorld(t)
	document := w.document("plan")
	login := w.answered(earlierAsk{document: document, question: "Please paste the login code.", text: "482913"})
	w.Finder, w.Judge = finds(login), names(0)
	for _, test := range []struct {
		name    string
		change  func(*New)
		goes    string
		another bool
	}{
		{name: "the assignee of its issue", change: func(*New) {}, goes: sam, another: true},
		{name: "the person it names", change: func(q *New) { q.AskedOf = new("Dana@Example.com") }, goes: "Dana@Example.com"},
		{name: "the default assignee of its document's project", change: func(q *New) { q.IssueKey, q.ArtifactID = nil, &document }, goes: dana},
	} {
		t.Run(test.name, func(t *testing.T) {
			q := w.question()
			test.change(&q)
			verdict := w.compare(q)
			if verdict.Outcome != "refused" || verdict.WouldGoTo != test.goes || len(verdict.Matches) != 1 || verdict.Matches[0].OtherPerson != test.another {
				t.Fatalf("the verdict is %+v, want one that goes to %s, another person: %t", verdict, test.goes, test.another)
			}
			if match := verdict.Matches[0]; match.IssueKey != nil || match.Href != "dispatch://DEMO/artifact/plan/ask/"+login || *match.Written != "[redacted]" {
				t.Errorf("the match is %+v with the address %s and the words %s", match, match.Href, *match.Written)
			}
		})
	}
}

func TestARefusalKeepsAndShowsFiveWithThePersonsOwnFirst(t *testing.T) {
	w := newWorld(t)
	var asks []string
	for range 6 {
		asks = append(asks, w.agents())
	}
	own := w.own()
	w.Finder, w.Judge = finds(append(slices.Clone(asks), own)...), names(0, 1, 2, 3, 4, 5, 6)
	verdict := w.compare(w.question())
	want := append([]string{own}, asks[:4]...)
	var kept, shown []string
	if err := w.database.Pool.QueryRow(t.Context(), `
		select array(select jsonb_array_elements_text(detail -> 'named')) from near_copy_checks where id = $1`, verdict.ID).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	for _, match := range verdict.Matches {
		shown = append(shown, match.Ask)
	}
	if !slices.Equal(kept, want) || !slices.Equal(shown, want) {
		t.Errorf("the row keeps %v and the verdict shows %v, want %v in both", kept, shown, want)
	}
}

func TestAnAnswerThatNobodyCanSayWhoGaveSettlesNothing(t *testing.T) {
	w := newWorld(t)
	own, unknown := w.own(), w.agents()
	w.exec(`update asks set answer = (answer - 'act') || '{"at": "2026-11-19T09:00:00Z"}' where id = $1`, unknown)
	for _, test := range []struct {
		name  string
		found []string
		want  string
		shown []string
	}{
		{name: "beside the person's own", found: []string{unknown, own}, want: "refused", shown: []string{own}},
		{name: "alone", found: []string{unknown}, want: "passed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := *w
			w.T = t
			comparisons := *w.Comparisons
			w.Comparisons = &comparisons
			w.Finder = finds(test.found...)
			w.Judge = judgeFunc(func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
				every := make([]int, len(earlier))
				for index := range every {
					every[index] = index
				}
				return names(every...)(ctx, question, earlier)
			})
			verdict := w.compare(w.question())
			var shown []string
			for _, match := range verdict.Matches {
				shown = append(shown, match.Ask)
			}
			if verdict.Outcome != test.want || !slices.Equal(shown, test.shown) {
				t.Errorf("the verdict is %+v, want %s with %v", verdict, test.want, test.shown)
			}
			if row := w.row(verdict.ID); row.Outcome != test.want || row.ByAgent {
				t.Errorf("the row is %+v, want %s and no word of an agent", row, test.want)
			}
		})
	}
}

func TestAQuestionThatStoppedSettlingTheNewOneWhileTheJudgeReadIsLeftOut(t *testing.T) {
	for _, test := range []struct {
		name string
		then func(w *world, q *New, own, agents string)
		want string
		left int
	}{
		{name: "nothing changed", then: func(*world, *New, string, string) {}, want: "refused", left: 2},
		{name: "the person's own is open again", then: func(w *world, _ *New, own, _ string) { w.reopen(own) }, want: "passed"},
		{name: "the agent's is open again", then: func(w *world, _ *New, _, agents string) { w.reopen(agents) }, want: "refused", left: 1},
		{name: "both are open again", then: func(w *world, _ *New, own, agents string) { w.reopen(own); w.reopen(agents) }, want: "passed"},
		{name: "their project became private", then: func(w *world, _ *New, _, _ string) {
			w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'DEMO'`)
		}, want: "passed"},
		{name: "the asker may no longer see them", then: func(_ *world, q *New, _, _ string) {
			q.ViewerNow = sees(model.Viewer{Restricted: true, Sees: []string{"OTHER"}})
		}, want: "passed"},
		{name: "what the asker may see cannot be read", then: func(_ *world, q *New, _, _ string) {
			q.ViewerNow = func(context.Context) (model.Viewer, error, error) {
				return model.Viewer{}, nil, errors.New("no answer")
			}
		}, want: "not_made"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t)
			own, agents := w.own(), w.agents()
			q := w.question()
			seen := q
			q.ViewerNow = func(ctx context.Context) (model.Viewer, error, error) { return seen.ViewerNow(ctx) }
			w.Finder = finds(agents, own)
			w.Judge = judgeFunc(func(ctx context.Context, question Question, earlier []Earlier) (Judgment, error) {
				test.then(w, &seen, own, agents)
				return names(0, 1)(ctx, question, earlier)
			})
			verdict := w.compare(q)
			if verdict.Outcome != test.want || len(verdict.Matches) != test.left {
				t.Errorf("the verdict is %+v, want %s with %d questions", verdict, test.want, test.left)
			}
			if row := w.row(q.ID); row.Outcome != test.want || (row.Question != "") != (test.want == "refused") {
				t.Errorf("the row is %+v, want %s", row, test.want)
			}
		})
	}
}

func TestAnotherWriterNeitherReadsNorChangesAComparison(t *testing.T) {
	another := model.Actor{Kind: "session", ID: "another-session"}
	for outcome, judge := range map[string]judgeFunc{"refused": names(0), "passed": names()} {
		t.Run(outcome, func(t *testing.T) {
			w := newWorld(t)
			w.Finder, w.Judge = finds(w.own()), judge
			id := w.compared()
			before := w.row(id)
			w.Finder = finds()
			q := w.question()
			q.ID, q.Who = id, another
			if verdict := w.compare(q); verdict.Outcome != "not_made" || verdict.Reason != "unrecorded" || verdict.Matches != nil {
				t.Errorf("another writer's comparison with the id gave %+v, want not_made and nothing of the first", verdict)
			}
			for _, unread := range []bool{false, true} {
				ask, want := uuid.NewString(), "unrecorded"
				if unread {
					want = "unread"
				}
				tied := w.create(Tie{Who: another, Comparison: id, Unread: unread, Ask: ask})
				if tied.ID == id || tied.Outcome != "not_made" || tied.Reason != want {
					t.Fatalf("another writer's create left %+v, want a row of its own", tied)
				}
				if row, want := w.row(tied.ID), (stored{Actor: another.ID, Outcome: "not_made", Reason: want, Ask: ask}); row != want {
					t.Errorf("another writer's create left the row %+v, want %+v", row, want)
				}
			}
			if forced := w.create(Tie{Who: another, Comparison: id, Force: true, Ask: uuid.NewString()}); !forced.RefusalUnknown {
				t.Errorf("another writer forced past the refusal: %+v", forced)
			}
			if after := w.row(id); after != before {
				t.Errorf("another writer changed the row from %+v to %+v", before, after)
			}
		})
	}
}
