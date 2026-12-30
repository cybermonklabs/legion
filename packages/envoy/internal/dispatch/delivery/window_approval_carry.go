package delivery

import (
	"context"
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
// the last push, or where no approval is at an earlier commit.
func (r *WindowReconcile) carriedApprovals(ctx context.Context, repo windowRepo, p windowGitHubPull,
	o *mergewindow.GitHubReadiness, cost *windowPassCost) func(commit string) bool {
	return nil
}
