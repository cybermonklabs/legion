package api

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const undeliveredReferenceUnits = 4096

type undeliveredEvent struct {
	eventType  string
	issueKey   *string
	artifactID *string
	postID     string
	writtenAt  time.Time
	stopped    time.Time
	document   undeliveredDocument
	// second is the key of the issue that the event tells its owner of: a child, or the issue that
	// recorded a result for a check. Of a step or a plan it is the owner itself.
	second *string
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
		select e.type, e.issue_key, e.artifact_id::text, coalesce(e.payload ->> 'id', ''), e.created_at, now(),
		       ar.id::text, ar.issue_key, coalesce(ar.project_key, ''), ar.session_id, coalesce(ar.slug, ''),
		       coalesce(ar.kind, ''), coalesce(ar.is_primary, false),
		       case when e.payload ? $2 then coalesce(e.payload ->> $2, '')
		            when e.payload ? 'issue' then coalesce(e.payload ->> 'issue', '') end
		from events e
		left join artifacts ar on ar.id::text = coalesce(e.artifact_id::text, e.payload ->> 'artifact_id')
		where e.id = $1
	`, eventID, contracts.DispatchChildKeyField).Scan(&event.eventType, &event.issueKey, &event.artifactID, &event.postID, &event.writtenAt, &event.stopped,
		&document.id, &document.issueKey, &document.project, &document.session, &document.slug, &document.kind, &document.primary,
		&event.second)
	return event, err
}

// project is that of the issue or document that the event is on, and empty where it is of none.
func (e undeliveredEvent) project() string {
	if issueKey, _ := e.owner(); issueKey != nil {
		return legionProjectOf(*issueKey)
	}
	return e.document.project
}

// tellsOfAnotherProject says whether the event tells its owner of an issue of another project. A key
// that names no project counts as one.
func (e undeliveredEvent) tellsOfAnotherProject() bool {
	if e.second == nil {
		return false
	}
	project, ok := contracts.IssueProject(*e.second)
	return !ok || project != e.project()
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
