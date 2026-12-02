// Package prclose closes stale pull requests during Dispatch's delivery reconcile.
package prclose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closesPerPass     = 5
	freshReadsPerPass = 20
)

// ownCommentEcho is how far after its own comment an idle retry treats GitHub's updated_at
// as an echo of that comment. GitHub can write a pull request's updated_at up to a second
// after a comment's created_at.
// A person who changes the pull request within this minute can still reopen it after the
// retry closes it; reopening counts as a change under R2. A shorter allowance can leave
// the pull request open under a comment that says it closed, then post again seven days later.
const ownCommentEcho = time.Minute

// Closer closes stale pull requests under the delivery reconcile's lease.
type Closer struct {
	pool       *store.Pool
	github     *githubapp.Client
	broker     *events.Broker
	attributor *delivery.Attributor
	envoy      *envoy.Client
}

// New builds the delivery close step. With no Envoy client, R2 does not close any pull requests.
func New(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *envoy.Client) *Closer {
	return &Closer{pool: pool, github: github, broker: broker, attributor: attributor, envoy: envoyClient}
}

var _ delivery.PullRequestCloses = (*Closer)(nil)

type pass struct {
	*Closer
	now                                                                                         time.Time
	envoyUnavailable                                                                            bool
	tokens                                                                                      map[string]string // empty means the repository was refused for a missing grant
	unreadableRepos                                                                             map[string]struct{}
	missingGrants                                                                               map[int64]struct{}
	appID                                                                                       int64
	appBot                                                                                      string
	appIdentityErr                                                                              error
	reads, closes, rateLimits, missing, unreadable, githubRefusals, forks, unwritable, rejudged int
}

// ClosePass limits GitHub reads and writes during both the first sweep and later passes.
// A rate limit stops the pass (R3); a missing grant leaves the rest of the repositories eligible (R5).
func (c *Closer) ClosePass(ctx context.Context, now time.Time) error {
	p := pass{Closer: c, now: now, envoyUnavailable: c.envoy == nil}
	rows, err := c.candidates(ctx, now)
	defer func() {
		slog.InfoContext(ctx, "dispatch pull request close: pass",
			"candidates", len(rows), "fresh_reads", p.reads, "closes", p.closes,
			"rate_limit", p.rateLimits, "missing_grant", p.missing, "unreadable", p.unreadable, "github_refusal", p.githubRefusals,
			"fork", p.forks, "unwritable", p.unwritable, "rejudge", p.rejudged)
	}()
	if err != nil {
		return err
	}
	for _, row := range rows {
		if p.closes == closesPerPass || p.reads == freshReadsPerPass {
			break
		}
		if err := p.try(ctx, row); err != nil {
			if limited, ok := githubapp.AsRateLimit(err); ok {
				return limited
			}
			return fmt.Errorf("close %s PR #%d: %w", row.repo, row.number, err)
		}
	}
	return nil
}

func (p *pass) try(ctx context.Context, row candidate) error {
	key := strings.ToLower(row.repo)
	// An attempt can still need repair or cleanup even without the write grant.
	if token, known := p.tokens[key]; row.attempt.id == 0 && known && token == "" {
		p.missing++
		return nil
	}
	if _, known := p.unreadableRepos[key]; known {
		p.unreadable++
		return nil
	}
	if row.attempt.id == 0 {
		// Save a fresh read for a new candidate that can still qualify.
		if row.rule == ruleIdle && p.envoyUnavailable {
			return nil
		}
		ok, err := p.eligible(ctx, &row)
		if errors.Is(err, envoy.ErrUnavailable) {
			return nil
		}
		if err != nil || !ok {
			return err
		}
	}
	p.reads++
	head, answered, err := p.attributor.FreshPullRequestHead(ctx, p.pool, p.github, p.broker, row.repo, row.number, p.now)
	if err != nil {
		return p.githubRefusal(ctx, row, "read the pull request", err)
	}
	if !answered {
		owner, repo, err := refs.SplitGitHubRepo(row.repo)
		if err != nil {
			return err
		}
		installed, err := p.github.Installed(ctx, owner, repo)
		if err != nil {
			return p.githubRefusal(ctx, row, "check the repository's installation", err)
		}
		if !installed {
			if p.unreadableRepos == nil {
				p.unreadableRepos = make(map[string]struct{})
			}
			p.unreadableRepos[key] = struct{}{}
			p.unreadable++
			return nil
		}
		return p.githubRefusal(ctx, row, "read the pull request", errors.New("GitHub did not return a pull request"))
	}
	// A fork, including one whose repository GitHub no longer names, is outside R1 and R2.
	if head.FromFork() {
		p.forks++
		slog.DebugContext(ctx, "dispatch pull request close: fork", "repo", row.repo, "number", row.number, "head_repo", head.HeadRepository)
		return p.abandonAttempt(ctx, row)
	}
	if head.Locked || head.BaseArchived {
		p.unwritable++
		return p.abandonAttempt(ctx, row)
	}
	if !strings.EqualFold(head.Repo, row.repo) || head.Number != row.number {
		p.rejudged++
		return nil
	}
	owner, repo, err := refs.SplitGitHubRepo(head.Repo)
	if err != nil {
		return err
	}
	if head.URL != "" {
		row.url = head.URL
	}
	// Recover a POST whose answer was lost before re-judging. On idle retries its
	// comment may explain a new updated_at.
	probed := row.attempt.id != 0 && row.attempt.commentID == nil
	commentURL := ""
	if probed {
		comment, err := p.findCloseComment(ctx, row, owner, repo)
		if err != nil {
			return p.githubRefusal(ctx, row, "find the close comment", err)
		}
		if comment.ID != 0 {
			if err := p.recordComment(ctx, &row, comment); err != nil {
				return err
			}
			commentURL = comment.HTMLURL
		}
	}
	if head.IssueKey == nil || *head.IssueKey != row.issue {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	if head.State == "closed" && row.attempt.commentID != nil {
		// A completed GitHub close belongs to its original entry, even if the issue has moved.
		if row.rule != ruleIdle {
			row.status = row.rule
		}
		return p.finish(ctx, row, commentURL)
	}
	if head.State != "open" || !row.acceptFreshTime(head.EventAt, p.now) {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	ok, err := p.eligible(ctx, &row)
	if errors.Is(err, envoy.ErrUnavailable) {
		return nil
	}
	if err != nil {
		return err
	}
	if !ok {
		p.rejudged++
		return p.abandonAttempt(ctx, row)
	}
	if row.rule == ruleIdle && row.attempt.id == 0 {
		row.idleSince, row.enteredAt = head.EventAt, *head.EventAt
	}
	token, err := p.closeToken(ctx, row, key, owner, repo)
	if err != nil || token == "" {
		return err
	}
	inserted := false
	if row.attempt.id == 0 {
		ok, inserted, err = p.recordAttempt(ctx, &row)
		if err != nil || !ok {
			return err
		}
	}
	if row.attempt.commentID == nil {
		var comment githubapp.IssueComment
		if !probed && !inserted {
			comment, err = p.findCloseComment(ctx, row, owner, repo)
			if err != nil {
				return p.githubRefusal(ctx, row, "find the close comment", err)
			}
		}
		if comment.ID == 0 {
			comment, err = p.github.CreateIssueComment(ctx, token, owner, repo, row.number, row.commentBody())
			if err != nil {
				return p.githubWriteRefusal(ctx, row, "post the close comment", err)
			}
			if err := checkCommentReceipt(comment); err != nil {
				return p.githubRefusal(ctx, row, "read the close comment receipt", err)
			}
		}
		if err := p.recordComment(ctx, &row, comment); err != nil {
			return err
		}
		commentURL = comment.HTMLURL
	}
	if err := p.github.ClosePullRequest(ctx, token, owner, repo, row.number); err != nil {
		return p.githubWriteRefusal(ctx, row, "close the pull request", err)
	}
	return p.finish(ctx, row, commentURL)
}

// acceptFreshTime uses GitHub's timestamp, not the old cached time, for a new idle attempt (R2, R3).
// A retry allows GitHub's update in response to the pass's own comment.
func (row *candidate) acceptFreshTime(updated *time.Time, now time.Time) bool {
	if row.rule != ruleIdle {
		return true
	}
	if updated == nil {
		return false
	}
	cutoff := now.Add(-idleAfter)
	if row.attempt.id == 0 {
		return updated.Before(cutoff)
	}
	if !row.idleSince.Before(cutoff) {
		return false
	}
	if row.attempt.commentedAt != nil {
		return !updated.After(row.attempt.commentedAt.Add(ownCommentEcho))
	}
	return updated.Equal(*row.idleSince)
}

// eligible checks that the store still covers this entry before and after the GitHub read (R3).
// An unavailable Envoy listener prevents later R2 closes in this pass, not R1 closes (R2).
func (p *pass) eligible(ctx context.Context, row *candidate) (bool, error) {
	ok, err := p.storeEligible(ctx, row, p.now)
	if err != nil || !ok || row.rule != ruleIdle {
		return ok, err
	}
	if p.envoyUnavailable {
		return false, envoy.ErrUnavailable
	}
	if row.claim == nil || row.claim.Kind != "session" {
		return true, nil
	}
	session, err := p.envoy.Session(ctx, row.claim.ID)
	switch {
	case errors.Is(err, envoy.ErrNotFound):
		return true, nil
	case errors.Is(err, envoy.ErrUnavailable):
		p.envoyUnavailable = true
		slog.WarnContext(ctx, "dispatch pull request close: no more idle closes; cannot read session liveness",
			"repo", row.repo, "number", row.number, "error", err)
		return false, envoy.ErrUnavailable
	case err != nil:
		return false, err
	default:
		// An unknown state is not evidence that the claim holder is gone.
		return session.State == envoy.StateGone, nil
	}
}

// closeToken keeps the write token scoped to one repository and pass (R5). A missing grant is
// logged once per installation, even when several of its repositories need the permission.
func (p *pass) closeToken(ctx context.Context, row candidate, key, owner, repo string) (string, error) {
	if token, ok := p.tokens[key]; ok {
		if token == "" {
			p.missing++
		}
		return token, nil
	}
	token, _, err := p.github.RepositoryPullRequestsToken(ctx, owner, repo)
	var missing *githubapp.PullRequestsGrantError
	if errors.As(err, &missing) {
		if p.missingGrants == nil {
			p.missingGrants = make(map[int64]struct{})
		}
		if _, logged := p.missingGrants[missing.InstallationID]; !logged {
			slog.WarnContext(ctx, "dispatch pull request close: installation lacks pull_requests: write",
				"repo", row.repo, "installation", missing.InstallationID)
			p.missingGrants[missing.InstallationID] = struct{}{}
		}
		p.missing++
	} else if err != nil {
		return "", p.githubRefusal(ctx, row, "mint the close token", err)
	}
	if p.tokens == nil {
		p.tokens = make(map[string]string)
	}
	p.tokens[key] = token
	return token, nil
}

func (p *pass) githubRefusal(ctx context.Context, row candidate, operation string, err error) error {
	if limited, ok := githubapp.AsRateLimit(err); ok {
		p.rateLimits++
		return limited
	}
	p.githubRefusals++
	slog.WarnContext(ctx, "dispatch pull request close: could not "+operation, "repo", row.repo, "number", row.number, "error", err)
	return nil
}

// githubWriteRefusal defers a retry only when GitHub refused a write with a non-limit status.
func (p *pass) githubWriteRefusal(ctx context.Context, row candidate, operation string, err error) error {
	if limit := p.githubRefusal(ctx, row, operation, err); limit != nil {
		return limit
	}
	var status *githubapp.StatusError
	if !errors.As(err, &status) {
		return nil
	}
	_, err = p.pool.Exec(ctx, `update pull_request_closes set refused_at = now() where id = $1`, row.attempt.id)
	return err
}

func (p *pass) finish(ctx context.Context, row candidate, commentURL string) error {
	if commentURL == "" {
		commentURL = row.commentURL()
	}
	recorded, err := p.recordClose(ctx, row, commentURL)
	if recorded {
		p.closes++
	}
	return err
}
