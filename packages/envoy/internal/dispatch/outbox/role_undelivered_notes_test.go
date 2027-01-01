package outbox

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (r *roleRig) withIssueMessages(t *testing.T, deps Deps) Deps {
	t.Helper()
	documents := docs.New(docs.Deps{Store: r.database, Events: r.broker, Origins: text.NewOrigins("https://dispatch.example"), Settle: 20 * time.Millisecond})
	t.Cleanup(func() {
		if err := documents.Shutdown(context.Background()); err != nil {
			t.Errorf("shut down the document service: %v", err)
		}
	})
	tokens, err := auth.ParseSharedAgentTokens("agent-token")
	if err != nil {
		t.Fatalf("parse agent token: %v", err)
	}
	people := peoplestore.NewPgPeopleStore(r.database.Pool, auth.SingleSigningKey("signing-key"), nil)
	apiDeps, err := api.NewDeps(api.DepsInput{
		Store: r.database, Identity: identity.HeaderIdentity{People: people},
		AgentTokens: tokens, ServerURL: "https://dispatch.example", Docs: documents, Events: r.broker,
	})
	if err != nil {
		t.Fatalf("API dependencies: %v", err)
	}
	background := api.Register(http.NewServeMux(), t.Context(), apiDeps)
	t.Cleanup(background.Wait)
	deps.Undelivered, deps.PostIssueMessage = background.Undelivered, background.PostSystemMessage
	return deps
}

type systemMessage struct {
	id   string
	body string
}

func systemMessages(t *testing.T, database *store.Store, key string) []systemMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select id::text, body from comments where issue_key = $1 and author ->> 'kind' = 'system' order by created_at, id
	`, key)
	if err != nil {
		t.Fatalf("read the system comments of %s: %v", key, err)
	}
	defer rows.Close()
	var found []systemMessage
	for rows.Next() {
		var message systemMessage
		if err := rows.Scan(&message.id, &message.body); err != nil {
			t.Fatalf("scan a system comment of %s: %v", key, err)
		}
		found = append(found, message)
	}
	return found
}

func endWindows(t *testing.T, database *store.Store, role string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update outbox_role_undelivered_notes set window_opened_at = window_opened_at - $2::interval
		where role = $1 and posted_at is null
	`, role, undeliveredNoteWindow+time.Minute); err != nil {
		t.Fatalf("end the windows of role %s: %v", role, err)
	}
}

const roleUndeliveredExpired = "expired"

func seedOlderNote(t *testing.T, rig *roleRig, role, reference string) model.Event {
	t.Helper()
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	if _, err := rig.database.Pool.Exec(context.Background(), `
		insert into outbox_role_undelivered_notes (event_id, role, issue_key, event_type, keeps, reason, item_ref, window_opened_at)
		values ($1, $2, 'T-1', $3, 3, $4, $5, now())
	`, event.ID, role, event.Type, roleUndeliveredExpired, reference); err != nil {
		t.Fatalf("write the note an older build left of event %d: %v", event.ID, err)
	}
	return event
}

func TestAnOlderBuildsNoteIsStillPosted(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-by-an-older-build"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	const reference = "dispatch://T-1/message/8f14e45f-ceea-467a-9c1e-000000000001"
	event := seedOlderNote(t, rig, role, reference)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))

	outbox.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 0 {
		t.Fatalf("T-1 holds the system messages %+v inside the note's hour, want none yet", posted)
	}
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("T-1 holds the system messages %+v once the note's hour ended, want one", posted)
	}
	for _, want := range []string{"role `" + role + "`", fmt.Sprintf("event %d (message.created), %s: kept 3 times", event.ID, reference)} {
		if !strings.Contains(posted[0].body, want) {
			t.Errorf("the message on T-1 does not say %q:\n%s", want, posted[0].body)
		}
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 1 || comments[0].id != posted[0].id || comments[0].notify {
		t.Fatalf("the outbox's comments are %+v, want the note %s alone, with an event that wakes no route", comments, posted[0].id)
	}
}

func TestAnOlderBuildsNotePostedAgainAfterACrashIsOneMessage(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-mark-lost"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	seedOlderNote(t, rig, role, "dispatch://T-1/message/8f14e45f-ceea-467a-9c1e-000000000001")
	endWindows(t, rig.database, role)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds the system messages %+v once the note's hour ended, want one", posted)
	}
	if _, err := rig.database.Pool.Exec(ctx, `
		update outbox_role_undelivered_notes set posted_at = null, message_id = null, comment_id = null where role = $1
	`, role); err != nil {
		t.Fatalf("undo the note's mark, as a crash before it would leave it: %v", err)
	}

	outbox.passKeptExpiries(ctx, unfenced{})

	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds the system messages %+v after the note was posted again, want the one", posted)
	}
	var unposted int
	if err := rig.database.Pool.QueryRow(ctx, `
		select count(*) from outbox_role_undelivered_notes where role = $1 and posted_at is null
	`, role).Scan(&unposted); err != nil || unposted != 0 {
		t.Fatalf("%d notes are unposted after the second post (%v), want none", unposted, err)
	}
}

func TestAProjectDocumentsEventReachesNoRole(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "project-document-role"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	issueEvent := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	var artifactID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create the project's document: %v", err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		ArtifactID: new(artifactID), Type: "artifact.human_edited", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: artifactID, Name: "notes.md", FromVersion: 1, ToVersion: 2, Editors: []string{"alice"}},
	})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})

	if publishedAt(t, rig.database, event.ID) == nil || publishedAt(t, rig.database, issueEvent.ID) == nil {
		t.Fatalf("the scan left event %d or event %d unpublished, want both published", event.ID, issueEvent.ID)
	}
	lane := keptLane(t, rig.client, role)
	if len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(issueEvent.ID) {
		t.Fatalf("role %s's kept lane holds %d copies, want the issue event's one and none of the project document's", role, len(lane))
	}
	var destinations []string
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(published_destinations, '{}') from event_delivery where id = $1`, event.ID).Scan(&destinations); err != nil {
		t.Fatalf("read event %d's destinations: %v", event.ID, err)
	}
	for _, destination := range destinations {
		if strings.HasPrefix(destination, contracts.RoleTopicPrefix) {
			t.Fatalf("event %d names role topic %s among its destinations %v, want none", event.ID, destination, destinations)
		}
	}
	outbox.passKeptExpiries(ctx, unfenced{})
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, want nothing", rows, event.ID)
	}
	if comments := undeliveredCount(t, rig.database, event.ID); comments != 0 {
		t.Fatalf("event %d has %d undelivered comments, want none", event.ID, comments)
	}
	var notes, comments int
	if err := rig.database.Pool.QueryRow(ctx, `
		select (select count(*) from outbox_role_undelivered_notes),
		       (select count(*) from comments where author ->> 'kind' = 'system')
	`).Scan(&notes, &comments); err != nil {
		t.Fatalf("count the notes and system comments: %v", err)
	}
	if notes != 0 || comments != 0 {
		t.Fatalf("the outbox wrote %d notes and %d system comments, want none", notes, comments)
	}
}

// TestTheRoleUndeliveredNoteIsOneCommentUnderItsWindowsID: the note that an older build left is one
// comment, stored once under its window's id, and the outbox delivers it to whoever follows the
// issue, on the issue's two subjects, and to no route.
func TestTheRoleUndeliveredNoteIsOneCommentUnderItsWindowsID(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-as-a-comment"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := seedOlderNote(t, rig, role, "dispatch://T-1/message/8f14e45f-ceea-467a-9c1e-000000000001")
	deps := rig.withIssueMessages(t, rig.deps())
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	endWindows(t, rig.database, role)
	var window undeliveredWindow
	if err := rig.database.Pool.QueryRow(ctx, `
		select issue_key, role, window_opened_at from outbox_role_undelivered_notes where event_id = $1 and role = $2
	`, event.ID, role).Scan(&window.issueKey, &window.role, &window.openedAt); err != nil {
		t.Fatalf("read the window of event %d: %v", event.ID, err)
	}
	window.notes = []undeliveredNote{{eventID: event.ID}}
	outbox.passKeptExpiries(ctx, unfenced{})

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 || posted[0].id != window.messageID() {
		t.Fatalf("T-1 holds the system comments %+v, want one under the window's id %s", posted, window.messageID())
	}
	var comment, message string
	if err := rig.database.Pool.QueryRow(ctx, `
		select coalesce(comment_id::text, ''), coalesce(message_id::text, '')
		from outbox_role_undelivered_notes where event_id = $1 and role = $2 and posted_at is not null
	`, event.ID, role).Scan(&comment, &message); err != nil {
		t.Fatalf("read the posted note of event %d: %v", event.ID, err)
	}
	if comment != posted[0].id || message != "" {
		t.Fatalf("the note is marked posted by comment %q and message %q, want comment %s alone", comment, message, posted[0].id)
	}
	var messages int
	if err := rig.database.Pool.QueryRow(ctx, `select count(*) from messages where id = $1::uuid`, posted[0].id).Scan(&messages); err != nil || messages != 0 {
		t.Fatalf("%d message rows hold the note (%v), want none", messages, err)
	}

	const subject = "notifications.dispatch.issue.T-1.comment.created"
	arrived := subscribe(t, rig.conn, subject)
	outbox.scan(ctx, unfenced{})
	var created int64
	if err := rig.database.Pool.QueryRow(ctx, `select id from events where type = 'comment.created' and payload ->> 'id' = $1`, posted[0].id).Scan(&created); err != nil {
		t.Fatalf("read the note's comment.created: %v", err)
	}
	destinations, _ := publishedDestinations(t, rig.database, created)
	slices.Sort(destinations)
	if want := []string{subject, "notifications.dispatch.issue.TT.T-1.comment.created"}; !slices.Equal(destinations, want) {
		t.Fatalf("the note was delivered to %v, want the issue's subjects %v alone", destinations, want)
	}
	if note := testwait.Receive(t, "a follower of T-1 to receive the note", arrived); !strings.Contains(string(note.Data), posted[0].id) {
		t.Errorf("a follower of T-1 received %s, want the note %s", note.Data, posted[0].id)
	}

	again, err := deps.PostIssueMessage(ctx, graphWriter, model.SystemMessage{ID: posted[0].id, IssueKey: "T-1", Body: "The same note, posted again."})
	if err != nil || again != posted[0].id {
		t.Fatalf("the note posted again answered %q (%v), want the first post %s", again, err, posted[0].id)
	}
	if after := systemMessages(t, rig.database, "T-1"); len(after) != 1 || after[0].body != posted[0].body {
		t.Fatalf("T-1 holds %+v after the post made again, want the first comment alone", after)
	}
}
