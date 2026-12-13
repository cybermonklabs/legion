package mergebot

import (
	"fmt"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type PersonOrderCandidate struct {
	Ask           model.Ask
	AnswerActor   model.Actor
	AnswerEventID int64
	ReadError     string
}

type PersonOrderResult struct {
	Candidate     PersonOrderCandidate
	AnswerEventID int64
	Order         PersonOrder
	Reason        string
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

var personOrderLine = regexp.MustCompile(`^Merge bot order: cybermonklabs/legion#([0-9]+) at ([0-9a-fA-F]{40})$`)

func parsePersonOrder(candidate PersonOrderCandidate) (PersonOrder, string) {
	ask := candidate.Ask
	order := PersonOrder{AskID: ask.ID, AnswerEventID: candidate.AnswerEventID}
	if ask.IssueKey != nil {
		order.Link = "dispatch://" + *ask.IssueKey + "/ask/" + ask.ID
	}
	if ask.Answer != nil {
		order.AnsweredAt = ask.Answer.At
		if len(ask.Answer.Selected) == 1 {
			order.Decision = PersonOrderDecision(ask.Answer.Selected[0])
		}
	}
	if ask.IssueKey == nil || *ask.IssueKey == "" {
		return order, "order ask is on no issue"
	}
	line, _, _ := strings.Cut(ask.Question, "\n")
	parts := personOrderLine.FindStringSubmatch(line)
	if parts == nil {
		return order, "invalid order question"
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil || number <= 0 {
		return order, "invalid pull request number"
	}
	order.Number, order.Head = number, strings.ToLower(parts[2])
	if candidate.ReadError != "" {
		return order, "unreadable ask: " + candidate.ReadError
	}
	if ask.Kind != "question" || ask.State != "answered" || ask.Answer == nil {
		return order, "not an answered question"
	}
	answer := ask.Answer
	if len(ask.Options) != 3 {
		return order, "order must offer exactly three options"
	}
	options := map[string]bool{string(PersonOrderNext): false, string(PersonOrderAtRank): false, string(PersonOrderKeepHold): false}
	for _, option := range ask.Options {
		seen, found := options[option.Label]
		if !found || seen {
			return order, "invalid order options"
		}
		options[option.Label] = true
	}
	if answer.Text != nil && *answer.Text != "" {
		return order, "answer has text"
	}
	if len(answer.Selected) != 1 || !options[answer.Selected[0]] {
		return order, "answer must select exactly one order option"
	}
	actor := candidate.AnswerActor
	if answer.At.IsZero() || answer.User == "" || actor.Kind != "user" || !actor.Proven || model.CanonicalLogin(actor.ID) != model.CanonicalLogin(answer.User) {
		return order, "answering person is not proven"
	}
	if !reflect.DeepEqual(actor.Act, answer.Act) || !answer.Act.Holds(model.ScopeApprove) {
		return order, "answer was not made with approve scope"
	}
	return order, ""
}

func SelectPersonOrders(candidates []PersonOrderCandidate) (map[int]PersonOrder, []PersonOrderResult) {
	selected := make(map[int]PersonOrder)
	results := make([]PersonOrderResult, len(candidates))
	for i, candidate := range candidates {
		order, reason := parsePersonOrder(candidate)
		results[i] = PersonOrderResult{Candidate: candidate, Order: order, AnswerEventID: candidate.AnswerEventID, Reason: reason}
		if reason != "" {
			continue
		}
		previous, found := selected[order.Number]
		if !found || order.AnsweredAt.After(previous.AnsweredAt) ||
			(order.AnsweredAt.Equal(previous.AnsweredAt) && order.AnswerEventID > previous.AnswerEventID) ||
			(order.AnsweredAt.Equal(previous.AnsweredAt) && order.AnswerEventID == previous.AnswerEventID && order.AskID > previous.AskID) {
			selected[order.Number] = order
		}
	}
	for i := range results {
		result := &results[i]
		if result.Reason == "" && selected[result.Order.Number].AskID != result.Order.AskID {
			result.Reason = fmt.Sprintf("superseded by ask %s", selected[result.Order.Number].AskID)
		}
	}
	return selected, results
}
