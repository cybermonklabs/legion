package mergebot_test

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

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

func TestPersonOrdersSelectNewestAndKeepWithdrawal(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	old := orderCandidate("old", "7", "Next, despite the hold", at)
	withdraw := orderCandidate("withdraw", "7", "Keep the hold", at.Add(time.Minute))
	other := orderCandidate("other", "8", "At its rank, despite the hold", at)
	selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{old, other, withdraw})
	if got := selected[7]; got.AskID != "withdraw" || got.Decision != mergebot.PersonOrderKeepHold || got.Number != 7 || got.Head != strings.Repeat("a", 40) || got.Link != "dispatch://TEST-1/ask/withdraw" || !got.AnsweredAt.Equal(withdraw.AnsweredAt) {
		t.Fatalf("withdrawal = %+v", got)
	}
	if got := selected[8]; got.Decision != mergebot.PersonOrderAtRank || got.AskID != "other" {
		t.Fatalf("other = %+v", got)
	}
	if len(results) != 3 || results[0].Reason != "superseded by ask withdraw" || results[1].Reason != "" || results[2].Reason != "" {
		t.Fatalf("results = %+v", results)
	}
}

func TestPersonOrdersNewestAnswerDecidesAndFailsClosed(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	next := orderCandidate("next", "7", "Next, despite the hold", at)
	keep := func(change func(*mergebot.PersonOrderCandidate)) mergebot.PersonOrderCandidate {
		c := orderCandidate("keep", "7", "Keep the hold", at.Add(2*time.Minute))
		change(&c)
		return c
	}
	for _, tc := range []struct {
		name       string
		candidates []mergebot.PersonOrderCandidate
		lifts      bool
	}{
		{"a newest Next lifts", []mergebot.PersonOrderCandidate{orderCandidate("kept", "7", "Keep the hold", at), orderCandidate("next", "7", "Next, despite the hold", at.Add(time.Minute))}, true},
		{"Keep re-answered by an agent without the approve scope", []mergebot.PersonOrderCandidate{next, keep(func(c *mergebot.PersonOrderCandidate) { c.ApproveScope = false })}, false},
		{"Keep re-answered by the person with text", []mergebot.PersonOrderCandidate{next, keep(func(c *mergebot.PersonOrderCandidate) { text := "not yet"; c.Text = &text })}, false},
		{"Keep re-answered by another person", []mergebot.PersonOrderCandidate{next, keep(func(c *mergebot.PersonOrderCandidate) { c.ProvenPerson = false })}, false},
		{"a newer Next without the approve scope", []mergebot.PersonOrderCandidate{orderCandidate("kept", "7", "Keep the hold", at), next, keep(func(c *mergebot.PersonOrderCandidate) {
			c.Selected, c.ApproveScope = []string{"Next, despite the hold"}, false
		})}, false},
		{"a newest answer that cannot be read", []mergebot.PersonOrderCandidate{next, keep(func(c *mergebot.PersonOrderCandidate) {
			c.Answered, c.AnsweredAt, c.Selected, c.ReadError = false, time.Time{}, nil, "answer: bad JSON"
		})}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			selected, results := mergebot.SelectPersonOrders(tc.candidates)
			order, found := selected[7]
			lifts := found && (order.Decision == mergebot.PersonOrderNext || order.Decision == mergebot.PersonOrderAtRank)
			if lifts != tc.lifts {
				t.Fatalf("lifts the hold = %t (selected %+v), want %t; results %+v", lifts, order, tc.lifts, results)
			}
			for _, result := range results {
				if result.Candidate.AskID == "next" && !tc.lifts && result.Reason == "" {
					t.Fatalf("the older Next reads as followable: %+v", results)
				}
			}
		})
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

// An order names the head as GitHub spells a commit of its repository, 40 hexadecimal digits in a
// SHA-1 repository and 64 in a SHA-256 one, in either case; a head of any other length is no order.
func TestPersonOrdersReadAHeadOfEitherFormat(t *testing.T) {
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		head, want string
	}{
		{strings.Repeat("a", 40), strings.Repeat("a", 40)},
		{strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{strings.Repeat("A", 64), strings.Repeat("a", 64)},
		{strings.Repeat("a", 63), ""},
		{strings.Repeat("a", 65), ""},
	} {
		t.Run(tc.head, func(t *testing.T) {
			candidate := orderCandidate("one", "7", "Next, despite the hold", at)
			candidate.Question = strings.Replace(candidate.Question, strings.Repeat("a", 40), tc.head, 1)
			selected, results := mergebot.SelectPersonOrders([]mergebot.PersonOrderCandidate{candidate})
			if got := selected[7].Head; got != tc.want || (tc.want == "") != (results[0].Reason != "") {
				t.Fatalf("the order's head = %q (results %+v), want %q", got, results, tc.want)
			}
		})
	}
}
