package outbox

import (
	"context"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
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
	deps.PostIssueMessage = background.PostSystemMessage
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

func expireToTheBound(t *testing.T, rig *roleRig, outbox *Outbox, role string, eventID int64) {
	t.Helper()
	expireUpTo(t, rig, outbox, unfenced{}, role, eventID, maxRoleKeeps)
	if records := undeliveredCount(t, rig.database, eventID); records != 1 {
		t.Fatalf("event %d has %d role.undelivered records after its %d keeps, want one", eventID, records, maxRoleKeeps)
	}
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

func restarted(t *testing.T, deps Deps) *Outbox {
	t.Helper()
	return holding(t, deps)
}

func TestAnIssueEventARoleNeverTookIsToldOnTheIssueWhenItsWindowEnds(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-on-the-issue"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	first := holding(t, deps)
	first.scan(ctx, unfenced{})
	expireToTheBound(t, rig, first, role, event.ID)

	first.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 0 {
		t.Fatalf("T-1 holds system messages %+v inside the window's hour, want none yet", posted)
	}

	endWindows(t, rig.database, role)
	second := restarted(t, deps)
	second.passKeptExpiries(ctx, unfenced{})

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages once the window ended, want one", len(posted))
	}
	t.Logf("the message on T-1: %s", posted[0].body)
	var messageID string
	if err := rig.database.Pool.QueryRow(ctx, `select payload ->> 'id' from events where id = $1`, event.ID).Scan(&messageID); err != nil {
		t.Fatalf("read event %d's message id: %v", event.ID, err)
	}
	for _, want := range []string{
		"role `" + role + "`", fmt.Sprintf("event %d (message.created)", event.ID),
		"dispatch://T-1/message/" + messageID, fmt.Sprintf("kept %d times", maxRoleKeeps), "role.undelivered",
	} {
		if !strings.Contains(posted[0].body, want) {
			t.Errorf("the message on T-1 does not say %q:\n%s", want, posted[0].body)
		}
	}
	var notify bool
	if err := rig.database.Pool.QueryRow(ctx, `
		select notify from events where type = 'comment.created' and payload ->> 'id' = $1
	`, posted[0].id).Scan(&notify); err != nil || notify {
		t.Fatalf("the note's comment.created notifies %v (%v), want an event that wakes no route", notify, err)
	}
	second.passKeptExpiries(ctx, unfenced{})
	if posted := systemMessages(t, rig.database, "T-1"); len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages after a further pass, want the one", len(posted))
	}
}

func TestTwoEventsOneRoleDidNotTakeWithinTheHourAreNamedInOneMessage(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-twice-in-the-hour"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	alice := model.Actor{Kind: "user", ID: "alice"}
	first := rig.routedEvent(t, "T-1", role, alice)
	second := rig.laterEvent(t, "T-1", alice)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, first.ID)
	expireToTheBound(t, rig, outbox, role, second.ID)

	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages, want one naming both events", len(posted))
	}
	for _, want := range []string{"2 events", fmt.Sprintf("event %d (", first.ID), fmt.Sprintf("event %d (", second.ID)} {
		if !strings.Contains(posted[0].body, want) {
			t.Errorf("the message on T-1 does not say %q:\n%s", want, posted[0].body)
		}
	}
}

func TestAnEventARoleDidNotTakeAfterItsWindowEndedOpensANewWindow(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-after-the-window"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	alice := model.Actor{Kind: "user", ID: "alice"}
	first := rig.routedEvent(t, "T-1", role, alice)
	second := rig.laterEvent(t, "T-1", alice)
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, first.ID)
	endWindows(t, rig.database, role)
	expireToTheBound(t, rig, outbox, role, second.ID)

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages once the first window ended, want its one", len(posted))
	}
	if !strings.Contains(posted[0].body, fmt.Sprintf("event %d (", first.ID)) || strings.Contains(posted[0].body, fmt.Sprintf("event %d (", second.ID)) {
		t.Fatalf("the first window's message names the wrong events:\n%s", posted[0].body)
	}
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})
	posted = systemMessages(t, rig.database, "T-1")
	if len(posted) != 2 || !strings.Contains(posted[1].body, fmt.Sprintf("event %d (", second.ID)) ||
		strings.Contains(posted[1].body, fmt.Sprintf("event %d (", first.ID)) {
		t.Fatalf("T-1 holds %d system messages, want a second naming event %d alone: %+v", len(posted), second.ID, posted)
	}
}

func TestADocumentEventARoleNeverTookIsToldOnTheDocumentsIssue(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-on-the-document"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	if _, err := rig.database.Pool.Exec(ctx, `update events set published_at = now() where issue_key = 'T-1'`); err != nil {
		t.Fatalf("publish T-1's own event: %v", err)
	}
	var artifactID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('T-1', 'TT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create T-1's document: %v", err)
	}
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "artifact.human_edited", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: artifactID, Name: "spec.md", FromVersion: 1, ToVersion: 2, Editors: []string{"alice"}},
	})
	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(event.ID) {
		t.Fatalf("role %s's kept lane holds %d copies, want the document event's one", role, len(lane))
	}
	expireToTheBound(t, rig, outbox, role, event.ID)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	posted := systemMessages(t, rig.database, "T-1")
	if len(posted) != 1 {
		t.Fatalf("T-1 holds %d system messages, want one about its document's event", len(posted))
	}
	for _, want := range []string{fmt.Sprintf("event %d (artifact.human_edited)", event.ID), "on the document dispatch://T-1/spec"} {
		if !strings.Contains(posted[0].body, want) {
			t.Errorf("the message on T-1 does not say %q:\n%s", want, posted[0].body)
		}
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
	if err := rig.database.Pool.QueryRow(ctx, `select coalesce(published_destinations, '{}') from events where id = $1`, event.ID).Scan(&destinations); err != nil {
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
	if records := undeliveredCount(t, rig.database, event.ID); records != 0 {
		t.Fatalf("event %d has %d role.undelivered records, want none", event.ID, records)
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

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnAnswerOnAProjectDocumentNamingARoleNoSessionHoldsEndsInItsRecordAlone(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "project-document-answer-role"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	if _, err := rig.database.Pool.Exec(ctx, `insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`); err != nil {
		t.Fatalf("create the project: %v", err)
	}
	var artifactID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&artifactID); err != nil {
		t.Fatalf("create the project's document: %v", err)
	}
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	const question = "Which region goes first?"
	var askID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"session","id":"session-asker"}', $2)
		returning id::text
	`, artifactID, question).Scan(&askID); err != nil {
		t.Fatalf("create the document's ask: %v", err)
	}
	seedFollower(t, rig.database, askID, asker.ID)
	appendEvent(t, rig.database, rig.broker, model.Event{
		ArtifactID: new(artifactID), Type: "ask.opened", Actor: asker,
		Payload: model.NewAskEventPayload(model.Ask{
			ID: askID, ArtifactID: new(artifactID), Author: asker, Question: question, State: "open",
		}, model.ReferenceChanges{}, ""),
	})
	answerAs(t, answerRoute(t, rig.database, rig.broker), askID, "alice",
		"East first. [@Reviewer](dispatch://role/"+role+") takes it from here.")
	event := answeredEvent(t, rig.database, askID)

	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	outbox.scan(ctx, unfenced{})
	if lane := keptLane(t, rig.client, role); len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(event) {
		t.Fatalf("role %s's kept lane holds %d copies, want the answer's one", role, len(lane))
	}
	expireToTheBound(t, rig, outbox, role, event)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	var recordIssue, recordDocument *string
	if err := rig.database.Pool.QueryRow(ctx, `
		select issue_key, artifact_id::text from events where type = $1 and (payload ->> 'event_id')::bigint = $2
	`, model.RoleUndeliveredEventType, event).Scan(&recordIssue, &recordDocument); err != nil {
		t.Fatalf("read event %d's role.undelivered record: %v", event, err)
	}
	if recordIssue != nil || recordDocument == nil || *recordDocument != artifactID {
		t.Fatalf("event %d's role.undelivered record is on issue %v, document %v; want the document %s alone", event, recordIssue, recordDocument, artifactID)
	}
	rows := expiryRows(t, rig.database, event, role)
	if len(rows) != maxRoleKeeps {
		t.Fatalf("the outbox recorded %d expiries of event %d, want %d", len(rows), event, maxRoleKeeps)
	}
	for _, row := range rows {
		if !row.settled || row.failures != 0 {
			t.Fatalf("expiry %d of event %d is %+v, want settled with no failed attempt", row.attempt, event, row)
		}
	}
	if last := rows[len(rows)-1]; last.outcome == nil || *last.outcome != expiryUndelivered {
		t.Fatalf("the last expiry of event %d settled %v, want %s", event, last.outcome, expiryUndelivered)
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
	if logged := logs.Lines("is of neither an issue nor an issue's document"); logged != "" {
		t.Fatalf("the outbox logged the project document's event at Error:\n%s", logged)
	}
	notice := logs.Lines("is of a project document")
	for _, want := range []string{"level=INFO", fmt.Sprintf("event_id=%d", event), "role=" + role, "document_id=" + artifactID} {
		if !strings.Contains(notice, want) {
			t.Fatalf("the outbox's line about the project document's event does not say %q:\n%s", want, notice)
		}
	}
}

// TestTheRoleUndeliveredNoteIsOneCommentUnderItsWindowsID: the note is one comment, stored once under
// its window's id, and the outbox delivers it as main delivers the note's message: to whoever
// follows the issue, on the issue's two subjects, and to no route.
func TestTheRoleUndeliveredNoteIsOneCommentUnderItsWindowsID(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "undelivered-as-a-comment"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	outbox := holding(t, deps)
	outbox.scan(ctx, unfenced{})
	expireToTheBound(t, rig, outbox, role, event.ID)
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
