package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var everyKeepFrom = time.Now().Add(-maxRoleKeeps * time.Hour).Truncate(time.Millisecond)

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
	deps.Undelivered = background.Undelivered
	return deps
}

type undeliveredComment struct {
	id        string
	issue     string
	document  string
	body      string
	eventID   int64
	eventBody string
	notify    bool
}

func undeliveredComments(t *testing.T, database *store.Store) []undeliveredComment {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select c.id::text, coalesce(c.issue_key, ''), coalesce(c.artifact_id::text, ''), c.body, e.id, coalesce(e.payload ->> 'body', ''), e.notify
		from comments c join events e on e.type = 'comment.created' and e.payload ->> 'id' = c.id::text
		where c.author ->> 'kind' = $1 and c.author ->> 'id' = $2 order by e.id
	`, graphWriter.Kind, graphWriter.ID)
	if err != nil {
		t.Fatalf("read the outbox's comments: %v", err)
	}
	defer rows.Close()
	var found []undeliveredComment
	for rows.Next() {
		var comment undeliveredComment
		if err := rows.Scan(&comment.id, &comment.issue, &comment.document, &comment.body, &comment.eventID, &comment.eventBody, &comment.notify); err != nil {
			t.Fatalf("scan a comment of the outbox's: %v", err)
		}
		found = append(found, comment)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the outbox's comments: %v", err)
	}
	return found
}

func undeliveredEvents(t *testing.T, database *store.Store) (events int) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where type = $1`, model.RoleUndeliveredEventType).Scan(&events); err != nil {
		t.Fatalf("count the role.undelivered events: %v", err)
	}
	return events
}

func lastExpiry(t *testing.T, database *store.Store, eventID int64, role string) (outcome string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select outcome from outbox_role_copy_expiries
		where event_id = $1 and role = $2 order by keep_attempt desc limit 1
	`, eventID, role).Scan(&outcome); err != nil {
		t.Fatalf("read event %d's last expiry on role %s: %v", eventID, role, err)
	}
	return outcome
}

type endsRecorder struct {
	rolesend.UndeliveredWriter
	mu   sync.Mutex
	ends []rolesend.End
}

func (r *endsRecorder) Queue(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	r.mu.Lock()
	r.ends = append(r.ends, end)
	r.mu.Unlock()
	return r.UndeliveredWriter.Queue(ctx, tx, end)
}

func capturedEnds(deps *Deps) *[]rolesend.End {
	recorder := &endsRecorder{UndeliveredWriter: deps.Undelivered}
	deps.Undelivered = recorder
	return &recorder.ends
}

var senderIsTold = map[rolesend.Arrival][]string{
	rolesend.NotDelivered: {
		"Dispatch did not deliver ",
		": it was kept for this role until its three tries were used up, and no session took it. ",
		"To deliver it, find the session that should hold this role, and send it the work again.",
	},
	rolesend.MayHaveArrived: {
		"Dispatch does not know whether ",
		": it was kept for this role until its three tries were used up, and Envoy did not confirm whether a copy arrived. ",
		"Check whether the work is done before you ask for it again.",
	},
}

// requireEnd fails unless the outbox ended event eventID once on role, as arrival, and says that its first try began
// between began and tried.
func requireEnd(t *testing.T, ends []rolesend.End, comment undeliveredComment, eventID int64, role string, arrival rolesend.Arrival, began, tried time.Time) {
	t.Helper()
	if len(ends) != 1 || ends[0].EventID != eventID || ends[0].Role != role ||
		ends[0].FirstTried.Before(began.Truncate(time.Microsecond)) || ends[0].FirstTried.After(tried) || ends[0].Known.Arrival != arrival {
		t.Fatalf("the outbox ended %+v, want event %d ended once on role %s, first tried between %s and %s and %q", ends, eventID, role, began, tried, arrival)
	}
	for outcome, words := range senderIsTold {
		for _, part := range words {
			if told := strings.Contains(comment.body, part); told != (outcome == arrival) {
				t.Fatalf("the stored comment on an end that is %q says %q: %t, want %t:\n%s", arrival, part, told, !told, comment.body)
			}
		}
	}
	if comment.eventBody != comment.body {
		t.Fatalf("the comment's event tells its readers\n%s\nwant the stored comment\n%s", comment.eventBody, comment.body)
	}
}

func endAfterEveryKeep(t *testing.T, rig *roleRig, outbox *Outbox, role string, eventID int64, forwardUnconfirmed bool) (comment undeliveredComment, last envoybustest.KeptCopyExpiry) {
	t.Helper()
	ctx := context.Background()
	for keep := range maxRoleKeeps {
		if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
			t.Fatalf("the outbox wrote %+v after %d keeps, want nothing before the last one ends", comments, keep)
		}
		last = expiryNoticeOf(t, role, newestCopyOf(t, rig, role, eventID))
		keptAt := everyKeepFrom.Add(time.Duration(keep) * time.Hour)
		last.KeptAt, last.DroppedAt = keptAt.UnixMilli(), keptAt.Add(time.Hour).UnixMilli()
		last.ForwardUnconfirmed = forwardUnconfirmed && keep == maxRoleKeeps-1
		if err := rig.client.PublishKeptCopyExpiry(ctx, last); err != nil {
			t.Fatalf("store the notice of keep %d: %v", keep+1, err)
		}
		outbox.passKeptExpiries(ctx, unfenced{})
	}
	comments := undeliveredComments(t, rig.database)
	if len(comments) != 1 {
		t.Fatalf("the outbox's comments are %+v after the third keep ended, want one", comments)
	}
	return comments[0], last
}

func TestARoleNobodyTakesGetsOneCommentAfterThreeKeeps(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-never-held"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	rig.silent(t, contracts.AgentTopicPrefix+">")
	event := rig.routedEvent(t, "TT-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	ends := capturedEnds(&deps)
	outbox := holding(t, deps)
	began := time.Now()
	outbox.scan(ctx, unfenced{})
	tried := time.Now()

	comment, last := endAfterEveryKeep(t, rig, outbox, role, event.ID, false)
	requireEnd(t, *ends, comment, event.ID, role, rolesend.NotDelivered, began, tried)

	if comment.issue != "TT-1" {
		t.Fatalf("the outbox's comment is %+v, want it on TT-1", comment)
	}
	if outcome := lastExpiry(t, rig.database, event.ID, role); outcome != expiryUndelivered {
		t.Fatalf("event %d's last expiry is settled %q, want %s", event.ID, outcome, expiryUndelivered)
	}
	const messageID = "8f14e45f-ceea-467a-9c1e-000000000001"
	if linked := text.Refs(text.ExtractAt(comment.body, text.Origins{})); len(linked) != 1 || linked[0].Kind != "message" || linked[0].ID != messageID {
		t.Fatalf("the comment links %+v, want the event's message %s alone", linked, messageID)
	}
	if comment.notify {
		t.Fatal("the comment's event notifies, want one that wakes no route")
	}

	repeated, err := json.Marshal(last)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.client.JS().Publish(envoybustest.KeptExpiredSubject(role), repeated, natsgo.MsgId("another-listener's-store")); err != nil {
		t.Fatalf("store the last notice under a second message id: %v", err)
	}
	outbox.passKeptExpiries(ctx, unfenced{})
	outbox.scan(ctx, unfenced{})
	outbox.passKeptExpiries(ctx, unfenced{})

	if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
		t.Fatalf("the outbox's comments are %+v after a repeated notice and further passes, want the one", comments)
	}
	if events := undeliveredEvents(t, rig.database); events != 0 {
		t.Fatalf("the outbox wrote %d role.undelivered events beside the comment, want none", events)
	}
	if publishedAt(t, rig.database, comment.eventID) == nil {
		t.Fatal("the scan left the comment's own event unpublished")
	}
	if _, _, destinations := eventState(t, rig.database, comment.eventID); strings.Contains(strings.Join(destinations, " "), contracts.RoleTopicPrefix) {
		t.Fatalf("the comment went to %v, want no role among them", destinations)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != maxRoleKeeps {
		t.Fatalf("role %s's kept lane holds %d copies, want the event's %d keeps and none of the comment", role, len(lane), maxRoleKeeps)
	}
}

func TestTheEndDoesNotDenyACopyThatMayHaveArrived(t *testing.T) {
	t.Parallel()
	rig := newRoleRig(t)
	const role = "expiry-may-have-arrived"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	event := rig.routedEvent(t, "TT-1", role, model.Actor{Kind: "user", ID: "alice"})
	deps := rig.withIssueMessages(t, rig.deps())
	ends := capturedEnds(&deps)
	outbox := holding(t, deps)
	began := time.Now()
	outbox.scan(context.Background(), unfenced{})
	tried := time.Now()

	comment, _ := endAfterEveryKeep(t, rig, outbox, role, event.ID, true)

	requireEnd(t, *ends, comment, event.ID, role, rolesend.MayHaveArrived, began, tried)
}

func projectDocumentAnswer(t *testing.T, rig *roleRig, role string) (event int64, askID, documentID string) {
	t.Helper()
	ctx := context.Background()
	seedProject(t, rig.database)
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('TT', 'notes-md', 'notes.md', 'doc', '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&documentID); err != nil {
		t.Fatalf("create the project's document: %v", err)
	}
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	const question = "Which region goes first?"
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"session","id":"session-asker"}', $2)
		returning id::text
	`, documentID, question).Scan(&askID); err != nil {
		t.Fatalf("create the document's ask: %v", err)
	}
	appendEvent(t, rig.database, rig.broker, model.Event{
		ArtifactID: new(documentID), Type: "ask.opened", Actor: asker,
		Payload: model.NewAskEventPayload(model.Ask{
			ID: askID, ArtifactID: new(documentID), Author: asker, Question: question, State: "open",
		}, model.ReferenceChanges{}, ""),
	})
	answerAs(t, answerRoute(t, rig.database, rig.broker), askID, "alice",
		"East first. [@Reviewer](dispatch://role/"+role+") takes it from here.")
	return answeredEvent(t, rig.database, askID), askID, documentID
}

func issueDocumentEdit(t *testing.T, rig *roleRig, role string) model.Event {
	t.Helper()
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	var documentID string
	if err := rig.database.Pool.QueryRow(context.Background(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, is_primary, created_by)
		values ('T-1', 'TT', 'spec', 'spec.md', 'doc', true, '{"kind":"user","id":"alice"}')
		returning id::text
	`).Scan(&documentID); err != nil {
		t.Fatalf("create T-1's document: %v", err)
	}
	return appendEvent(t, rig.database, rig.broker, model.Event{
		IssueKey: new("T-1"), Type: "artifact.human_edited", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.ArtifactHumanEditedEventPayload{ArtifactID: documentID, Name: "spec.md", FromVersion: 1, ToVersion: 2, Editors: []string{"alice"}},
	})
}

func projectEventCopy(t *testing.T, rig *roleRig, role string) model.Event {
	t.Helper()
	ctx := context.Background()
	seedProject(t, rig.database)
	event := appendEvent(t, rig.database, rig.broker, model.Event{
		ProjectKey: new("TT"), Type: "project.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.ProjectUpdatedEventPayload{Project: model.Project{Name: "Renamed"}},
	})
	if _, err := rig.database.Pool.Exec(ctx, `
		update event_delivery_state set published_at = now(), published_destinations = array[$2] where id = $1
	`, event.ID, contracts.RoleTopicPrefix+role); err != nil {
		t.Fatalf("name role %s among event %d's destinations: %v", role, event.ID, err)
	}
	item, err := envelope(event, "", nil)
	if err != nil {
		t.Fatalf("build event %d's envelope: %v", event.ID, err)
	}
	item.Topic = contracts.RoleTopicPrefix + role
	if err := rig.client.PublishStoredAs(ctx, envoybustest.KeptRoleSubject(role), item, envoybustest.KeptMsgID(item.DedupeKey, role)); err != nil {
		t.Fatalf("keep event %d's copy for role %s: %v", event.ID, role, err)
	}
	return event
}

//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnEndThatIsNotStoredSaysNothingInTheLog(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	rig := newRoleRig(t)
	writer := rig.withIssueMessages(t, rig.deps()).Undelivered
	const gone = 987655
	for _, row := range []struct {
		last error
		says bool
	}{{last: errIntentFenced}, {says: true}} {
		err := writer.UnderSchema(t.Context(), func(ctx context.Context) error {
			tx, err := rig.database.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			commit, err := writer.Queue(ctx, tx, rolesend.End{Role: "end-not-stored", Known: rolesend.TellExpiry("", false), EventID: gone})
			if err != nil {
				return err
			}
			_, err = commit(ctx, func(context.Context, pgx.Tx) error { return row.last })
			return err
		})
		if !errors.Is(err, row.last) {
			t.Fatalf("the end of the copy answered %v, want %v", err, row.last)
		}
		if line := logs.Lines("no comment tells of it"); (line != "") != row.says {
			t.Errorf("after an end whose last statement answered %v the log says %q", row.last, line)
		}
	}
}

//nolint:paralleltest // each row swaps the default logger (logtest.SetDefault).
func TestTheCommentGoesToTheOwnerOfTheEvent(t *testing.T) {
	const role = "owner-of-the-event"
	const untold = "and no comment tells of it"
	for _, row := range []struct {
		name string
		seed func(t *testing.T, rig *roleRig) (event int64, want undeliveredComment, end func())
	}{
		{name: "an issue's document", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			event := issueDocumentEdit(t, rig, role)
			return event.ID, undeliveredComment{issue: "T-1", body: "`artifact.human_edited` about the document dispatch://T-1/spec"}, nil
		}},
		{name: "a project's document", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			event, askID, documentID := projectDocumentAnswer(t, rig, role)
			return event, undeliveredComment{document: documentID, body: "`ask.answered` about dispatch://TT/artifact/notes-md/ask/" + askID}, nil
		}},
		{name: "an issue's change, which has no reference", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			seedIssue(t, rig.database, "T-1", new("role:"+role))
			event := appendEvent(t, rig.database, rig.broker, model.Event{
				IssueKey: new("T-1"), Type: "issue.updated", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: model.IssueEventPayload{Issue: model.Issue{Title: "Renamed"}},
			})
			if _, err := rig.database.Pool.Exec(context.Background(), `update events set created_at = '2026-12-27T21:15:40Z' where id = $1`, event.ID); err != nil {
				t.Fatalf("date event %d: %v", event.ID, err)
			}
			return event.ID, undeliveredComment{issue: "T-1", body: "`issue.updated` about this issue, written at 2026-12-27 21:15 UTC,"}, nil
		}},
		{name: "a closed issue", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
			return event.ID, undeliveredComment{issue: "T-1", body: "`message.created` about dispatch://T-1/message/8f14e45f-ceea-467a-9c1e-000000000001"}, func() {
				if _, err := rig.database.Pool.Exec(context.Background(), `update issues set status = 'done', closed_at = now() where key = 'T-1'`); err != nil {
					t.Fatalf("close T-1: %v", err)
				}
			}
		}},
		{name: "a project's document that is deleted", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			event, _, documentID := projectDocumentAnswer(t, rig, role)
			return event, undeliveredComment{}, func() {
				if _, err := rig.database.Pool.Exec(context.Background(), `
					insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
					values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)
				`, documentID); err != nil {
					t.Fatalf("delete the project's document: %v", err)
				}
			}
		}},
		{name: "a project alone", seed: func(t *testing.T, rig *roleRig) (int64, undeliveredComment, func()) {
			return projectEventCopy(t, rig, role).ID, undeliveredComment{}, nil
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &storetest.LockedLog{}
			logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
			ctx := context.Background()
			rig := newRoleRig(t)
			rig.silent(t, contracts.RoleTopicPrefix+role)
			event, want, end := row.seed(t, rig)
			const laterRole = "owner-of-the-next-event"
			later := rig.routedEvent(t, "T-9", laterRole, model.Actor{Kind: "user", ID: "alice"})
			outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
			outbox.scan(ctx, unfenced{})
			expireUpTo(t, rig, outbox, unfenced{}, role, event, maxRoleKeeps-1)
			if end != nil {
				end()
			}
			expire(t, rig.client, role, newestCopyOf(t, rig, role, event))
			expire(t, rig.client, laterRole, newestCopyOf(t, rig, laterRole, later.ID))
			next, err := rig.client.LastStoredMessage(ctx, envoybustest.KeptExpiredSubject(laterRole))
			if err != nil {
				t.Fatalf("read the later notice back: %v", err)
			}
			statusOf := func() (status string) {
				t.Helper()
				if err := rig.database.Pool.QueryRow(ctx, `select coalesce((select status from issues where key = $1), '')`, want.issue).Scan(&status); err != nil {
					t.Fatalf("read the status of %s: %v", want.issue, err)
				}
				return status
			}
			status := statusOf()

			outbox.passKeptExpiries(ctx, unfenced{})

			if outcome := lastExpiry(t, rig.database, event, role); outcome != expiryUndelivered {
				t.Fatalf("event %d's last expiry is settled %q, want %s", event, outcome, expiryUndelivered)
			}
			if cursor := expiryCursor(t, rig.database); cursor != int64(next.Sequence) {
				t.Fatalf("the expiry cursor is %d, want it at the next event's notice %d", cursor, next.Sequence)
			}
			if rows := expiryRows(t, rig.database, later.ID, laterRole); len(rows) != 1 {
				t.Fatalf("the outbox recorded %+v of the next event, want its one expiry", rows)
			}
			comments, lines := undeliveredComments(t, rig.database), logs.Lines(untold)
			if want.body == "" {
				if len(comments) != 0 {
					t.Fatalf("the outbox wrote %+v about event %d, want no comment", comments, event)
				}
				if strings.Count(lines, "\n") != 1 || !strings.Contains(lines, fmt.Sprintf("event_id=%d", event)) || !strings.Contains(lines, "role="+role) {
					t.Fatalf("the outbox logged %q of event %d, which no comment tells of, want one line that names it and the role", lines, event)
				}
				return
			}
			if len(comments) != 1 || comments[0].issue != want.issue || comments[0].document != want.document {
				t.Fatalf("the outbox's comments are %+v, want one on issue %q, document %q", comments, want.issue, want.document)
			}
			if !strings.HasPrefix(comments[0].body, "Dispatch did not deliver "+want.body+" to the role `"+role+"`. ") {
				t.Fatalf("the comment does not name %s:\n%s", want.body, comments[0].body)
			}
			if lines != "" {
				t.Fatalf("the outbox logged that no comment tells of event %d beside its comment:\n%s", event, lines)
			}
			if after := statusOf(); after != status {
				t.Fatalf("the comment moved %s from %q to %q", want.issue, status, after)
			}
		})
	}
}

func keptToTheLastNotice(t *testing.T, rig *roleRig, outbox *Outbox, role string) model.Event {
	t.Helper()
	event := rig.routedEvent(t, "T-1", role, model.Actor{Kind: "user", ID: "alice"})
	outbox.scan(context.Background(), unfenced{})
	expireUpTo(t, rig, outbox, unfenced{}, role, event.ID, maxRoleKeeps-1)
	if last := expire(t, rig.client, role, newestCopyOf(t, rig, role, event.ID)); last.Attempt != maxRoleKeeps {
		t.Fatalf("event %d's newest copy names attempt %d before the last expiry, want %d", event.ID, last.Attempt, maxRoleKeeps)
	}
	return event
}

func requireNeitherEndNorComment(t *testing.T, rig *roleRig, event model.Event, role string, cursor int64) {
	t.Helper()
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != maxRoleKeeps-1 {
		t.Fatalf("the outbox recorded %+v, want the %d expiries before the last", rows, maxRoleKeeps-1)
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the outbox wrote %+v with no end stored, want no comment", comments)
	}
	if after := expiryCursor(t, rig.database); after != cursor {
		t.Fatalf("the expiry cursor moved from %d to %d with no end stored", cursor, after)
	}
}

func requireOneEndAndOneComment(t *testing.T, rig *roleRig, event model.Event, role string) {
	t.Helper()
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != maxRoleKeeps {
		t.Fatalf("the outbox recorded %+v, want %d expiries", rows, maxRoleKeeps)
	}
	if outcome := lastExpiry(t, rig.database, event.ID, role); outcome != expiryUndelivered {
		t.Fatalf("event %d's last expiry is settled %q, want %s", event.ID, outcome, expiryUndelivered)
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 1 {
		t.Fatalf("the outbox's comments are %+v, want one", comments)
	}
}

//nolint:paralleltest // one row observes the record backend's lock.
func TestTheEndAndItsCommentCommitTogether(t *testing.T) {
	t.Run("the hold is lost before the last lock", func(t *testing.T) {
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "end-with-the-hold-lost"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		deps := rig.withIssueMessages(t, rig.deps())
		armed := armTakeover(t, rig.database, &deps)
		outbox := holding(t, deps)
		event := keptToTheLastNotice(t, rig, outbox, role)
		cursor := expiryCursor(t, rig.database)

		armed.Store(true)
		outbox.passKeptExpiries(ctx, unfenced{})

		if armed.Load() {
			t.Fatal("the pass never reached a holder transaction's first read")
		}
		requireNeitherEndNorComment(t, rig, event, role, cursor)
		next := holding(t, deps)
		next.passKeptExpiries(ctx, unfenced{})
		next.passKeptExpiries(ctx, unfenced{})
		requireOneEndAndOneComment(t, rig, event, role)
	})

	t.Run("the comment cannot be written", func(t *testing.T) {
		const told = "a comment on its issue or document tells of it"
		logs := &storetest.LockedLog{}
		logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
		ctx := context.Background()
		rig := newRoleRig(t)
		const role = "end-with-no-room-for-a-comment"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
		event := keptToTheLastNotice(t, rig, outbox, role)
		cursor := expiryCursor(t, rig.database)
		if _, err := rig.database.Pool.Exec(ctx, `
			create function refuse_comments() returns trigger language plpgsql as
				$$ begin raise exception 'the test takes no comment'; end $$;
			create trigger refuse_comments before insert on comments for each row execute function refuse_comments();
		`); err != nil {
			t.Fatalf("refuse every new comment: %v", err)
		}

		if _, failed := outbox.passKeptExpiries(ctx, unfenced{}); !failed {
			t.Fatal("the pass that could not write the comment did not report failed")
		}

		requireNeitherEndNorComment(t, rig, event, role, cursor)
		if lines := logs.Lines(told); lines != "" {
			t.Fatalf("the outbox logged a comment that it could not write:\n%s", lines)
		}
		if _, err := rig.database.Pool.Exec(ctx, `drop trigger refuse_comments on comments`); err != nil {
			t.Fatalf("take comments again: %v", err)
		}
		outbox.passKeptExpiries(ctx, unfenced{})
		outbox.passKeptExpiries(ctx, unfenced{})
		requireOneEndAndOneComment(t, rig, event, role)
		if lines := logs.Lines(told); strings.Count(lines, "\n") != 1 {
			t.Fatalf("the outbox logged %q once the comment was written, want one line", lines)
		}
	})

	for _, row := range []struct {
		name string
		try  func(rig *triedRig, t *testing.T, event model.Event)
		end  func(*triedRig, *testing.T)
	}{
		{"the batch", func(rig *triedRig, t *testing.T, _ model.Event) {
			rig.fail(t)
			rig.pass(t)
		}, func(rig *triedRig, t *testing.T) { rig.pass(t) }},
		{"the keep-again", func(rig *triedRig, t *testing.T, event model.Event) {
			rig.keep(t)
			rig.pass(t)
			rig.fail(t)
			rig.expireNewest(t, event, false)
		}, (*triedRig).keepAgain},
	} {
		t.Run("the end by age in "+row.name, func(t *testing.T) {
			rig := newTriedRig(t, true)
			event := rig.event(t)
			first := rig.now()
			row.try(rig, t, event)
			rig.age(t, 73*time.Hour)
			requireNeither := func(what string) {
				t.Helper()
				var ends int
				if err := rig.database.Pool.QueryRow(t.Context(), `
					select (select count(*) from event_delivery where refused_destinations is not null)
					     + (select count(*) from outbox_role_copy_expiries where outcome = $1)
				`, expiryUndelivered).Scan(&ends); err != nil {
					t.Fatalf("count the ends: %v", err)
				}
				if comments := undeliveredComments(t, rig.database); ends != 0 || len(comments) != 0 {
					t.Fatalf("%s left %d ends and the comments %+v, want neither", what, ends, comments)
				}
			}

			deps := rig.outbox.deps
			armed := armTakeover(t, rig.database, &deps)
			rig.outbox = holding(t, deps)
			armed.Store(true)
			row.end(rig, t)
			if armed.Load() {
				t.Fatal("the pass never reached the end's transaction")
			}
			requireNeither("the lost hold")

			rig.outbox = holding(t, deps)
			rig.exec(t, `
				create function refuse_comments() returns trigger language plpgsql as
					$$ begin raise exception 'the test takes no comment'; end $$;
				create trigger refuse_comments before insert on comments for each row execute function refuse_comments();
			`)
			row.end(rig, t)
			requireNeither("the refused comment")
			rig.exec(t, `drop trigger refuse_comments on comments`)
			row.end(rig, t)
			rig.requireEventTold(t, event, first, notDelivered, rig.failureWords())
		})
	}

	t.Run("another transaction holds the issue's row", func(t *testing.T) {
		ctx := testwait.Context(t)
		rig := newRoleRig(t)
		const role = "end-behind-the-issue"
		rig.silent(t, contracts.RoleTopicPrefix+role)
		record := backendMatching("select exists (select 1 from duty_holds where name = $1 and holder = $2 and expires_at > now())")
		deps := rig.withIssueMessages(t, rig.deps())
		deps.Store = tracedStore(t, rig.database, backendPIDTrace{record})
		outbox := holding(t, deps)
		event := keptToTheLastNotice(t, rig, outbox, role)
		blocker, err := rig.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blocker.Rollback(context.Background())
		if _, err := blocker.Exec(ctx, `select 1 from issues where key = 'T-1' for update`); err != nil {
			t.Fatalf("lock T-1's row: %v", err)
		}
		passed := make(chan struct{})
		defer func() {
			_ = blocker.Rollback(context.Background())
			testwait.Receive(t, "the pass returning once T-1's row is free", passed)
		}()
		go func() {
			defer close(passed)
			outbox.passKeptExpiries(ctx, unfenced{})
		}()
		waitFor(t, "the end's backend waiting for T-1's row", func() bool {
			select {
			case <-passed:
				t.Fatal("the pass returned before it waited for T-1's row")
			default:
			}
			blocked, err := storetest.QueuedBehind(ctx, blocker, record.pid.Load())
			if err != nil {
				t.Fatalf("read whether the end waits for T-1's row: %v", err)
			}
			return blocked
		})

		if _, err := rig.database.Pool.Exec(ctx, `select 1 from duty_holds where name = $1 for no key update nowait`, publisherHold); err != nil {
			t.Fatalf("the end that waits for T-1's row keeps the hold's row from its renewal: %v", err)
		}

		if err := blocker.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		testwait.Receive(t, "the pass returning once T-1's row is free", passed)
		requireOneEndAndOneComment(t, rig, event, role)
	})
}

func TestAnExpiredCopyWhoseEventIsGoneEndsWithALogLine(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := context.Background()
	rig := newRoleRig(t)
	const role, gone = "expiry-event-gone", 987654
	rig.silent(t, contracts.RoleTopicPrefix+role)
	owedExpiry(t, rig.database, gone, role, 1, 999991, nil)

	holding(t, rig.withIssueMessages(t, rig.deps())).passKeptExpiries(ctx, unfenced{})

	if rows := expiryRows(t, rig.database, gone, role); len(rows) != 1 || rows[0].outcome == nil || *rows[0].outcome != expiryUndelivered {
		t.Fatalf("the gone event's expiries are %+v, want its one settled %s", rows, expiryUndelivered)
	}
	if comments := undeliveredComments(t, rig.database); len(comments) != 0 {
		t.Fatalf("the outbox wrote %+v about an event that is gone, want no comment", comments)
	}
	if lines := logs.Lines("no comment tells of it"); !strings.Contains(lines, fmt.Sprintf("event_id=%d", gone)) {
		t.Fatalf("the outbox logged %q, want a line that names the gone event %d", lines, gone)
	}
	if lane := keptLane(t, rig.client, role); len(lane) != 0 {
		t.Fatalf("role %s's kept lane holds %d copies of an event that is gone, want none", role, len(lane))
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

	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the outbox recorded %+v for event %d, want nothing", rows, event.ID)
	}
	if comments := undeliveredCount(t, rig.database, event.ID); comments != 0 {
		t.Fatalf("event %d has %d undelivered comments, want none", event.ID, comments)
	}
}
