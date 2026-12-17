package prclose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/poolguard"
)

// PullRequestClosedEventType is the quiet issue event that records a close and its comment (R4).
const PullRequestClosedEventType = "issue.pull_request_closed"

// IssuePullRequestClosedEventPayload identifies the pull request, the entry that made it eligible,
// and the comment explaining how to keep it (R4).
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

/*
The attempt state selects the next step. New posts the comment (201 counts as success).
Comment unknown searches for the marker, then posts if no comment matches.
Commented sends the close. Refused retries the step that was refused.
The fresh read can instead show a person's close, a merge, or a lock or archive, or an attribution
whose commit list GitHub did not return: a failure to answer waits for the next pass, and a lasting
refusal is deferred behind new work as a lock is.

State           | GitHub's answer    | Test row
New             | 200                | the comment is posted before the close
New             | 4xx                | 403 closes nothing and records nothing
New             | 5xx applied        | comment answer lost: the marker is found and no second comment is posted
New             | 5xx not applied    | 500 closes nothing, and the next pass closes it
New             | Closed by a person | GitHub reads it closed: nothing is written
New             | Merged             | GitHub reads it merged: nothing is written
New             | Locked or archived | a pull request of an archived repository waits
New             | Grant missing      | grant without pull_requests write: no mint, no write, the pass does not fail
New             | Commits unanswered | TestANewEntryWhoseCommitReadGitHubFailsToAnswerWaitsWithNoAttempt
New             | Commits refused    | more pull requests whose commit list GitHub refuses than the read bound do not stop an older close
Comment unknown | 200                | another author's comment with the marker is not taken as Dispatch's own
Comment unknown | 4xx                | TestCloseAttemptAnswers: comment unknown / 4xx
Comment unknown | 5xx applied        | TestCloseAttemptAnswers: comment unknown / 5xx applied
Comment unknown | 5xx not applied    | TestCloseAttemptAnswers: comment unknown / 5xx not applied
Comment unknown | Closed by a person | TestCloseAttemptAnswers: comment unknown / closed by a person
Comment unknown | Merged             | TestCloseAttemptAnswers: comment unknown / merged
Comment unknown | Locked or archived | the conversation is locked after a lost comment answer, then unlocked: one comment, then the close
Comment unknown | Grant missing      | TestCloseAttemptAnswers: comment unknown / grant missing
Commented       | 200                | TestCloseAttemptAnswers: commented / 200
Commented       | 4xx                | close refused after the comment: the next pass posts no second comment and closes
Commented       | 5xx applied        | TestACloseGitHubAppliedUnderA5xxAnswerIsRecordedWithItsEvent/done
Commented       | 5xx not applied    | idle retry records the status it checked before PATCH
Commented       | Closed by a person | TestCloseAttemptAnswers: commented / closed by a person
Commented       | Merged             | TestCloseAttemptAnswers: commented / merged
Commented       | Locked or archived | TestCloseAttemptAnswers: commented / locked or archived
Commented       | Grant missing      | TestCloseAttemptAnswers: commented / grant missing
Commented       | App close, then reopen | TestCloseAttemptAnswers: commented / App close, then reopen
Commented       | Commits refused    | TestCloseAttemptAnswers: commented / commits refused
Refused         | 200                | close refused after the comment: the next pass posts no second comment and closes
Refused         | 4xx                | TestCloseAttemptAnswers: refused / 4xx
Refused         | 5xx applied        | TestCloseAttemptAnswers: refused / 5xx applied
Refused         | 5xx not applied    | TestCloseAttemptAnswers: refused / 5xx not applied
Refused         | Closed by a person | the close is refused, a person closes the pull request, and the next pass appends no event
Refused         | Merged             | TestCloseAttemptAnswers: refused / merged
Refused         | Locked or archived | TestCloseAttemptAnswers: refused / locked or archived
Refused         | Grant missing      | a sent close is repaired without the installation grant
Refused         | App close, then reopen | the App closes and a person reopens
Refused         | Commits unanswered | a commit read GitHub fails to answer after the comment: the attempt waits, and a later pass closes
Refused         | Commits refused    | more pull requests whose commit list GitHub refuses than the read bound do not stop an older close
Dropped         | All answers above  | A dropped entry is never a candidate, so Dispatch does not ask GitHub again for it.
Closed          | All answers above  | A recorded close is never a candidate, so Dispatch does not ask GitHub again for it.
*/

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
	err := c.pool.QueryRow(ctx, `
		insert into pull_request_closes (repo, number, issue_key, rule, entry_event, idle_since, entered_at, status, refused_at, dropped_at)
		values ($1, $2, $3, $4, $5, $6, $7, $8, case when $9 = 'refused' then now() end, case when $9 = 'dropped' then now() end)
		on conflict (repo, number, issue_key, rule, entry_event, idle_since) do nothing
		returning id, attempted_at`,
		row.repo, row.number, row.issue, row.rule, row.entryEvent, row.idleSince, row.enteredAt, row.status, string(start),
	).Scan(&row.attempt.id, &row.attempt.attemptedAt)
	if err == nil {
		row.attempt.status = row.status
	}
	return err
}

func (c *Closer) recordUnwritable(ctx context.Context, row *candidate, start attemptStart) error {
	err := c.insertAttempt(ctx, row, start)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// recordAttempt gives each entry a stable marker before any GitHub write (R3, R4).
// It reports whether the attempt can continue and whether this call inserted the row.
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

// abandonAttempt keeps the record of a posted comment but deletes an attempt that posted nothing.
func (c *Closer) abandonAttempt(ctx context.Context, row candidate) error {
	if row.attempt.id == 0 {
		return nil
	}
	if row.attempt.commentID != nil {
		return c.dropAttempt(ctx, row.attempt.id)
	}
	_, err := c.pool.Exec(ctx, `delete from pull_request_closes where id = $1 and comment_id is null and closed_at is null`, row.attempt.id)
	return err
}

func (c *Closer) dropAttempt(ctx context.Context, id int64) error {
	_, err := c.pool.Exec(ctx, `
		update pull_request_closes set dropped_at = now() where id = $1 and closed_at is null and dropped_at is null`, id)
	return err
}

func (c *Closer) markCloseSent(ctx context.Context, row *candidate) error {
	_, err := c.pool.Exec(ctx, `update pull_request_closes set close_sent_at = now(), status = $2 where id = $1`, row.attempt.id, row.status)
	if err == nil {
		row.attempt.status = row.status
	}
	return err
}

func (c *Closer) clearCloseSent(ctx context.Context, id int64) error {
	_, err := c.pool.Exec(ctx, `update pull_request_closes set close_sent_at = null where id = $1`, id)
	return err
}

// markRefused defers the attempt behind new work. It clears close_sent_at only
// when GitHub's non-rate-limit 4xx response refused the close request.
func (c *Closer) markRefused(ctx context.Context, id int64, closeRefused bool) error {
	_, err := c.pool.Exec(ctx, `
		update pull_request_closes set refused_at = now(), close_sent_at = case when $2 then null else close_sent_at end
		where id = $1`, id, closeRefused)
	return err
}

// recoverComment records a POST whose answer was lost. Its timestamp can explain
// an idle pull request's new updated_at. A failed search stops this attempt.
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

// markerSearchSlack allows for the database clock in attempted_at and GitHub's whole-second
// clock in the since filter. A wider window cannot match another attempt's unique marker.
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

// appClose checks the newest close when the pull request is closed, or any close
// since the App's comment when a sent close may have been followed by a reopen.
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

// findCloseComment looks for the App's marker with the read token. A POST GitHub kept but did not
// answer must not make the next pass post another comment.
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
	_, err := c.pool.Exec(ctx, `update pull_request_closes set comment_id = $2, commented_at = $3 where id = $1`,
		row.attempt.id, comment.ID, comment.CreatedAt)
	if err != nil {
		return fmt.Errorf("record the close comment: %w", err)
	}
	row.attempt.commentID, row.attempt.commentedAt = &comment.ID, &comment.CreatedAt
	return nil
}

// commentURL reconstructs GitHub's comment link for a retry whose row stores only its ID.
func (row candidate) commentURL() string {
	return fmt.Sprintf("%s#issuecomment-%d", row.url, *row.attempt.commentID)
}

// commentBody explains the rule and the ways to keep or reattribute the pull request (R4).
func (row candidate) commentBody() string {
	since := row.enteredAt.UTC().Format(time.RFC3339)
	keepByLink := "link this pull request to the issue that carries its work (`dispatch issue-update --issue <that issue> --external-links " + row.url + "`), and then reopen it."
	if row.rule == ruleIdle {
		return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s advances a priority, no Legion tree runs it, no running session claims it, and nobody changed this pull request for 7 days (last change %s). To keep it: reopen it, which counts as a change, so Dispatch waits 7 more days with no change before it closes it again; give %s to Legion or claim it from a running session; or %s\n\n%s",
			row.issue, since, row.issue, keepByLink, row.marker())
	}
	state := row.rule
	if row.rule == ruleBacklog {
		state = "in backlog"
	}
	return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s has been %s since %s, and nobody works a %s issue. To keep it: move %s out of %s, or %s Dispatch does not close it again until %s enters done or backlog again.\n\n%s",
		row.issue, state, since, row.rule, row.issue, row.rule, keepByLink, row.issue, row.marker())
}

// recordClose commits the completed attempt and the event together (R3, R4). A repair uses the
// same write when GitHub closed the pull request but the previous pass did not record it.
//
// It waits for the issue's owner lock before its transaction begins (store.Pool.BeginHolding), in
// session-level tries on the connection that then runs the transaction, so a close behind the
// issue's own writers holds no transaction open while it queues; the transaction's own LockOwner
// then returns at once. The hold names the attempt's issue, which is the lock the transaction
// takes, so nothing it was built from can move before the transaction begins: the update's guard
// decides whether the close is still unrecorded.
//
// Beside an earlier build, its owner call that finds the issue's row held rolls the record back
// and answers a busy (store.HoldRowsBusy): the record waits for that row holding nothing and runs
// again (store.RetryHeld), bounded by the pass. The comment on GitHub was posted before it and is
// not posted again; the update's guard keeps a second record from counting twice. The pass holds
// nothing between its records, so the record tracks its own context's transactions
// (poolguard.WithTransactionTracking, a no-op on a tracked one), which is what lets its owner call
// answer the busy rather than wait for the row inside the transaction.
func (c *Closer) recordClose(ctx context.Context, row candidate, commentURL string) (bool, error) {
	ctx = poolguard.WithTransactionTracking(ctx)
	return store.RetryHeld(ctx, c.pool, func() (bool, error) {
		return c.recordCloseOnce(ctx, row, commentURL)
	})
}

// recordCloseOnce is one attempt of recordClose, in a transaction of its own.
func (c *Closer) recordCloseOnce(ctx context.Context, row candidate, commentURL string) (bool, error) {
	tx, err := c.pool.BeginHolding(ctx, pgx.TxOptions{}, store.HoldOwners(store.IssueOwner(row.issue)))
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
