package prclose

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/prclose/prclosestore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	closesPerPass     = 5
	freshReadsPerPass = 20
)

const ownCommentEcho = time.Minute

type Closer struct {
	pool       *store.Pool
	records    *prclosestore.Store
	github     *githubapp.Client
	broker     *events.Broker
	attributor *delivery.Attributor
	envoy      *envoy.Client
}

func New(pool *store.Pool, github *githubapp.Client, broker *events.Broker, attributor *delivery.Attributor, envoyClient *envoy.Client) *Closer {
	return &Closer{pool: pool, records: prclosestore.New(pool, broker), github: github, broker: broker, attributor: attributor, envoy: envoyClient}
}

var _ delivery.PullRequestCloses = (*Closer)(nil)

type pass struct {
	*Closer
	now                                                                                                     time.Time
	envoyUnavailable                                                                                        bool
	tokens                                                                                                  map[string]string
	missingOwners                                                                                           map[string]struct{}
	unreadableRepos                                                                                         map[string]struct{}
	missingGrants                                                                                           map[int64]struct{}
	appID                                                                                                   int64
	appBot                                                                                                  string
	appIdentityErr                                                                                          error
	reads, eventReads, closes, rateLimits, missing, unreadable, githubRefusals, forks, unwritable, rejudged int
	incomplete, commitReadRefused                                                                           int
}

func (c *Closer) ClosePass(ctx context.Context, now time.Time) error {
	p := pass{Closer: c, now: now, envoyUnavailable: c.envoy == nil}
	rows, err := c.records.Candidates(ctx, now.Add(-backlogWait), now.Add(-idleAfter), c.envoy != nil)
	defer func() {
		slog.InfoContext(ctx, "dispatch pull request close: pass",
			"candidates", len(rows), "fresh_reads", p.reads, "event_reads", p.eventReads, "closes", p.closes,
			"rate_limit", p.rateLimits, "missing_grant", p.missing, "unreadable", p.unreadable, "github_refusal", p.githubRefusals,
			"fork", p.forks, "unwritable", p.unwritable, "rejudge", p.rejudged, "incomplete", p.incomplete,
			"commit_read_refused", p.commitReadRefused)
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
			return fmt.Errorf("close %s PR #%d: %w", row.Repo, row.Number, err)
		}
	}
	return nil
}

func (p *pass) try(ctx context.Context, row candidate) error {
	owner, repo, err := refs.SplitGitHubRepo(row.Repo)
	if err != nil {
		return err
	}
	key, ownerKey := strings.ToLower(row.Repo), strings.ToLower(owner)
	if _, missing := p.missingOwners[ownerKey]; missing && row.StoredHeadState != "closed" && !row.Attempt.CloseSent {
		p.missing++
		return nil
	}
	if _, known := p.unreadableRepos[key]; known {
		p.unreadable++
		return nil
	}
	if row.Attempt.ID == 0 {
		if row.Rule == ruleIdle && p.envoyUnavailable {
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
	head, answered, err := p.attributor.FreshPullRequestHead(ctx, p.pool, p.github, p.broker, row.Repo, row.Number, p.now)
	if err != nil {
		return p.githubRefusal(ctx, row, "read the pull request", err)
	}
	if !answered {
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
	if !strings.EqualFold(head.Repo, row.Repo) || head.Number != row.Number {
		p.rejudged++
		return nil
	}
	if head.URL != "" {
		row.URL = head.URL
	}
	commentURL := ""
	if row.Attempt.ID != 0 {
		var ok bool
		commentURL, ok, err = p.recoverComment(ctx, &row, owner, repo)
		if err != nil || !ok {
			return err
		}
		if row.Attempt.CommentID != nil && (head.State == "closed" || (head.State == "open" && row.Attempt.CloseSent)) {
			ours, err := p.appClose(ctx, row, owner, repo, head.State == "closed")
			if err != nil {
				return p.githubRefusal(ctx, row, "read the pull request's issue events", err)
			}
			if ours {
				return p.finish(ctx, row, commentURL)
			}
			if head.State == "open" {
				if err := p.records.ClearCloseSent(ctx, row.Attempt.ID); err != nil {
					return err
				}
			}
		}
		if head.State == "closed" || head.State == "merged" {
			return p.records.DropAttempt(ctx, row.Attempt.ID)
		}
	}
	if head.FromFork() {
		p.forks++
		slog.DebugContext(ctx, "dispatch pull request close: fork", "repo", row.Repo, "number", row.Number, "head_repo", head.HeadRepository)
		if row.Attempt.ID == 0 {
			return p.records.RecordUnwritable(ctx, &row, prclosestore.StartDropped)
		}
		return p.records.AbandonAttempt(ctx, row)
	}
	if !head.AttributionComplete || head.CloseCommitReadFailed {
		if head.CommitReadUnanswered {
			p.incomplete++
			return nil
		}
		p.commitReadRefused++
		return p.deferAttempt(ctx, row, head)
	}
	if head.IssueKey == nil || *head.IssueKey != row.Issue {
		p.rejudged++
		return p.records.AbandonAttempt(ctx, row)
	}
	if head.Locked || head.BaseArchived {
		p.unwritable++
		return p.deferAttempt(ctx, row, head)
	}
	if head.State != "open" || !acceptFreshTime(&row, head.EventAt, p.now) {
		p.rejudged++
		return p.records.AbandonAttempt(ctx, row)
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
		return p.records.AbandonAttempt(ctx, row)
	}
	if row.Rule == ruleIdle && row.Attempt.ID == 0 {
		row.IdleSince, row.EnteredAt = head.EventAt, *head.EventAt
	}
	token, err := p.closeToken(ctx, row, key, ownerKey, owner, repo)
	if err != nil || token == "" {
		return err
	}
	if row.Attempt.ID == 0 {
		var inserted bool
		ok, inserted, err = p.records.RecordAttempt(ctx, &row)
		if err != nil || !ok {
			return err
		}
		if !inserted {
			commentURL, ok, err = p.recoverComment(ctx, &row, owner, repo)
			if err != nil || !ok {
				return err
			}
		}
	}
	if row.Attempt.CommentID == nil {
		comment, err := p.github.CreateIssueComment(ctx, token, owner, repo, row.Number, commentBody(row))
		if err != nil {
			return p.githubWriteRefusal(ctx, row, "post the close comment", err, false)
		}
		if err := checkCommentReceipt(comment); err != nil {
			return p.githubRefusal(ctx, row, "read the close comment receipt", err)
		}
		if err := p.records.RecordComment(ctx, &row, comment.ID, comment.CreatedAt); err != nil {
			return err
		}
		commentURL = comment.HTMLURL
	}
	if err := p.records.MarkCloseSent(ctx, &row); err != nil {
		return err
	}
	if err := p.github.ClosePullRequest(ctx, token, owner, repo, row.Number); err != nil {
		return p.githubWriteRefusal(ctx, row, "close the pull request", err, true)
	}
	return p.finish(ctx, row, commentURL)
}

func (p *pass) deferAttempt(ctx context.Context, row candidate, head delivery.FreshHead) error {
	if row.Attempt.ID != 0 {
		return p.records.MarkRefused(ctx, row.Attempt.ID, false)
	}
	if head.State != "open" {
		return nil
	}
	if row.Rule == ruleIdle && acceptFreshTime(&row, head.EventAt, p.now) {
		row.IdleSince, row.EnteredAt = head.EventAt, *head.EventAt
	}
	return p.records.RecordUnwritable(ctx, &row, prclosestore.StartRefused)
}

func acceptFreshTime(row *candidate, updated *time.Time, now time.Time) bool {
	if row.Rule != ruleIdle {
		return true
	}
	if updated == nil {
		return false
	}
	cutoff := now.Add(-idleAfter)
	if row.Attempt.ID == 0 {
		return updated.Before(cutoff)
	}
	if !row.IdleSince.Before(cutoff) {
		return false
	}
	if row.Attempt.CommentedAt != nil {
		return !updated.After(row.Attempt.CommentedAt.Add(ownCommentEcho))
	}
	return updated.Equal(*row.IdleSince)
}

func (p *pass) eligible(ctx context.Context, row *candidate) (bool, error) {
	ok, err := p.storeEligible(ctx, row, p.now)
	if err != nil || !ok || row.Rule != ruleIdle {
		return ok, err
	}
	if p.envoyUnavailable {
		return false, envoy.ErrUnavailable
	}
	if row.Claim == nil || row.Claim.Kind != "session" {
		return true, nil
	}
	session, err := p.envoy.Session(ctx, row.Claim.ID)
	switch {
	case errors.Is(err, envoy.ErrNotFound):
		return true, nil
	case errors.Is(err, envoy.ErrUnavailable):
		p.envoyUnavailable = true
		slog.WarnContext(ctx, "dispatch pull request close: no more idle closes; cannot read session liveness",
			"repo", row.Repo, "number", row.Number, "error", err)
		return false, envoy.ErrUnavailable
	case err != nil:
		return false, err
	default:
		return session.State == envoy.StateGone, nil
	}
}

func (p *pass) closeToken(ctx context.Context, row candidate, key, ownerKey, owner, repo string) (string, error) {
	if _, missing := p.missingOwners[ownerKey]; missing {
		p.missing++
		return "", nil
	}
	if token, ok := p.tokens[key]; ok {
		return token, nil
	}
	token, _, err := p.github.RepositoryPullRequestsToken(ctx, owner, repo)
	var missing *githubapp.PullRequestsGrantError
	if errors.As(err, &missing) {
		if p.missingOwners == nil {
			p.missingOwners = make(map[string]struct{})
		}
		p.missingOwners[ownerKey] = struct{}{}
		if p.missingGrants == nil {
			p.missingGrants = make(map[int64]struct{})
		}
		if _, logged := p.missingGrants[missing.InstallationID]; !logged {
			slog.WarnContext(ctx, "dispatch pull request close: installation lacks pull_requests: write",
				"repo", row.Repo, "installation", missing.InstallationID)
			p.missingGrants[missing.InstallationID] = struct{}{}
		}
		p.missing++
		return "", nil
	}
	if err != nil {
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
	slog.WarnContext(ctx, "dispatch pull request close: could not "+operation, "repo", row.Repo, "number", row.Number, "error", err)
	return nil
}

func (p *pass) githubWriteRefusal(ctx context.Context, row candidate, operation string, err error, closeWrite bool) error {
	if limit := p.githubRefusal(ctx, row, operation, err); limit != nil {
		return limit
	}
	var status *githubapp.StatusError
	if !errors.As(err, &status) {
		return nil
	}
	return p.records.MarkRefused(ctx, row.Attempt.ID, closeWrite && status.Status >= http.StatusBadRequest && status.Status < http.StatusInternalServerError)
}

func (p *pass) finish(ctx context.Context, row candidate, commentURL string) error {
	if commentURL == "" {
		commentURL = storedCommentURL(row)
	}
	recorded, err := p.records.RecordClose(ctx, row, commentURL)
	if recorded {
		p.closes++
	}
	return err
}
