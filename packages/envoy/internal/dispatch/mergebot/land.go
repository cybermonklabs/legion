package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errPeerReadPending = errors.New("the window is waiting for another pull request's facts")

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member) error {
	idx := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == member.Number })
	if idx < 0 {
		return fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	pr := seen.snapshot.PullRequests[idx]
	if pr.Head != member.Head || pr.ChecksHead != member.Head {
		return fmt.Errorf("member #%d head or checks changed", member.Number)
	}
	admission, found := memberAdmission(seen.evaluation, member.Number, member.Head)
	peerRead := (!found || admission.Kind == mergewindow.NotJudged) && peerReadPending(seen.evaluation, member, b.now)
	gate := &admission
	if peerRead {
		gate = nil
	} else if !found {
		return fmt.Errorf("member #%d has no current window admission", member.Number)
	}
	if r := readyAtSnapshot(pr, gate, IssueResults{Read: true}, seen.snapshot); !r.Ready {
		return fmt.Errorf("member #%d is not ready: %s", member.Number, readinessFact(r))
	}
	results, err := b.readIssue(ctx, s.Repo, pr, member.Head, mergewindow.BaseHeads(seen.snapshot)[pr.BaseRef])
	if err != nil {
		return fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	}
	if r := readyAtSnapshot(pr, gate, results, seen.snapshot); !r.Ready {
		return fmt.Errorf("member #%d is not ready: %s", member.Number, readinessFact(r))
	}
	if peerRead {
		return errPeerReadPending
	}
	return nil
}
