package delivery

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// ForwardMergeReader asks the conflict worker which commits add only merges to which
// ((*conflicts.Client).ForwardMerges).
type ForwardMergeReader interface {
	ForwardMerges(ctx context.Context, req conflicts.ForwardMergeRequest) (conflicts.ForwardMergeResponse, error)
}

// ContentsTokenSource mints a token that reads the contents of one repository, which the
// conflict worker fetches that repository with.
type ContentsTokenSource func(ctx context.Context, owner, repo string) (token string, expires time.Time, err error)

const (
	// approvalCarryFact names a carry left unread in the reconcile's unread log.
	approvalCarryFact = "github_readiness_approval_carry"
	// approvalCarryReadTimeout bounds one question to the conflict worker.
	approvalCarryReadTimeout = 45 * time.Second
	// approvalCarryPassBudget bounds the time one pass (one windowPassCost) spends on carry
	// questions to the conflict worker, all its repositories together. A question waits no longer
	// than the budget has left, and the pass asks nothing more once what is left is within the
	// worker's deadline margin, inside which the worker answers every pair late.
	approvalCarryPassBudget = time.Minute
	// approvalCarryMemoLimit bounds the decided answers kept between passes.
	approvalCarryMemoLimit = 4096
)

type approvalCarry struct {
	worker ForwardMergeReader
	tokens ContentsTokenSource

	mu      sync.Mutex
	token   map[string]approvalCarryToken
	answers map[approvalCarryKey]bool
}

type approvalCarryToken struct {
	value   string
	expires time.Time
}

type approvalCarryKey struct{ repo, base, from, to string }

// WithApprovalCarry has the readiness read count an approval at an earlier commit of a pull
// request as an approval at its head where the conflict worker answers that the head adds only
// merges of the base to that commit (conflicts.ForwardMergeAnswer.CarriesApproval). tokens mints
// the contents token the worker fetches with. A nil worker or tokens carries no approval.
func (r *WindowReconcile) WithApprovalCarry(worker ForwardMergeReader, tokens ContentsTokenSource) *WindowReconcile {
	r.carry = nil
	if worker != nil && tokens != nil {
		r.carry = &approvalCarry{worker: worker, tokens: tokens}
	}
	return r
}

// carriedApprovals answers which commits of p's earlier approvals the readiness counts at p's
// head (currentHeadApprovals). It carries none where the reconcile has no carry, where GitHub's
// review decision is not APPROVED, where the base's rules were not read or want an approval after
// the last push, or where no approval is at an earlier commit. A question the worker or the token
// source fails carries nothing, and the reconcile's unread log says why.
func (r *WindowReconcile) carriedApprovals(ctx context.Context, repo windowRepo, p windowGitHubPull,
	o *mergewindow.GitHubReadiness, cost *windowPassCost) func(commit string) bool {
	c := r.carry
	if c == nil || o == nil || o.Review != "APPROVED" || o.NonCandidate || o.Rules == nil ||
		o.Rules.Reviews.LastPushApproval || o.Base == "" || p.Head == "" {
		return nil
	}
	var earlier []string
	for _, review := range p.Reviews.Nodes {
		if review.State == "APPROVED" && review.Commit.OID != "" && review.Commit.OID != p.Head &&
			!slices.Contains(earlier, review.Commit.OID) {
			earlier = append(earlier, review.Commit.OID)
		}
	}
	if len(earlier) == 0 {
		return nil
	}
	carried := make(map[string]bool, len(earlier))
	var pairs []conflicts.ForwardMergePair
	c.mu.Lock()
	for _, from := range earlier {
		if carries, known := c.answers[approvalCarryKey{repo.full, o.Base, from, p.Head}]; known {
			carried[from] = carries
		} else {
			pairs = append(pairs, conflicts.ForwardMergePair{From: from, To: p.Head})
		}
	}
	c.mu.Unlock()
	if len(pairs) != 0 {
		r.askApprovalCarry(ctx, repo, p.Number, o.Base, pairs, carried, cost)
	}
	return func(commit string) bool { return carried[commit] }
}

// askApprovalCarry asks the conflict worker pairs against base and writes each decided answer to
// carried and to the memo. After a failure of the token source or of the worker itself, the pass
// asks no more.
func (r *WindowReconcile) askApprovalCarry(ctx context.Context, repo windowRepo, number int, base string,
	pairs []conflicts.ForwardMergePair, carried map[string]bool, cost *windowPassCost) {
	c := r.carry
	if cost.approvalCarryUnread != "" {
		cost.leftUnread(repo.full, number, cost.approvalCarryUnread, approvalCarryFact)
		return
	}
	token, err := c.contentsToken(ctx, repo, r.clock.Now())
	if err != nil {
		cost.approvalCarryUnread = "the conflict worker's contents token: " + err.Error()
		cost.leftUnread(repo.full, number, cost.approvalCarryUnread, approvalCarryFact)
		return
	}
	askCtx, cancel := r.clock.WithTimeout(ctx, approvalCarryReadTimeout)
	defer cancel()
	res, err := c.worker.ForwardMerges(askCtx, conflicts.ForwardMergeRequest{Repo: repo.full, FetchToken: token, Base: base, Pairs: pairs})
	if err != nil {
		cost.approvalCarryUnread = "the conflict worker's forward-merge answer: " + err.Error()
		cost.leftUnread(repo.full, number, cost.approvalCarryUnread, approvalCarryFact)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i, answer := range res.Answers {
		if i >= len(pairs) || answer.Pair != pairs[i] {
			continue
		}
		carries, decided := answer.CarriesApproval()
		if !decided {
			if answer.Error != "" && err == nil {
				cost.leftUnread(repo.full, number, answer.Error, approvalCarryFact)
			}
			continue
		}
		carried[answer.Pair.From] = carries
		if c.answers == nil || len(c.answers) >= approvalCarryMemoLimit {
			c.answers = make(map[approvalCarryKey]bool)
		}
		c.answers[approvalCarryKey{repo.full, base, answer.Pair.From, answer.Pair.To}] = carries
	}
}

// contentsToken returns the repository's contents token, minting a new one where the kept one
// ends within a minute of now.
func (c *approvalCarry) contentsToken(ctx context.Context, repo windowRepo, now time.Time) (string, error) {
	c.mu.Lock()
	kept := c.token[repo.full]
	c.mu.Unlock()
	if now.Before(kept.expires.Add(-time.Minute)) {
		return kept.value, nil
	}
	value, expires, err := c.tokens(ctx, repo.owner, repo.name)
	if err != nil {
		return "", err
	}
	if value == "" {
		return "", errors.New("the contents token source returned no token")
	}
	c.mu.Lock()
	if c.token == nil {
		c.token = make(map[string]approvalCarryToken)
	}
	c.token[repo.full] = approvalCarryToken{value, expires}
	c.mu.Unlock()
	return value, nil
}
