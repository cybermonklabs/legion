package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/retry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

type undeliveredEvent struct {
	issueKey        *string
	postID          string
	documentID      *string
	documentIssue   *string
	documentProject string
	documentSession *string
	documentSlug    string
	documentKind    string
	documentPrimary bool
}

const undeliveredNoteWindow = time.Hour

func noteUndelivered(ctx context.Context, tx pgx.Tx, record model.RoleUndeliveredEventPayload, about undeliveredEvent) error {
	var issueKey string
	switch {
	case about.issueKey != nil:
		issueKey = *about.issueKey
	case about.documentIssue != nil:
		issueKey = *about.documentIssue
	case about.documentID != nil:
		slog.Info("dispatch outbox: an event recorded undelivered to a role is of a project document, where no message is posted; the role.undelivered record in the document's history is the only notice",
			"event_id", record.EventID, "role", record.Role, "document_id", *about.documentID)
		return nil
	default:
		slog.Error("dispatch outbox: an event recorded undelivered to a role is of neither an issue nor an issue's document, so no message is posted about it",
			"event_id", record.EventID, "role", record.Role)
		return nil
	}
	var ref string
	var document *string
	switch kind := dispatchPostKind(record.EventType); {
	case about.issueKey != nil && kind != "" && about.postID != "":
		ref = "dispatch://" + issueKey + "/" + kind + "/" + about.postID
	case about.documentID != nil && about.documentSlug != "":
		ref = refs.ArtifactRef(about.documentIssue, about.documentProject, about.documentSession, about.documentSlug,
			about.documentKind, about.documentPrimary)
		document = about.documentID
	}
	if _, err := tx.Exec(ctx, `
		insert into outbox_role_undelivered_notes
			(event_id, role, issue_key, artifact_id, event_type, keeps, reason, item_ref, window_opened_at)
		values ($1, $2, $3, $4::uuid, $5, $6, $7, nullif($8, ''), coalesce(
			(select max(window_opened_at) from outbox_role_undelivered_notes
			 where issue_key = $3 and role = $2 and window_opened_at > now() - $9::interval and posted_at is null),
			now()))
		on conflict (event_id, role) do nothing
	`, record.EventID, record.Role, issueKey, document, record.EventType, record.Keeps, record.Reason, ref,
		undeliveredNoteWindow); err != nil {
		return fmt.Errorf("note event %d undelivered to role %s: %w", record.EventID, record.Role, err)
	}
	return nil
}

func dispatchPostKind(eventType string) string {
	switch prefix, _, _ := strings.Cut(eventType, "."); prefix {
	case "comment", "suggestion":
		return "comment"
	case "message":
		return "message"
	}
	return ""
}

type undeliveredWindow struct {
	issueKey string
	role     string
	openedAt time.Time
	notes    []undeliveredNote
	failures int
}

type undeliveredNote struct {
	eventID    int64
	eventType  string
	keeps      int
	reason     string
	itemRef    string
	documentID string
}

const undeliveredWindowsQuery = `
	with hold as (
		select exists (select 1 from duty_holds where name = $3 and holder = $4 and expires_at > now()) as mine
	), due as (
		select issue_key, role, window_opened_at
		from outbox_role_undelivered_notes
		where posted_at is null and window_opened_at <= now() - $1::interval
		  and (next_attempt_at is null or next_attempt_at <= now())
		  and (select mine from hold)
		group by issue_key, role, window_opened_at
		order by window_opened_at, issue_key, role
		limit $2
	)
	select n.issue_key, n.role, n.window_opened_at, n.event_id, n.event_type, n.keeps, n.reason,
	       coalesce(n.item_ref, ''), coalesce(n.artifact_id::text, ''), n.attempt_count
	from due d
	join outbox_role_undelivered_notes n
	  on n.issue_key = d.issue_key and n.role = d.role and n.window_opened_at = d.window_opened_at
	where n.posted_at is null
	order by n.window_opened_at, n.issue_key, n.role, n.event_id
`

var undeliveredMessageNamespace = uuid.MustParse("6d3f4b2e-9a0c-5e1f-8b7a-2c4d6e8f0a1b")

func (w undeliveredWindow) messageID() string {
	key := []byte(w.issueKey + "\x00" + w.role + "\x00" + strconv.FormatInt(w.openedAt.UnixMicro(), 10))
	for _, note := range w.notes {
		key = strconv.AppendInt(append(key, 0), note.eventID, 10)
	}
	return uuid.NewSHA1(undeliveredMessageNamespace, key).String()
}

func (o *Outbox) postUndeliveredNotes(ctx context.Context, hold fence) (full, failed bool) {
	deps, instance := o.deps, o.instance
	if deps.PostIssueMessage == nil || ctx.Err() != nil || o.pastDeadline(hold) {
		return false, false
	}
	windows, err := dueUndeliveredWindows(ctx, deps, instance)
	if err != nil {
		if !lostToContextEnd(ctx, err) {
			slog.Error("dispatch outbox: read the windows of undelivered events due a message", "error", err)
		}
		return false, true
	}
	for _, window := range windows {
		if ctx.Err() != nil || o.pastDeadline(hold) {
			return false, false
		}
		messageID, err := deps.PostIssueMessage(ctx, graphWriter, model.SystemMessage{
			ID: window.messageID(), IssueKey: window.issueKey, Body: undeliveredMessage(window),
		})
		if err != nil {
			if lostToContextEnd(ctx, err) {
				return false, false
			}
			slog.Error("dispatch outbox: post the message about events undelivered to a role",
				"issue_key", window.issueKey, "role", window.role, "events", len(window.notes), "error", err)
			if err := backOffUndeliveredWindow(ctx, deps, instance, window, retry.Delay(window.failures+1)); err != nil {
				slog.Error("dispatch outbox: back off the message about events undelivered to a role",
					"issue_key", window.issueKey, "role", window.role, "error", err)
			}
			continue
		}
		mark, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
		err = markUndeliveredWindowPosted(mark, deps, instance, window, messageID)
		cancel()
		if err != nil {
			slog.Error("dispatch outbox: mark the events undelivered to a role posted",
				"issue_key", window.issueKey, "role", window.role, "message_id", messageID, "error", err)
			continue
		}
		slog.Info("dispatch outbox: posted the message about events undelivered to a role",
			"issue_key", window.issueKey, "role", window.role, "events", len(window.notes), "message_id", messageID)
	}
	return len(windows) == batchSize, false
}

func dueUndeliveredWindows(ctx context.Context, deps Deps, instance uuid.UUID) ([]undeliveredWindow, error) {
	rows, err := deps.Store.Pool.Query(ctx, undeliveredWindowsQuery, undeliveredNoteWindow, batchSize, publisherHold, instance)
	if err != nil {
		return nil, err
	}
	var windows []undeliveredWindow
	var issueKey, role string
	var openedAt time.Time
	var note undeliveredNote
	var failures int
	if _, err := pgx.ForEachRow(rows, []any{&issueKey, &role, &openedAt, &note.eventID, &note.eventType, &note.keeps,
		&note.reason, &note.itemRef, &note.documentID, &failures}, func() error {
		last := len(windows) - 1
		if last < 0 || windows[last].issueKey != issueKey || windows[last].role != role || !windows[last].openedAt.Equal(openedAt) {
			windows = append(windows, undeliveredWindow{issueKey: issueKey, role: role, openedAt: openedAt})
			last++
		}
		windows[last].notes = append(windows[last].notes, note)
		windows[last].failures = max(windows[last].failures, failures)
		return nil
	}); err != nil {
		return nil, err
	}
	return windows, nil
}

func markUndeliveredWindowPosted(ctx context.Context, deps Deps, instance uuid.UUID, window undeliveredWindow, messageID string) error {
	_, err := deps.Store.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set posted_at = now(), message_id = $3::uuid, next_attempt_at = null
		where event_id = any($1) and role = $2 and posted_at is null
		  and exists (select 1 from duty_holds where name = $5 and holder = $4 and expires_at > now())
	`, window.eventIDs(), window.role, messageID, instance, publisherHold)
	return err
}

func backOffUndeliveredWindow(ctx context.Context, deps Deps, instance uuid.UUID, window undeliveredWindow, retryAfter time.Duration) error {
	_, err := deps.Store.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set attempt_count = attempt_count + 1, next_attempt_at = now() + $3::interval
		where event_id = any($1) and role = $2 and posted_at is null
		  and exists (select 1 from duty_holds where name = $5 and holder = $4 and expires_at > now())
	`, window.eventIDs(), window.role, retryAfter, instance, publisherHold)
	return err
}

func (w undeliveredWindow) eventIDs() []int64 {
	ids := make([]int64, 0, len(w.notes))
	for _, note := range w.notes {
		ids = append(ids, note.eventID)
	}
	return ids
}

const (
	undeliveredMessageListItems = 50
	undeliveredMessageListUnits = contracts.DispatchBlockUnits / 2
	undeliveredReferenceUnits   = 4096
)

func undeliveredMessage(window undeliveredWindow) string {
	var lists [][]string
	units := 0
	for _, note := range window.notes {
		line := undeliveredNoteLine(note)
		size := text.Units16(line)
		if last := len(lists) - 1; last < 0 || len(lists[last]) == undeliveredMessageListItems || units+size > undeliveredMessageListUnits {
			lists, units = append(lists, nil), 0
		}
		lists[len(lists)-1] = append(lists[len(lists)-1], line)
		units += size
	}
	var body strings.Builder
	count := "1 event"
	if len(window.notes) != 1 {
		count = fmt.Sprintf("%d events", len(window.notes))
	}
	fmt.Fprintf(&body, "Dispatch did not deliver %s to role `%s`. Dispatch kept each event for the role for an hour at a time, and no session took the role:\n",
		count, window.role)
	first := 1
	for _, list := range lists {
		if len(lists) > 1 {
			fmt.Fprintf(&body, "\nEvents %d to %d of %d:\n", first, first+len(list)-1, len(window.notes))
		}
		body.WriteString("\n")
		for _, line := range list {
			body.WriteString(line)
		}
		first += len(list)
	}
	fmt.Fprintf(&body, "\nEach event has a role.undelivered record in this issue's history. To deliver one, find the session that should hold role `%s`, then send it the work again.",
		window.role)
	return body.String()
}

func undeliveredNoteLine(note undeliveredNote) string {
	var line strings.Builder
	fmt.Fprintf(&line, "- event %d (%s)", note.eventID, note.eventType)
	long := text.Units16(note.itemRef) > undeliveredReferenceUnits
	switch {
	case long && note.documentID != "":
		fmt.Fprintf(&line, ", on the document with id %s (its reference is %d characters long, too long to write here)",
			note.documentID, len([]rune(note.itemRef)))
	case long:
		fmt.Fprintf(&line, " (its reference is %d characters long, too long to write here)", len([]rune(note.itemRef)))
	case note.itemRef != "" && note.documentID != "":
		fmt.Fprintf(&line, ", on the document %s", note.itemRef)
	case note.itemRef != "":
		fmt.Fprintf(&line, ", %s", note.itemRef)
	}
	keeps := fmt.Sprintf("%d times", note.keeps)
	if note.keeps == 1 {
		keeps = "1 time"
	}
	if note.reason == model.RoleUndeliveredCopyGone {
		fmt.Fprintf(&line, ": kept %s, and Envoy no longer held the copy to keep it again\n", keeps)
	} else {
		fmt.Fprintf(&line, ": kept %s, and no session took it\n", keeps)
	}
	return line.String()
}
