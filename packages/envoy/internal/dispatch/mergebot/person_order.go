package mergebot

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type PersonOrderDecision string

const (
	PersonOrderNext     PersonOrderDecision = "Next, despite the hold"
	PersonOrderAtRank   PersonOrderDecision = "At its rank, despite the hold"
	PersonOrderKeepHold PersonOrderDecision = "Keep the hold"
)

type PersonOrder struct {
	AskID         string
	Link          string
	Number        int
	Head          string
	Decision      PersonOrderDecision
	AnsweredAt    time.Time
	AnswerEventID int64
}

// PersonOrderCandidate is one answered order ask as Dispatch's asks package reads it
// (asks.OrderAnswers): the ask's words, the answer's choice, and Dispatch's own judgement of
// whether the proven person the answer names gave it, under the approve scope.
type PersonOrderCandidate struct {
	AskID, IssueKey, Question string
	Options                   []string
	Answered                  bool
	Selected                  []string
	Text                      *string
	AnsweredAt                time.Time
	AnswerEventID             int64
	ProvenPerson              bool
	ApproveScope              bool
	ReadError                 string
}

type PersonOrderResult struct {
	Candidate     PersonOrderCandidate
	AnswerEventID int64
	Order         PersonOrder
	Reason        string
	// ProofUnread is that the order would decide its pull request but whether it covers the
	// current head could not be read: no fact against the pull request, so a recheck waits.
	ProofUnread bool
}

type PersonOrderJournal struct {
	Repo          string
	AskID         string
	AnswerEventID int64
	Number        int
	OrderedHead   string
	Choice        PersonOrderDecision
	Followed      bool
	Reason        string
	CoveredHead   string
}

// PersonOrderQuestionPrefix starts the question of every order ask; its reader passes it to
// asks.OrderAnswers.
const PersonOrderQuestionPrefix = "Merge bot order: "

var personOrderLine = regexp.MustCompile(`^` + regexp.QuoteMeta(PersonOrderQuestionPrefix) + `cybermonklabs/legion#([0-9]+) at ([0-9a-fA-F]{40})$`)

func parsePersonOrder(candidate PersonOrderCandidate) (PersonOrder, string) {
	order := PersonOrder{AskID: candidate.AskID, AnswerEventID: candidate.AnswerEventID}
	if candidate.IssueKey != "" {
		order.Link = "dispatch://" + candidate.IssueKey + "/ask/" + candidate.AskID
	}
	if candidate.Answered {
		order.AnsweredAt = candidate.AnsweredAt
		if len(candidate.Selected) == 1 {
			order.Decision = PersonOrderDecision(candidate.Selected[0])
		}
	}
	line, _, _ := strings.Cut(candidate.Question, "\n")
	parts := personOrderLine.FindStringSubmatch(line)
	if parts == nil {
		return order, "invalid order question"
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil || number <= 0 {
		return order, "invalid pull request number"
	}
	order.Number, order.Head = number, strings.ToLower(parts[2])
	if candidate.IssueKey == "" {
		return order, "order ask is on no issue"
	}
	if candidate.ReadError != "" {
		return order, "unreadable ask: " + candidate.ReadError
	}
	if !candidate.Answered {
		return order, "not an answered question"
	}
	if len(candidate.Options) != 3 {
		return order, "order must offer exactly three options"
	}
	options := map[string]bool{string(PersonOrderNext): false, string(PersonOrderAtRank): false, string(PersonOrderKeepHold): false}
	for _, label := range candidate.Options {
		seen, found := options[label]
		if !found || seen {
			return order, "invalid order options"
		}
		options[label] = true
	}
	if candidate.Text != nil && *candidate.Text != "" {
		return order, "answer has text"
	}
	if len(candidate.Selected) != 1 || !options[candidate.Selected[0]] {
		return order, "answer must select exactly one order option"
	}
	if candidate.AnsweredAt.IsZero() || !candidate.ProvenPerson {
		return order, "answering person is not proven"
	}
	if !candidate.ApproveScope {
		return order, "answer was not made with approve scope"
	}
	return order, ""
}

// SelectPersonOrders decides each pull request by its newest answered order ask whose first line
// parses, valid or not, so an answer the person withdrew is never revived by a newer answer that
// cannot decide (one without the approve scope, with text, or by another person). An order ask of
// the pull request whose answer cannot be read or dated keeps the hold too, since it may be the
// newest. The selected order is that newest valid answer, a Keep included; a pull request whose
// newest answer is invalid has none, and its hold stands.
func SelectPersonOrders(candidates []PersonOrderCandidate) (map[int]PersonOrder, []PersonOrderResult) {
	results := make([]PersonOrderResult, len(candidates))
	newest := make(map[int]int)
	undated := make(map[int]string)
	for i, candidate := range candidates {
		order, reason := parsePersonOrder(candidate)
		results[i] = PersonOrderResult{Candidate: candidate, Order: order, AnswerEventID: candidate.AnswerEventID, Reason: reason}
		if order.Number == 0 {
			continue
		}
		if order.AnsweredAt.IsZero() {
			undated[order.Number] = order.AskID
			continue
		}
		j, found := newest[order.Number]
		previous := results[j].Order
		if !found || order.AnsweredAt.After(previous.AnsweredAt) ||
			(order.AnsweredAt.Equal(previous.AnsweredAt) && order.AnswerEventID > previous.AnswerEventID) ||
			(order.AnsweredAt.Equal(previous.AnsweredAt) && order.AnswerEventID == previous.AnswerEventID && order.AskID > previous.AskID) {
			newest[order.Number] = i
		}
	}
	selected := make(map[int]PersonOrder)
	for number, i := range newest {
		if _, blocked := undated[number]; !blocked && results[i].Reason == "" {
			selected[number] = results[i].Order
		}
	}
	for i := range results {
		result := &results[i]
		number := result.Order.Number
		if result.Reason != "" || number == 0 {
			continue
		}
		if ask, blocked := undated[number]; blocked {
			result.Reason = fmt.Sprintf("order ask %s of this pull request has an unreadable answer", ask)
		} else if winner := results[newest[number]].Order.AskID; winner != result.Order.AskID {
			result.Reason = fmt.Sprintf("superseded by ask %s", winner)
		}
	}
	return selected, results
}
