package prclose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const PullRequestClosedEventType = "issue.pull_request_closed"

type IssuePullRequestClosedEventPayload struct {
	Repo       string    `json:"repo"`
	Number     int       `json:"number"`
	URL        string    `json:"url"`
	Rule       string    `json:"rule"`
	Status     string    `json:"status"`
	Since      time.Time `json:"since"`
	CommentID  int64     `json:"comment_id"`
	CommentURL string    `json:"comment_url"`
}

type attempt struct {
	id          int64
	attemptedAt time.Time
	commentID   *int64
	commentedAt *time.Time
	status      string
	closeSent   bool
}

type attemptStart string

const (
	startReady   attemptStart = ""
	startRefused attemptStart = "refused"
	startDropped attemptStart = "dropped"
)

func (c *Closer) insertAttempt(ctx context.Context, row *candidate, start attemptStart) error {
	inserted, err := duty.CollectFenced(ctx, c.pool, func(stored pgx.CollectableRow) (attempt, error) {
		var a attempt
		return a, stored.Scan(&a.id, &a.attemptedAt)
	}, `
		insert into pull_request_closes (repo, number, issue_key, rule, entry_event, idle_since, entered_at, status, refused_at, dropped_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, case when $9 = 'refused' then now() end, case when $9 = 'dropped' then now() end)
		on conflict (repo, number, issue_key, rule, entry_event, idle_since) do nothing
		returning id, attempted_at`,
		row.repo, row.number, row.issue, row.rule, row.entryEvent, row.idleSince, row.enteredAt, row.status, string(start))
	if err != nil {
		return err
	}
	if len(inserted) == 0 {
		return pgx.ErrNoRows
	}
	row.attempt.id, row.attempt.attemptedAt, row.attempt.status = inserted[0].id, inserted[0].attemptedAt, row.status
	return nil
}

type notSent struct{ error }

func (e *notSent) Unwrap() error { return e.error }

func (c *Closer) whileFenced(ctx context.Context, allowed func(context.Context, store.Queryer) error) context.Context {
	return githubapp.WithRESTRequestPermit(ctx, func(ctx context.Context) error {
		tx, err := duty.BeginFenced(ctx, c.pool, pgx.TxOptions{})
		if err != nil {
			return &notSent{err}
		}
		defer tx.Rollback(ctx)
		if allowed == nil {
			return nil
		}
		return allowed(ctx, tx)
	})
}

func (c *Closer) recordUnwritable(ctx context.Context, row *candidate, start attemptStart) error {
	err := c.insertAttempt(ctx, row, start)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

func (c *Closer) recordAttempt(ctx context.Context, row *candidate) (eligible, inserted bool, err error) {
	err = c.insertAttempt(ctx, row, startReady)
	if err == nil {
		return true, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return false, false, err
	}
	var finished bool
	err = c.pool.QueryRow(ctx, `
		select id, status, entered_at, attempted_at, comment_id, commented_at, closed_at is not null or dropped_at is not null
		from pull_request_closes where repo = $1 and number = $2 and issue_key = $3 and rule = $4
			and entry_event is not distinct from $5 and idle_since is not distinct from $6`,
		row.repo, row.number, row.issue, row.rule, row.entryEvent, row.idleSince,
	).Scan(&row.attempt.id, &row.attempt.status, &row.enteredAt, &row.attempt.attemptedAt, &row.attempt.commentID, &row.attempt.commentedAt, &finished)
	return err == nil && !finished, false, err
}

func (row candidate) marker() string {
	return fmt.Sprintf("<!-- dispatch-close: %d -->", row.attempt.id)
}

func (c *Closer) abandonAttempt(ctx context.Context, row candidate) error {
	if row.attempt.id == 0 {
		return nil
	}
	if row.attempt.commentID != nil {
		return c.dropAttempt(ctx, row.attempt.id)
	}
	_, err := duty.ExecFenced(ctx, c.pool, `delete from pull_request_closes where id = $1 and comment_id is null and closed_at is null`, row.attempt.id)
	return err
}

func (c *Closer) dropAttempt(ctx context.Context, id int64) error {
	_, err := duty.ExecFenced(ctx, c.pool, `
		update pull_request_closes set dropped_at = now() where id = $1 and closed_at is null and dropped_at is null`, id)
	return err
}

func (c *Closer) markCloseSent(ctx context.Context, row *candidate) error {
	_, err := duty.ExecFenced(ctx, c.pool, `update pull_request_closes set close_sent_at = now(), status = $2 where id = $1`, row.attempt.id, row.status)
	if err == nil {
		row.attempt.status = row.status
	}
	return err
}

func (c *Closer) clearCloseSent(ctx context.Context, id int64) error {
	_, err := duty.ExecFenced(ctx, c.pool, `update pull_request_closes set close_sent_at = null where id = $1`, id)
	return err
}

func (c *Closer) markRefused(ctx context.Context, id int64, closeRefused bool) error {
	_, err := duty.ExecFenced(ctx, c.pool, `
		update pull_request_closes set refused_at = now(), close_sent_at = case when $2 then null else close_sent_at end
		where id = $1`, id, closeRefused)
	return err
}

func (p *pass) recoverComment(ctx context.Context, row *candidate, owner, repo string) (url string, ok bool, err error) {
	if row.attempt.commentID != nil {
		return "", true, nil
	}
	comment, err := p.findCloseComment(ctx, *row, owner, repo)
	if err != nil {
		return "", false, p.githubRefusal(ctx, *row, "find the close comment", err)
	}
	if comment.ID == 0 {
		return "", true, nil
	}
	if err := p.recordComment(ctx, row, comment); err != nil {
		return "", false, err
	}
	return comment.HTMLURL, true, nil
}

const markerSearchSlack = time.Minute

func (p *pass) readAppIdentity(ctx context.Context) error {
	if p.appID == 0 && p.appIdentityErr == nil {
		var slug string
		p.appID, slug, p.appIdentityErr = p.github.AppIdentity(ctx)
		if p.appIdentityErr == nil {
			p.appBot = slug + "[bot]"
		}
	}
	return p.appIdentityErr
}

func (p *pass) appClose(ctx context.Context, row candidate, owner, repo string, closed bool) (bool, error) {
	if err := p.readAppIdentity(ctx); err != nil {
		return false, err
	}
	reader, err := p.github.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return false, err
	}
	p.eventReads++
	isAppClose := func(event githubapp.IssueEvent) bool {
		return event.Actor.Login == p.appBot && event.Actor.Type == "Bot"
	}
	event, found, err := p.github.NewestIssueCloseEventSince(ctx, reader, owner, repo, row.number, *row.attempt.commentedAt, func(event githubapp.IssueEvent) bool {
		return closed || isAppClose(event)
	})
	return found && (!closed || isAppClose(event)), err
}

func (p *pass) findCloseComment(ctx context.Context, row candidate, owner, repo string) (githubapp.IssueComment, error) {
	if err := p.readAppIdentity(ctx); err != nil {
		return githubapp.IssueComment{}, err
	}
	reader, err := p.github.RepositoryToken(ctx, owner, repo)
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	comments, err := p.github.ListIssueCommentsSince(ctx, reader, owner, repo, row.number, row.attempt.attemptedAt.Add(-markerSearchSlack))
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	marker := row.marker()
	for _, comment := range comments {
		own := comment.AppID == p.appID || (comment.AppID == 0 && comment.UserLogin == p.appBot)
		if own && strings.HasSuffix(strings.TrimSpace(comment.Body), marker) {
			return comment, checkCommentReceipt(comment)
		}
	}
	return githubapp.IssueComment{}, nil
}

func checkCommentReceipt(comment githubapp.IssueComment) error {
	if comment.ID <= 0 || comment.CreatedAt.IsZero() {
		return errors.New("GitHub did not return the close comment's id and creation time")
	}
	return nil
}

func (c *Closer) recordComment(ctx context.Context, row *candidate, comment githubapp.IssueComment) error {
	_, err := duty.ExecFenced(ctx, c.pool, `update pull_request_closes set comment_id = $2, commented_at = $3 where id = $1`,
		row.attempt.id, comment.ID, comment.CreatedAt)
	if err != nil {
		return fmt.Errorf("record the close comment: %w", err)
	}
	row.attempt.commentID, row.attempt.commentedAt = &comment.ID, &comment.CreatedAt
	return nil
}

func (row candidate) commentURL() string {
	return fmt.Sprintf("%s#issuecomment-%d", row.url, *row.attempt.commentID)
}

var errProjectTurnedPrivate = errors.New("the issue's project turned private after its comment was written")

// postComment posts the comment that row's pull request gets. GitHub shows it to every reader of
// the repository, so it names the issue and the rule only for a public project. The request can
// wait for its rate limit, so a comment that names them asks for the project again just before it
// is sent. One whose project turned private stays unsent, and the next pass writes it anew.
func (c *Closer) postComment(ctx context.Context, token, owner, repo string, row candidate) (githubapp.IssueComment, error) {
	public, err := issueIsPublic(ctx, c.pool, row.issue)
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	if !public {
		body, err := c.unnamedCommentBody(ctx, row)
		if err != nil {
			return githubapp.IssueComment{}, err
		}
		return c.github.CreateIssueComment(c.whileFenced(ctx, nil), token, owner, repo, row.number, body)
	}
	stillPublic := func(ctx context.Context, q store.Queryer) error {
		public, err := issueIsPublic(ctx, q, row.issue)
		if err == nil && !public {
			return errProjectTurnedPrivate
		}
		return err
	}
	return c.github.CreateIssueComment(c.whileFenced(ctx, stillPublic), token, owner, repo, row.number, row.commentBody())
}

func issueIsPublic(ctx context.Context, q store.Queryer, issue string) (bool, error) {
	projects, err := deliveryrank.IssueProjects(ctx, q, []string{issue})
	if err != nil {
		return false, &notSent{fmt.Errorf("read whether the issue's project is private: %w", err)}
	}
	project, held := projects[issue]
	return held && !project.Private, nil
}

// unnamedCommentBody says that a private project is involved only in a repository known to be
// private, as the merge window's check run does.
func (c *Closer) unnamedCommentBody(ctx context.Context, row candidate) (string, error) {
	repository, err := delivery.ReadWindowRepository(ctx, c.pool, row.repo)
	if err != nil {
		return "", &notSent{fmt.Errorf("read whether the repository is private: %w", err)}
	}
	issue := "its Dispatch issue, which is not public"
	if repository != nil && repository.Private {
		issue = "its issue, an issue of a private project"
	}
	return fmt.Sprintf("Dispatch closed this pull request because nobody works on %s. To keep it: reopen it, or %s\n\n%s",
		issue, row.keepByLink(), row.marker()), nil
}

func (row candidate) keepByLink() string {
	return "link this pull request to the issue that carries its work (`dispatch issue-update --issue <that issue> --external-links " + row.url + "`), and then reopen it."
}

func (row candidate) commentBody() string {
	since := row.enteredAt.UTC().Format(time.RFC3339)
	if row.rule == ruleIdle {
		return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s advances a priority, no Legion tree runs it, no running session claims it, and nobody changed this pull request for 7 days (last change %s). To keep it: reopen it, which counts as a change, so Dispatch waits 7 more days with no change before it closes it again; give %s to Legion or claim it from a running session; or %s\n\n%s",
			row.issue, since, row.issue, row.keepByLink(), row.marker())
	}
	state := row.rule
	if row.rule == ruleBacklog {
		state = "in backlog"
	}
	return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s has been %s since %s, and nobody works a %s issue. To keep it: move %s out of %s, or %s Dispatch does not close it again until %s enters done or backlog again.\n\n%s",
		row.issue, state, since, row.rule, row.issue, row.rule, row.keepByLink(), row.issue, row.marker())
}

func (c *Closer) recordClose(ctx context.Context, row candidate, commentURL string) (bool, error) {
	tx, err := duty.BeginFenced(ctx, c.pool, pgx.TxOptions{})
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(row.issue)); err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update pull_request_closes set closed_at = now() where id = $1 and closed_at is null and dropped_at is null`, row.attempt.id)
	if err != nil {
		return false, fmt.Errorf("record the close: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return false, nil
	}
	event, err := c.broker.Append(ctx, tx, model.Event{
		IssueKey: &row.issue, Type: PullRequestClosedEventType,
		Actor: model.Actor{Kind: "system", ID: "pull-request-close"},
		Payload: IssuePullRequestClosedEventPayload{
			Repo: row.repo, Number: row.number, URL: row.url, Rule: row.rule, Status: row.attempt.status, Since: row.enteredAt.UTC(),
			CommentID: *row.attempt.commentID, CommentURL: commentURL,
		},
	})
	if err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	c.broker.Publish(event)
	return true, nil
}
