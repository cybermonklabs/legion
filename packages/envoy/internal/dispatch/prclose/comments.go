package prclose

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
)

func marker(row candidate) string {
	return fmt.Sprintf("<!-- dispatch-close: %d -->", row.Attempt.ID)
}

func (p *pass) recoverComment(ctx context.Context, row *candidate, owner, repo string) (url string, ok bool, err error) {
	if row.Attempt.CommentID != nil {
		return "", true, nil
	}
	comment, err := p.findCloseComment(ctx, *row, owner, repo)
	if err != nil {
		return "", false, p.githubRefusal(ctx, *row, "find the close comment", err)
	}
	if comment.ID == 0 {
		return "", true, nil
	}
	if err := p.records.RecordComment(ctx, row, comment.ID, comment.CreatedAt); err != nil {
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
	event, found, err := p.github.NewestIssueCloseEventSince(ctx, reader, owner, repo, row.Number, *row.Attempt.CommentedAt, func(event githubapp.IssueEvent) bool {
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
	comments, err := p.github.ListIssueCommentsSince(ctx, reader, owner, repo, row.Number, row.Attempt.AttemptedAt.Add(-markerSearchSlack))
	if err != nil {
		return githubapp.IssueComment{}, err
	}
	ownMarker := marker(row)
	for _, comment := range comments {
		own := comment.AppID == p.appID || (comment.AppID == 0 && comment.UserLogin == p.appBot)
		if own && strings.HasSuffix(strings.TrimSpace(comment.Body), ownMarker) {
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

func storedCommentURL(row candidate) string {
	return fmt.Sprintf("%s#issuecomment-%d", row.URL, *row.Attempt.CommentID)
}

func commentBody(row candidate) string {
	since := row.EnteredAt.UTC().Format(time.RFC3339)
	keepByLink := "link this pull request to the issue that carries its work (`dispatch issue-update --issue <that issue> --external-links " + row.URL + "`), and then reopen it."
	if row.Rule == ruleIdle {
		return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s advances a priority, no Legion tree runs it, no running session claims it, and nobody changed this pull request for 7 days (last change %s). To keep it: reopen it, which counts as a change, so Dispatch waits 7 more days with no change before it closes it again; give %s to Legion or claim it from a running session; or %s\n\n%s",
			row.Issue, since, row.Issue, keepByLink, marker(row))
	}
	state := row.Rule
	if row.Rule == ruleBacklog {
		state = "in backlog"
	}
	return fmt.Sprintf("Dispatch closed this pull request: its issue dispatch://%s has been %s since %s, and nobody works a %s issue. To keep it: move %s out of %s, or %s Dispatch does not close it again until %s enters done or backlog again.\n\n%s",
		row.Issue, state, since, row.Rule, row.Issue, row.Rule, keepByLink, row.Issue, marker(row))
}
