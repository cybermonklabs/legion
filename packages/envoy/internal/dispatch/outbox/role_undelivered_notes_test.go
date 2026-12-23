package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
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
)

// withIssueMessages is deps posting through a Dispatch API server of its own on the rig's database
// and broker, as cmd/dispatch passes it (api.Background.PostSystemMessage): the note about the
// events a role did not take is written by the API's issue comment writer.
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

// systemMessage is one note an outbox's system actor posted on an issue.
type systemMessage struct {
	id   string
	body string
}

// systemMessages is every comment on issue key written by a system actor, oldest first.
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

// expireToTheBound ends eventID's copies for role undelivered: it runs the event's copies through
// every keep of the bound (expireUpTo), so the outbox keeps the event again until its bound and
// then records it undelivered.
func expireToTheBound(t *testing.T, rig *roleRig, outbox *Outbox, role string, eventID int64) {
	t.Helper()
	expireUpTo(t, rig, outbox, unfenced{}, role, eventID, maxRoleKeeps)
	if records := undeliveredCount(t, rig.database, eventID); records != 1 {
		t.Fatalf("event %d has %d role.undelivered records after its %d keeps, want one", eventID, records, maxRoleKeeps)
	}
}

// endWindows moves every unposted window of role back past its hour, as the hour passing would.
func endWindows(t *testing.T, database *store.Store, role string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `
		update outbox_role_undelivered_notes set window_opened_at = window_opened_at - $2::interval
		where role = $1 and posted_at is null
	`, role, undeliveredNoteWindow+time.Minute); err != nil {
		t.Fatalf("end the windows of role %s: %v", role, err)
	}
}

// restarted is a second outbox on deps, as a Dispatch process started after the first one stopped
// has: an instance of its own, holding the publisher hold, and nothing in memory of the first.
func restarted(t *testing.T, deps Deps) *Outbox {
	t.Helper()
	return holding(t, deps)
}

// An issue event a role never took is told on the issue: once its window's hour has ended, one
// message written by the outbox's system actor names the event, its type, the post it carries, the
// role and its keeps. Inside the hour nothing is posted. The window is opened by one outbox process
// and posted by another, started afresh with nothing in memory of it, so its state is in Postgres.
// With the window pass taken away (role.undelivered alone), nothing is posted on the issue.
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

// Two events one role did not take on one issue within the window's hour are named in one message.
// With the window pass taken away, nothing is posted.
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

// An event a role did not take after its window's hour has ended opens a window of its own, posted
// in a message of its own once that hour ends; the first window's message names the first event
// alone. With the window pass taken away, nothing is posted.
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

// A document event a role did not take is told on the document's issue, whose route the role is,
// as an issue message that names the document and links it by the address the dashboard copies
// for it (refs.ArtifactRef): an issue's primary document, as here, is dispatch://<issue>/spec. A
// document of an issue writes its events on that issue (store.OwnerOf), naming the document in
// their payload, as a person's settled edit does here. With the window pass taken away, nothing is
// posted; with the address written by hand, it reads dispatch://T-1/artifact/spec.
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

// A project document's event reaches no role by its route, so no message about it is owed: an
// event's route is read from its issue or from its document's issue (readBatchSQL,
// coalesce(i.route, ai.route)), and a project document has neither. The outbox keeps no copy of
// such an event for the role its project's issue routes to, names no role among its destinations,
// records no expiry or role.undelivered event for it, notes it for no window and posts no message
// about it. The issue's own event, routed to the same role, is kept on the role's kept lane in the
// same scan, so the lane read sees a copy where one is kept. With a route planted on every event of
// no issue in the batch read, the project document's event is kept for the role and the test
// fails. A role an answer on a project document's ask names is reached all the same
// (TestAnAnswerOnAProjectDocumentNamingARoleNoSessionHoldsEndsInItsRecordAlone).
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

// An answer to an ask on a project document that names a role no session holds is kept for the
// role (addAnswerParties) and, once maxRoleKeeps keeps have expired with no session taking it, is
// recorded undelivered: the role.undelivered record is appended in the document's history, and
// that record is all its notice, since a message about undelivered copies is posted on an issue
// alone. No note is written, no message is posted, no expiry row counts a failed attempt, and
// noteUndelivered logs one Info line naming the event, the role and the document, and no Error
// line. With noteUndelivered's project-document branch taken out, the event falls to its Error
// line and the row fails.
//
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
	// The ask route appends the ask's ask.opened with its row, the event the answer route reads
	// the ask's identity from (events.OpenedEventIDs).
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

// The note about the events a role did not take is one comment on the issue, stored under the id
// its window derives (undeliveredWindow.messageID) and marked posted in the note's comment column
// alone: no message row holds it and the note names none. A post made again under the window's id,
// as a process that died between its post and its mark makes it, finds the comment the first post
// wrote and writes no second one. Production change that fails it: a note written as a message, a
// comment under an id of its own, or a mark that names the post in message_id.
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

	again, err := deps.PostIssueMessage(ctx, graphWriter, model.SystemMessage{ID: posted[0].id, IssueKey: "T-1", Body: "The same note, posted again."})
	if err != nil || again != posted[0].id {
		t.Fatalf("the note posted again answered %q (%v), want the first post %s", again, err, posted[0].id)
	}
	if after := systemMessages(t, rig.database, "T-1"); len(after) != 1 || after[0].body != posted[0].body {
		t.Fatalf("T-1 holds %+v after the post made again, want the first comment alone", after)
	}
}
