package mergebot

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

type personOrderWorker interface {
	ForwardMerges(context.Context, conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error)
}

func personOrderHeadCovered(ctx context.Context, repo, base, from, to string, worker personOrderWorker, tokens StagingTokens) (bool, error) {
	if from == "" || to == "" || base == "" {
		return false, errors.New("order coverage has an unread head or base")
	}
	if from == to {
		return true, nil
	}
	if worker == nil || tokens == nil {
		return false, errors.New("order coverage worker or token is unavailable")
	}
	// The fetch writes nothing, so it takes the plain access.
	access, err := tokens.StagingAccess(ctx, repo, false)
	if err != nil {
		return false, err
	}
	pair := conflicts.ForwardMergePair{From: from, To: to}
	answer, err := worker.ForwardMerges(githubrate.WithCaller(ctx, GitHubCaller), conflicts.ForwardMergeRequest{
		Repo: repo, FetchToken: access.Token, Proxy: access.Proxy, Base: base, Pairs: []conflicts.ForwardMergePair{pair},
	})
	if err != nil {
		return false, err
	}
	if len(answer.Answers) != 1 || answer.Answers[0].Pair != pair || answer.Answers[0].Error != "" {
		return false, errors.New("order coverage worker returned an unread answer")
	}
	return answer.Answers[0].BaseMergesOnly || answer.Answers[0].ForwardMergeOnly, nil
}

// PersonOrderReader reads the answered order asks with Dispatch's judgement of who answered each
// (asks.OrderAnswers, which cmd/dispatch's merge bot store wraps). A Bot whose Store lacks it
// follows no order, so the window's hold stands.
type PersonOrderReader interface {
	PersonOrderCandidates(context.Context) ([]PersonOrderCandidate, error)
}

type PersonOrderStore interface {
	RecordPersonOrder(context.Context, PersonOrderJournal) error
}

func (b *Bot) readPersonOrders(ctx context.Context, repo string, seen evaluated) (map[int]PersonOrderPlacement, []PersonOrderResult, error) {
	orders, ok := b.Store.(PersonOrderReader)
	if b.Modes.Of(repo) != ModeLand || repo != "cybermonklabs/legion" || !ok {
		return nil, nil, nil
	}
	candidates, err := orders.PersonOrderCandidates(ctx)
	if err != nil {
		return nil, nil, err
	}
	_, results := SelectPersonOrders(candidates)
	placements := make(map[int]PersonOrderPlacement)
	worker, _ := b.Builder.(personOrderWorker)
	for i := range results {
		r := &results[i]
		if r.Reason != "" {
			continue
		}
		o := r.Order
		if o.Decision == PersonOrderKeepHold {
			r.Reason = "the person kept the hold"
			continue
		}
		var head string
		for _, pr := range seen.snapshot.PullRequests {
			if pr.Number == o.Number {
				head = pr.Head
				break
			}
		}
		if head == "" {
			r.Reason = "pull request head is not in the window snapshot"
			continue
		}
		covered, err := personOrderHeadCovered(ctx, repo, seen.snapshot.BaseSHA, o.Head, head, worker, b.Tokens)
		if err != nil {
			r.Reason, r.ProofUnread = "head proof was unreadable: "+err.Error(), true
			continue
		}
		if !covered {
			r.Reason = "the current head is not covered"
			continue
		}
		placements[o.Number] = PersonOrderPlacement{Head: head, Next: o.Decision == PersonOrderNext, Link: o.Link}
	}
	return placements, results, nil
}

// journalPersonOrders records each read order whose outcome this read decided. outcome answers
// whether the order's pull request was followed or why not; known is false where this read says
// nothing of it (another member's recheck, or a pull request no longer on the admission list).
func (b *Bot) journalPersonOrders(ctx context.Context, repo string, results []PersonOrderResult, placements map[int]PersonOrderPlacement, outcome func(number int) (followed bool, reason string, known bool)) error {
	if len(results) == 0 {
		return nil
	}
	store, ok := b.Store.(PersonOrderStore)
	if !ok {
		return errors.New("person order journal is unavailable")
	}
	for _, result := range results {
		order := result.Order
		entry := PersonOrderJournal{
			Repo: repo, AskID: order.AskID, AnswerEventID: order.AnswerEventID, Number: order.Number,
			OrderedHead: order.Head, Choice: order.Decision, Reason: result.Reason,
		}
		if placement, covered := placements[order.Number]; covered && result.Reason == "" {
			entry.CoveredHead = placement.Head
			followed, reason, known := outcome(order.Number)
			if !known {
				continue
			}
			entry.Followed, entry.Reason = followed, reason
		}
		if err := store.RecordPersonOrder(ctx, entry); err != nil {
			return err
		}
	}
	return nil
}
