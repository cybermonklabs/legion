package mergebot_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// orderCandidate is an order ask answered with choice at at by its proven person under the approve
// scope, as the asks package judges an answer (asks.OrderAnswers; its own tests hold that judgement).
func orderCandidate(id string, number string, choice string, at time.Time) mergebot.PersonOrderCandidate {
	return mergebot.PersonOrderCandidate{
		AskID: id, IssueKey: "TEST-1",
		Question:     "Merge bot order: cybermonklabs/legion#" + number + " at " + strings.Repeat("a", 40) + "\nDetails",
		Options:      []string{"Next, despite the hold", "At its rank, despite the hold", "Keep the hold"},
		Answered:     true,
		Selected:     []string{choice},
		AnsweredAt:   at,
		ProvenPerson: true, ApproveScope: true,
	}
}

func TestPersonOrdersSelectNewestQualifyingAndKeepWithdrawal(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old := orderCandidate("old", "7", "Next, despite the hold", at)
	withdraw := orderCandidate("withdraw", "7", "Keep the hold", at.Add(time.Minute))
	invalid := orderCandidate("invalid", "7", "Next, despite the hold", at.Add(2*time.Minute))
	invalid.ApproveScope = false
	other := orderCandidate("other", "8", "At its rank, despite the hold", at)
	selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{invalid, old, other, withdraw})
	if got := selected[7]; got.AskID != "withdraw" || got.Decision != mergebot.PersonOrderKeepHold || got.Number != 7 || got.Head != strings.Repeat("a", 40) || got.Link != "dispatch://TEST-1/ask/withdraw" || !got.AnsweredAt.Equal(withdraw.AnsweredAt) {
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
			c.Question = strings.Replace(c.Question, "cybermonklabs/legion", "other/repo", 1)
		}},
		{"not first line", func(c *mergebot.PersonOrderCandidate) { c.Question = "hello\n" + c.Question }},
		{"bad sha", func(c *mergebot.PersonOrderCandidate) {
			c.Question = strings.Replace(c.Question, strings.Repeat("a", 40), strings.Repeat("g", 40), 1)
		}},
		{"zero number", func(c *mergebot.PersonOrderCandidate) {
			c.Question = strings.Replace(c.Question, "#7", "#0", 1)
		}},
		{"extra first line text", func(c *mergebot.PersonOrderCandidate) {
			c.Question = strings.Replace(c.Question, "\n", " extra\n", 1)
		}},
		{"no issue", func(c *mergebot.PersonOrderCandidate) { c.IssueKey = "" }},
		{"wrong options", func(c *mergebot.PersonOrderCandidate) { c.Options[2] = "Other" }},
		{"duplicate options", func(c *mergebot.PersonOrderCandidate) { c.Options[2] = c.Options[1] }},
		{"multiple choices", func(c *mergebot.PersonOrderCandidate) {
			c.Selected = append(c.Selected, "Keep the hold")
		}},
		{"answer text", func(c *mergebot.PersonOrderCandidate) { text := "but later"; c.Text = &text }},
		{"missing answer", func(c *mergebot.PersonOrderCandidate) { c.Answered = false }},
		{"not the proven person", func(c *mergebot.PersonOrderCandidate) { c.ProvenPerson = false }},
		{"no approve scope", func(c *mergebot.PersonOrderCandidate) { c.ApproveScope = false }},
		{"missing answer time", func(c *mergebot.PersonOrderCandidate) { c.AnsweredAt = time.Time{} }},
		{"unreadable row", func(c *mergebot.PersonOrderCandidate) { c.ReadError = "bad JSON" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := orderCandidate("one", "7", "Next, despite the hold", at)
			tc.change(&candidate)
			selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{candidate})
			if len(selected) != 0 || len(results) != 1 || results[0].Reason == "" || results[0].Candidate.AskID != "one" {
				t.Fatalf("selected=%+v results=%+v", selected, results)
			}
		})
	}
}

func TestPersonOrdersAcceptExactEmptyText(t *testing.T) {
	candidate := orderCandidate("one", "7", "Next, despite the hold", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	empty := ""
	candidate.Text = &empty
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
