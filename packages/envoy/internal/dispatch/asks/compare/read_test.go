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

func TestARepeatIsReadWithTheEarlierQuestionAndItsWholeMaskedAnswer(t *testing.T) {
	w := newWorld(t)
	chosen := w.answered(earlierAsk{
		question: "Where does it go?", options: []model.AskOption{{Label: "Main"}, {Label: "password: hunter2hunter2"}},
		selected: []string{"Main", "password: hunter2hunter2"},
	})
	written := w.answered(earlierAsk{question: "May I push with password: hunter2hunter2", text: "Yes, with password: hunter2hunter2", act: byAgent})
	w.Finder, w.Judge = finds(written, chosen), names(0, 1)
	id := w.compared()
	encoded, err := json.MarshalIndent(w.read(id), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want := `{
  "id": "` + id + `",
  "state": "repeat",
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
		t.Errorf("the read gave\n%s\nwant\n%s", encoded, want)
	}
}

func TestARepeatSaysWhomTheNewQuestionWouldGoTo(t *testing.T) {
	w := newWorld(t)
	document := w.document()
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
			q := newQuestion()
			test.change(&q)
			w.start(q)
			reading := w.read(q.ID)
			if reading.State != "repeat" || reading.WouldGoTo != test.goes || len(reading.Matches) != 1 || reading.Matches[0].OtherPerson != test.another {
				t.Fatalf("the read gave %+v, want one that goes to %s, another person: %t", reading, test.goes, test.another)
			}
			if match := reading.Matches[0]; match.IssueKey != nil || match.Href != "dispatch://DEMO/artifact/plan/ask/"+login || *match.Written != "[redacted]" {
				t.Errorf("the match is %+v with the address %s and the words %s", match, match.Href, *match.Written)
			}
		})
	}
}

func TestARepeatKeepsAndShowsFiveWithThePersonsOwnFirst(t *testing.T) {
	w := newWorld(t)
	var asks []string
	for range 6 {
		asks = append(asks, w.agents())
	}
	own := w.own()
	w.Finder, w.Judge = finds(append(slices.Clone(asks), own)...), names(0, 1, 2, 3, 4, 5, 6)
	id := w.compared()
	want := append([]string{own}, asks[:4]...)
	var kept, shown []string
	if err := w.database.Pool.QueryRow(t.Context(), `select named::text[] from ask_comparisons where id = $1`, id).Scan(&kept); err != nil {
		t.Fatal(err)
	}
	for _, match := range w.read(id).Matches {
		shown = append(shown, match.Ask)
	}
	if !slices.Equal(kept, want) || !slices.Equal(shown, want) {
		t.Errorf("the row keeps %v and the read shows %v, want %v in both", kept, shown, want)
	}
}

func TestARepeatLeavesOutAQuestionThatNoLongerAnswersTheNewOne(t *testing.T) {
	for _, test := range []struct {
		name string
		then func(w *world, own, agents string)
		read string
		tied string
		left int
	}{
		{name: "nothing changed", then: func(*world, string, string) {}, read: "repeat", tied: "not_made time", left: 2},
		{name: "the person's own is open again", then: func(w *world, own, _ string) { w.reopen(own) }, read: "clear", tied: "agent_only "},
		{name: "the agent's is open again", then: func(w *world, _, agents string) { w.reopen(agents) }, read: "repeat", tied: "not_made time", left: 1},
		{name: "both are open again", then: func(w *world, own, agents string) { w.reopen(own); w.reopen(agents) }, read: "clear", tied: "no_match "},
		{name: "their project became private", then: func(w *world, _, _ string) {
			w.exec(`update projects set owner = 'dana@example.com', visibility = 'private' where key = 'DEMO'`)
		}, read: "clear", tied: "no_match "},
	} {
		t.Run(test.name, func(t *testing.T) {
			w := newWorld(t)
			own, agents := w.own(), w.agents()
			w.Finder, w.Judge = finds(agents, own), names(0, 1)
			id := w.compared()
			test.then(w, own, agents)
			if reading := w.read(id); reading.State != test.read || len(reading.Matches) != test.left {
				t.Errorf("the read gave %+v, want %s with %d questions", reading, test.read, test.left)
			}
			if stored := w.row(id); stored.Outcome != "refused" || stored.Question == "" {
				t.Errorf("after the read the row is %+v, want the refusal with its question", stored)
			}
			ask := uuid.NewString()
			tied := w.create(Tie{Comparison: id, Ask: ask})
			if tied == nil || tied.ID != id || tied.Outcome+" "+tied.Reason != test.tied {
				t.Errorf("the create left %+v, want %s", tied, test.tied)
			}
			if stored := w.row(id); stored.Outcome+" "+stored.Reason != test.tied || stored.Question != "" || stored.Ask != ask {
				t.Errorf("after the create the row is %+v, want %s without the question's text", stored, test.tied)
			}
		})
	}
}

func TestARepeatLeavesOutAQuestionThatItsReaderMayNotSee(t *testing.T) {
	w := newWorld(t)
	w.Finder, w.Judge = finds(w.own()), names(0)
	q := newQuestion()
	q.Project, q.IssueKey = "OTHER", new("OTHER-1")
	w.start(q)
	reading, err := w.Read(t.Context(), q.ID, session, model.Viewer{Restricted: true, Sees: []string{"OTHER"}})
	if err != nil || reading.State != "clear" {
		t.Errorf("the read gave %+v, %v, want clear", reading, err)
	}
}

func TestAReaderWhoLostThePlaceOfTheNewQuestionReadsNothing(t *testing.T) {
	w := newWorld(t)
	document := w.document()
	member := model.Viewer{Restricted: true, Sees: []string{"DEMO"}}
	for _, test := range []struct {
		name   string
		place  func(*New)
		judge  Judge
		stands string
	}{
		{name: "a repeat on an issue", place: func(*New) {}, judge: names(0), stands: "repeat"},
		{name: "a repeat on a document", place: func(q *New) { q.IssueKey, q.ArtifactID = nil, &document }, judge: names(0), stands: "repeat"},
		{name: "no match on an issue", place: func(*New) {}, judge: names(), stands: "clear"},
	} {
		t.Run(test.name, func(t *testing.T) {
			w.Finder, w.Judge = finds(w.own()), test.judge
			q := newQuestion()
			test.place(&q)
			w.start(q)
			if reading, err := w.Read(t.Context(), q.ID, session, member); err != nil || reading.State != test.stands {
				t.Fatalf("a member of the project reads %+v, %v, want %s", reading, err, test.stands)
			}
			lost := model.Viewer{Restricted: true, Sees: []string{"OTHER"}}
			if reading, err := w.Read(t.Context(), q.ID, session, lost); !errors.Is(err, ErrNotFound) || reading.WouldGoTo != "" {
				t.Errorf("once the project is lost the read gave %+v, %v, want ErrNotFound", reading, err)
			}
		})
	}
}

func TestAnotherSessionNeitherReadsNorChangesAComparison(t *testing.T) {
	for outcome, judge := range map[string]judgeFunc{"refused": names(0), "no_match": names()} {
		t.Run(outcome, func(t *testing.T) {
			w := newWorld(t)
			w.Finder, w.Judge = finds(w.own()), judge
			id := w.compared()
			before := w.row(id)
			for what, read := range map[string][2]string{
				"another session's read":      {id, "another-session"},
				"a read of no known id":       {uuid.NewString(), session},
				"a read of what is no id":     {"no-id", session},
				"a read of an id's beginning": {id[:8], session},
			} {
				if _, err := w.Read(context.Background(), read[0], read[1], everyone); !errors.Is(err, ErrNotFound) {
					t.Errorf("%s gave %v, want ErrNotFound", what, err)
				}
			}
			for _, unread := range []bool{false, true} {
				ask := uuid.NewString()
				tied := w.create(Tie{Session: "another-session", Comparison: id, Unread: unread, Ask: ask})
				if tied.ID == id || tied.Outcome != "not_made" || tied.Reason != "start" {
					t.Fatalf("another session's create left %+v, want a row of its own", tied)
				}
				if stored, want := w.row(tied.ID), (row{Session: "another-session", Outcome: "not_made", Reason: "start", Ask: ask}); stored != want {
					t.Errorf("another session's create left the row %+v, want %+v", stored, want)
				}
			}
			if forced := w.create(Tie{Session: "another-session", Comparison: id, Force: true, Ask: uuid.NewString()}); !forced.RefusalUnknown {
				t.Errorf("another session forced past the refusal: %+v", forced)
			}
			if after := w.row(id); after != before {
				t.Errorf("another session changed the row from %+v to %+v", before, after)
			}
		})
	}
}
