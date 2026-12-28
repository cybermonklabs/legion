package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const (
	undeliveredAfterEveryKeep   = "it waited for this role three times, for an hour each, and no session took it"
	undeliveredLastKeepUnproven = "it waited for this role three times, for an hour each, and Envoy did not confirm whether the last copy arrived"
	undeliveredRefused          = "Envoy refused it, and would refuse it again"
)

func undeliveredRefusal(refusal error) string {
	return fmt.Sprintf("%s (`%v`)", undeliveredRefused, refusal)
}

type undeliveredCopy struct {
	eventID int64
	role    string
	keeps   int
	arrival model.Arrival
	reason  string
	refused bool
}

func (end undeliveredCopy) inCommentOf(project string) (role, reason string) {
	switch {
	case !slices.ContainsFunc(legionclaim.RoleProjects(end.role), func(named string) bool { return named != project }):
		return end.role, end.reason
	case end.refused:
		return "", undeliveredRefused
	}
	return "", end.reason
}

func commentUndelivered(ctx context.Context, deps Deps, tx pgx.Tx, end undeliveredCopy, firstKept, stopped time.Time) (model.CommitComment, error) {
	event, err := readUndeliveredEvent(ctx, tx, end.eventID)
	attrs := []any{"event_id", end.eventID, "event_type", event.eventType, "role", end.role, "keeps", end.keeps, "arrival", end.arrival, "reason", end.reason}
	untold := func(why string) (model.CommitComment, error) {
		slog.Error("dispatch outbox: the delivery of an event to a role ended, and no comment tells of it", append(attrs, "why", why)...)
		return nil, nil
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return untold("the event's row is gone")
	}
	if err != nil {
		return nil, fmt.Errorf("read event %d, undelivered to role %s: %w", end.eventID, end.role, err)
	}
	issueKey, artifactID := event.owner()
	if issueKey == nil && artifactID == nil {
		return untold("the event is of neither an issue nor a document")
	}
	role, reason := end.inCommentOf(event.project)
	commit, err := deps.QueueSystemComment(ctx, tx, graphWriter, model.SystemComment{
		IssueKey: issueKey, ArtifactID: artifactID,
		Body: model.UndeliveredSend{
			What: event.name(), Role: role, Arrival: end.arrival, FirstKept: firstKept, Stopped: stopped, Reason: reason,
		}.Comment(),
	})
	if errors.Is(err, model.ErrCommentDocumentDeleted) {
		return untold(err.Error())
	}
	if err != nil {
		return nil, fmt.Errorf("comment on event %d, undelivered to role %s: %w", end.eventID, end.role, err)
	}
	return func(ctx context.Context, last func(context.Context, pgx.Tx) error) error {
		if err := commit(ctx, last); err != nil {
			return err
		}
		slog.Warn("dispatch outbox: the delivery of an event to a role ended; a comment on its issue or document tells of it", attrs...)
		return nil
	}, nil
}

type undeliveredEvent struct {
	eventType  string
	issueKey   *string
	artifactID *string
	postID     string
	writtenAt  time.Time
	project    string
	document   undeliveredDocument
}

type undeliveredDocument struct {
	id       *string
	issueKey *string
	project  string
	session  *string
	slug     string
	kind     string
	primary  bool
}

func readUndeliveredEvent(ctx context.Context, tx pgx.Tx, eventID int64) (undeliveredEvent, error) {
	var event undeliveredEvent
	document := &event.document
	err := tx.QueryRow(ctx, `
		select e.type, e.issue_key, e.artifact_id::text, coalesce(e.payload ->> 'id', ''), e.created_at,
		       coalesce(i.project_key, ar.project_key, ''),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false)
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		left join issues i on i.key = coalesce(e.issue_key, ar.issue_key)
		where e.id = $1
	`, eventID).Scan(&event.eventType, &event.issueKey, &event.artifactID, &event.postID, &event.writtenAt, &event.project,
		&document.id, &document.issueKey, &document.project, &document.session, &document.slug, &document.kind, &document.primary)
	return event, err
}

func (e undeliveredEvent) owner() (issueKey, artifactID *string) {
	switch {
	case e.issueKey != nil:
		return e.issueKey, nil
	case e.artifactID != nil && e.document.issueKey != nil:
		return e.document.issueKey, nil
	}
	return nil, e.artifactID
}

func (e undeliveredEvent) name() string {
	about, isDocument := e.reference()
	switch _, artifactID := e.owner(); {
	case about == "":
		about = "this issue"
		if artifactID != nil {
			about = "this document"
		}
		// The last comma closes the aside, since the sentence goes on after the name.
		about += ", written at " + model.CommentTime(e.writtenAt) + ","
	case text.Units16(about) > undeliveredReferenceUnits && e.document.id != nil:
		about = "the document with id " + *e.document.id
	case isDocument:
		// The page can show a document's reference as its issue's title.
		about = "the document " + about
	}
	return fmt.Sprintf("`%s` about %s", e.eventType, about)
}

func (e undeliveredEvent) reference() (reference string, isDocument bool) {
	document := ""
	if e.document.slug != "" {
		document = refs.ArtifactRef(e.document.issueKey, e.document.project, e.document.session, e.document.slug, e.document.kind, e.document.primary)
	}
	post := ""
	if kind := dispatchPostKind(e.eventType); kind != "" && e.postID != "" {
		post = "/" + kind + "/" + e.postID
	}
	switch {
	case post != "" && e.issueKey != nil:
		return "dispatch://" + *e.issueKey + post, false
	case post != "" && document != "" && e.document.issueKey == nil:
		return document + post, false
	}
	return document, document != ""
}

func dispatchPostKind(eventType string) string {
	switch prefix, _, _ := strings.Cut(eventType, "."); prefix {
	case "ask", "comment", "message":
		return prefix
	case "suggestion":
		return "comment"
	}
	return ""
}
