package mergebot_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func orderCandidate(id string, number string, choice string, at time.Time) mergebot.PersonOrderCandidate {
	issue := "TEST-1"
	return mergebot.PersonOrderCandidate{
		Ask: model.Ask{ID: id, IssueKey: &issue, Kind: "question", State: "answered",
			Question: "Merge bot order: cybermonklabs/legion#" + number + " at " + strings.Repeat("a", 40) + "\nDetails",
			Options:  []model.AskOption{{Label: "Next, despite the hold"}, {Label: "At its rank, despite the hold"}, {Label: "Keep the hold"}},
			Answer:   &model.AskAnswer{User: "alice", Selected: []string{choice}, At: at}},
		AnswerActor: model.Actor{Kind: "user", ID: "alice", Proven: true},
	}
}

func TestPersonOrdersSelectNewestQualifyingAndKeepWithdrawal(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old := orderCandidate("old", "7", "Next, despite the hold", at)
	withdraw := orderCandidate("withdraw", "7", "Keep the hold", at.Add(time.Minute))
	invalid := orderCandidate("invalid", "7", "Next, despite the hold", at.Add(2*time.Minute))
	invalid.Ask.Answer.Act = &model.ActorAct{Scopes: []string{model.ScopePerson}}
	invalid.AnswerActor.Act = invalid.Ask.Answer.Act
	other := orderCandidate("other", "8", "At its rank, despite the hold", at)
	selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{invalid, old, other, withdraw})
	if got := selected[7]; got.AskID != "withdraw" || got.Decision != mergebot.PersonOrderKeepHold || got.Number != 7 || got.Head != strings.Repeat("a", 40) || got.Link != "dispatch://TEST-1/ask/withdraw" || !got.AnsweredAt.Equal(withdraw.Ask.Answer.At) {
		t.Fatalf("withdrawal = %+v", got)
	}
	if got := selected[8]; got.Decision != mergebot.PersonOrderAtRank || got.AskID != "other" {
		t.Fatalf("other = %+v", got)
	}
	if len(results) != 4 || results[0].Reason == "" || results[1].Reason == "" || results[2].Reason != "" || results[3].Reason != "" {
		t.Fatalf("results = %+v", results)
	}
}

func TestPersonOrdersRejectMalformedAndUnproven(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		change func(*mergebot.PersonOrderCandidate)
	}{
		{"different repository", func(c *mergebot.PersonOrderCandidate) {
			c.Ask.Question = strings.Replace(c.Ask.Question, "cybermonklabs/legion", "other/repo", 1)
		}},
		{"not first line", func(c *mergebot.PersonOrderCandidate) { c.Ask.Question = "hello\n" + c.Ask.Question }},
		{"bad sha", func(c *mergebot.PersonOrderCandidate) {
			c.Ask.Question = strings.Replace(c.Ask.Question, strings.Repeat("a", 40), strings.Repeat("g", 40), 1)
		}},
		{"zero number", func(c *mergebot.PersonOrderCandidate) {
			c.Ask.Question = strings.Replace(c.Ask.Question, "#7", "#0", 1)
		}},
		{"extra first line text", func(c *mergebot.PersonOrderCandidate) {
			c.Ask.Question = strings.Replace(c.Ask.Question, "\n", " extra\n", 1)
		}},
		{"wrong options", func(c *mergebot.PersonOrderCandidate) { c.Ask.Options[2].Label = "Other" }},
		{"duplicate options", func(c *mergebot.PersonOrderCandidate) { c.Ask.Options[2] = c.Ask.Options[1] }},
		{"multiple choices", func(c *mergebot.PersonOrderCandidate) {
			c.Ask.Answer.Selected = append(c.Ask.Answer.Selected, "Keep the hold")
		}},
		{"answer text", func(c *mergebot.PersonOrderCandidate) { text := "but later"; c.Ask.Answer.Text = &text }},
		{"missing answer", func(c *mergebot.PersonOrderCandidate) { c.Ask.Answer = nil }},
		{"unproven", func(c *mergebot.PersonOrderCandidate) { c.AnswerActor.Proven = false }},
		{"wrong actor", func(c *mergebot.PersonOrderCandidate) { c.AnswerActor.ID = "bob" }},
		{"agent actor", func(c *mergebot.PersonOrderCandidate) { c.AnswerActor.Kind = "session" }},
		{"missing answer time", func(c *mergebot.PersonOrderCandidate) { c.Ask.Answer.At = time.Time{} }},
		{"unreadable row", func(c *mergebot.PersonOrderCandidate) { c.ReadError = "bad JSON" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := orderCandidate("one", "7", "Next, despite the hold", at)
			tc.change(&candidate)
			selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{candidate})
			if len(selected) != 0 || len(results) != 1 || results[0].Reason == "" || results[0].Candidate.Ask.ID != "one" {
				t.Fatalf("selected=%+v results=%+v", selected, results)
			}
		})
	}
}

func TestPersonOrdersAcceptApproveActAndExactEmptyText(t *testing.T) {
	candidate := orderCandidate("one", "7", "Next, despite the hold", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	candidate.Ask.Answer.Act = &model.ActorAct{Scopes: []string{model.ScopeApprove}}
	candidate.AnswerActor.Act = candidate.Ask.Answer.Act
	empty := ""
	candidate.Ask.Answer.Text = &empty
	selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{candidate})
	if len(selected) != 1 || selected[7].Decision != mergebot.PersonOrderNext || results[0].Reason != "" {
		t.Fatalf("selected=%+v results=%+v", selected, results)
	}
}

func TestPersonOrdersBreakEqualAnswerTimesByEvent(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	older := orderCandidate("z", "7", "Next, despite the hold", at)
	newer := orderCandidate("a", "7", "Keep the hold", at)
	older.AnswerEventID, newer.AnswerEventID = 10, 11
	selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{newer, older})
	if selected[7].AskID != "a" || selected[7].Decision != mergebot.PersonOrderKeepHold || results[1].Reason == "" {
		t.Fatalf("selected=%+v results=%+v", selected, results)
	}
}
