package mergebot

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

var errPeerReadPending = errors.New("the window is waiting for facts that decide admission")

func (b *Bot) landingMemberReady(ctx context.Context, s Staging, seen evaluated, member Member) (restsOnCI bool, named []int, err error) {
	idx := slices.IndexFunc(seen.snapshot.PullRequests, func(p mergewindow.PullRequest) bool { return p.Number == member.Number })
	if idx < 0 {
		return false, []int{}, fmt.Errorf("member #%d is absent from the latest window read", member.Number)
	}
	pr := seen.snapshot.PullRequests[idx]
	if pr.Head != member.Head || pr.ChecksHead != member.Head {
		return false, []int{}, fmt.Errorf("member #%d head or checks changed", member.Number)
	}
	r, restsOnCI, err := b.readStagedMember(ctx, s.Repo, &seen, pr, member, nil)
	switch {
	case err == errPeerReadPending:
		return false, nil, err
	case err == errNoWindowAdmission:
		return false, []int{}, fmt.Errorf("member #%d has no current window admission", member.Number)
	case err != nil:
		return false, nil, fmt.Errorf("member #%d issue facts are unreadable: %w", member.Number, err)
	case !r.Ready:
		fact, others := readinessFact(r)
		return false, others, fmt.Errorf("member #%d is not ready: %s", member.Number, fact)
	}
	return restsOnCI, nil, nil
}
