package workflowstore

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// CarryBase is the base that a carry to a pull request's head is read against (spec R41: main, or,
// for a pull request whose base is another branch, that branch). Ref is the base branch that the
// pull request's stored head row names, SHA the commit of that branch that Dispatch holds, and
// Unread says why Dispatch holds none. Retry marks an Unread that a later read of GitHub can
// answer: two events of one second named different base branches of the pull request.
type CarryBase struct {
	Ref    string
	SHA    string
	Unread string
	Retry  bool
}

// carryBaseQuery reads, for the stored head row of $1#$2 (one row, whatever the case spelling of its
// repository: pull_request_heads_one_row): its base branch; whether two events of one second named
// different base branches of it (base_sha_unordered); the base commit on the row where the row read
// it at its current head, base branch and event, the four conditions that taskPullEvidenceQuery
// trusts it under; the repository's default branch; that branch's commit as the readiness reader
// takes it (workflow_task_readiness_base_tip: the window's base_sha unless a newer pushed tip of the
// branch is kept); whether a pushed tip of the base branch is kept and which; and the heads of the
// open pull requests of the repository whose head branch is the base branch and whose row holds a
// repository proof at its current head and event.
const carryBaseQuery = `
	with pr as (
		select h.repo, h.base_ref, h.base_sha_unordered,
		       case when not h.base_sha_unordered and h.base_sha_head = h.head_sha and h.base_sha_ref = h.base_ref
		                 and h.base_sha_event_at is not distinct from h.event_at
		            then coalesce(h.base_sha, '') else '' end as row_base
		from pull_request_heads h
		where lower(h.repo) = lower($1) and h.number = $2
	)
	select pr.base_ref, pr.base_sha_unordered, pr.row_base,
	       coalesce(` + store.RepositoryDefaultBranch + `, ''),
	       coalesce(workflow_task_readiness_base_tip(pr.base_ref, tip.sha, tip.observed_at,
	           r.default_branch, coalesce(r.base_sha, ''), greatest(r.read_at, r.base_moved_at)), ''),
	       tip.repo is not null, coalesce(tip.sha, ''),
	       array(select h.head_sha from pull_request_heads h` + taskPullRepositoryJoins + `
	             where lower(h.repo) = lower(pr.repo) and h.state = 'open' and h.head_ref = pr.base_ref
	               and (` + taskPullRepositoryProof + `) is true
	             order by h.number)
	from pr
	left join merge_window_repositories r on r.repo = lower(pr.repo)
	left join repository_default_branches b on b.repo = lower(pr.repo)
	left join workflow_task_readiness_base_tips tip on tip.repo = lower(pr.repo) and tip.base_ref = pr.base_ref`

// ReadCarryBase reads the base that a carry to the stored head of repo#number is read against. It
// is the one base lookup of such a carry. On the repository's default branch the base is the
// branch's commit as the readiness reader takes it: the window's base_sha, unless a newer pushed tip
// of that branch is kept (workflow_task_readiness_base_tips). On another branch it is the stored head
// of the one open pull request of the same repository whose head branch is that branch, where that
// row holds a repository proof at its current head and event, so never a fork's pull request of the
// same branch name nor a row whose head no read has proven, and where the newest kept pushed tip of
// that branch, if one is kept, is that head. Where no such pull request is open, it is the commit
// that Dispatch holds for the branch (spec R41): the newest kept pushed tip of the branch, or the
// base commit on repo#number's own row where the row read it at its current head, base branch and
// event, and the two agree where both are held. Every other base is unread, and its Unread says why:
// no stored row, no base branch, two events of one second that named different base branches (a
// read of GitHub answers it, so Retry is set), no default branch, no commit of the default branch or
// the all-zero commit that a push deleting the branch writes, two such pull requests, a kept tip
// that a push deleting the branch cleared, that a later push moved to another commit before the
// pull request's row read it, or that the row's base commit disagrees with, or no commit held at all.
func ReadCarryBase(ctx context.Context, q store.Queryer, repo string, number int) (CarryBase, error) {
	var (
		base                          CarryBase
		unordered                     bool
		rowBase, defaultBranch, trunk string
		tipKept                       bool
		tip                           string
		stacked                       []string
	)
	err := q.QueryRow(ctx, carryBaseQuery, repo, number).Scan(&base.Ref, &unordered, &rowBase, &defaultBranch, &trunk, &tipKept, &tip, &stacked)
	if errors.Is(err, pgx.ErrNoRows) {
		return CarryBase{Unread: fmt.Sprintf("Dispatch holds no head of %s#%d", repo, number)}, nil
	}
	if err != nil {
		return CarryBase{}, fmt.Errorf("read the carry base of %s#%d: %w", repo, number, err)
	}
	switch {
	case base.Ref == "":
		base.Unread = fmt.Sprintf("the stored head of %s#%d names no base branch", repo, number)
	case unordered:
		base.Unread = fmt.Sprintf("two events of one second named different base branches of %s#%d, so its base branch is unread until GitHub is read again", repo, number)
		base.Retry = true
	case defaultBranch == "":
		base.Unread = fmt.Sprintf("Dispatch holds no default branch of %s", repo)
	case base.Ref == defaultBranch:
		base.SHA = trunk
	case len(stacked) > 1:
		base.Unread = fmt.Sprintf("%d open pull requests of %s with a proven head have the head branch %s", len(stacked), repo, base.Ref)
	case tipKept && tip == "":
		base.Unread = fmt.Sprintf("a push deleted %s", base.Ref)
	case len(stacked) == 1 && tipKept && tip != stacked[0]:
		base.Unread = fmt.Sprintf("the newest push of %s is not the stored head %s of its pull request", base.Ref, stacked[0])
	case len(stacked) == 1:
		base.SHA = stacked[0]
	case tipKept && rowBase != "" && rowBase != tip:
		base.Unread = fmt.Sprintf("the newest push of %s is %s, and %s#%d read its base at %s", base.Ref, tip, repo, number, rowBase)
	case tipKept:
		base.SHA = tip
	case rowBase != "":
		base.SHA = rowBase
	default:
		base.Unread = fmt.Sprintf("no open pull request of %s with a proven head has the head branch %s, and Dispatch holds no push of it nor a base commit of %s#%d", repo, base.Ref, repo, number)
	}
	if base.Unread == "" && (!commitid.Valid(base.SHA) || commitid.Zero(base.SHA)) {
		base.SHA, base.Unread = "", fmt.Sprintf("Dispatch holds no commit of %s", base.Ref)
	}
	return base, nil
}
