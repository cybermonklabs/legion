package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

// An event on a file an agent's conversation holds is published on no subject of the file:
// nobody can follow such a file, so the topic its envelope must carry, the document form under
// the no-project token, is no destination, and its summary names the file by its slug. A project
// document's event, the control, is published on its document's topic and summarised under its
// project. Were ownerSubjects to return the envelope's topic for the file, the first row would
// list that topic and fail.
func TestAnEventOnAConversationsFileIsPublishedOnNoSubjectOfTheFile(t *testing.T) {
	t.Parallel()
	file := "0b6f1c1e-4b7e-4c55-9a77-5d3c1b9e2f10"
	for _, row := range []struct {
		name, project, topic, summary string
		owners                        []string
	}{
		{"a conversation's file", "", "notifications.dispatch.document._.cover-png.ask.answered",
			"cover-png ask answered: The second one.", nil},
		{"a project's document", "CORE", "notifications.dispatch.document.CORE.cover-png.ask.answered",
			"CORE/cover-png ask answered: The second one.", []string{"notifications.dispatch.document.CORE.cover-png.ask.answered"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			event := model.Event{
				ID: 7, ArtifactID: &file, Project: row.project, Seq: 2, Type: "ask.answered", Notify: true,
				Actor: model.Actor{Kind: "user", ID: "alice"}, CreatedAt: time.Unix(1_766_880_000, 0),
				Payload: map[string]any{"id": "3f1d2c4b-5a6e-4f70-8b9c-0d1e2f3a4b5c", "answer": map[string]any{"user": "alice", "text": "The second one."}},
			}
			item, owners, err := Envelope(event, "cover-png")
			if err != nil {
				t.Fatalf("the envelope of an answer on %s: %v", row.name, err)
			}
			if item.Topic != row.topic || item.PayloadSummary != row.summary || !slices.Equal(owners, row.owners) {
				t.Errorf("the answer on %s has topic %q, summary %q and owner subjects %v; want %q, %q and %v",
					row.name, item.Topic, item.PayloadSummary, owners, row.topic, row.summary, row.owners)
			}
		})
	}
}

// An answer on an ask of a file an agent's conversation holds, opened before such an ask was
// refused, that names a role no session holds ends as an answer on a project document's ask
// ends: the outbox keeps the role's copy to its bound, records role.undelivered on the file and
// on no issue, posts no message, and logs at Info that the event is of a document on no issue.
// The record is then published like any event of the file. Before the owner lock read a file
// with no project, the ask's opening event failed to be written. The copy the asker gets is, but for
// its ids and times, packages/contracts/fixtures/dispatch-events/conversation-file-answer.json, which
// the listener's tests read as the envelope Dispatch writes.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault).
func TestAnAnswerOnAConversationsFileNamingARoleNoSessionHoldsEndsInItsRecordAlone(t *testing.T) {
	logs := &storetest.LockedLog{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, nil))
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "conversation-file-answer-role"
	rig.silent(t, contracts.RoleTopicPrefix+role)
	asker := model.Actor{Kind: "session", ID: "session-asker"}
	var fileID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text))
		returning id::text
	`, asker.ID).Scan(&fileID); err != nil {
		t.Fatalf("create the conversation's file: %v", err)
	}
	const question = "Which photo goes on the cover?"
	var askID string
	if err := rig.database.Pool.QueryRow(ctx, `
		insert into asks (artifact_id, author, question) values ($1::uuid, '{"kind":"session","id":"session-asker"}', $2)
		returning id::text
	`, fileID, question).Scan(&askID); err != nil {
		t.Fatalf("create the file's ask: %v", err)
	}
	seedFollower(t, rig.database, askID, asker.ID)
	appendEvent(t, rig.database, rig.broker, model.Event{
		ArtifactID: new(fileID), Type: "ask.opened", Actor: asker,
		Payload: model.NewAskEventPayload(model.Ask{
			ID: askID, ArtifactID: new(fileID), Author: asker, Question: question, State: "open",
		}, model.ReferenceChanges{}, ""),
	})
	answerAs(t, answerRoute(t, rig.database, rig.broker), askID, "alice",
		"The second one. [@Reviewer](dispatch://role/"+role+") takes it from here.")
	event := answeredEvent(t, rig.database, askID)

	outbox := holding(t, rig.withIssueMessages(t, rig.deps()))
	asked := subscribe(t, rig.conn, contracts.AgentTopicPrefix+">")
	askedOnForm := subscribe(t, rig.conn, "notifications.dispatch.agent.>")
	outbox.scan(ctx, unfenced{})
	holdAskersCopy(t, asker.ID, asked, askedOnForm)
	if lane := keptLane(t, rig.client, role); len(lane) != 1 || envelopeOf(t, lane[0]).SourceEventID != fmt.Sprint(event) {
		t.Fatalf("role %s's kept lane holds %d copies, want the answer's one", role, len(lane))
	}
	expireToTheBound(t, rig, outbox, role, event)
	endWindows(t, rig.database, role)
	outbox.passKeptExpiries(ctx, unfenced{})

	var record int64
	var recordIssue, recordFile *string
	if err := rig.database.Pool.QueryRow(ctx, `
		select id, issue_key, artifact_id::text from events where type = $1 and (payload ->> 'event_id')::bigint = $2
	`, model.RoleUndeliveredEventType, event).Scan(&record, &recordIssue, &recordFile); err != nil {
		t.Fatalf("read event %d's role.undelivered record: %v", event, err)
	}
	if recordIssue != nil || recordFile == nil || *recordFile != fileID {
		t.Fatalf("event %d's role.undelivered record is on issue %v, file %v; want the file %s alone", event, recordIssue, recordFile, fileID)
	}
	if last := expiryRows(t, rig.database, event, role); len(last) != maxRoleKeeps || last[len(last)-1].outcome == nil || *last[len(last)-1].outcome != expiryUndelivered {
		t.Fatalf("the outbox recorded expiries %+v of event %d, want %d ending %s", last, event, maxRoleKeeps, expiryUndelivered)
	}
	var notes, messages int
	if err := rig.database.Pool.QueryRow(ctx, `
		select (select count(*) from outbox_role_undelivered_notes),
		       (select count(*) from messages where author ->> 'kind' = 'system')
	`).Scan(&notes, &messages); err != nil {
		t.Fatalf("count the notes and system messages: %v", err)
	}
	if notes != 0 || messages != 0 {
		t.Fatalf("the outbox wrote %d notes and %d system messages, want none", notes, messages)
	}
	if logged := logs.Lines("is of neither an issue nor an issue's document"); logged != "" {
		t.Fatalf("the outbox logged the conversation file's event at Error:\n%s", logged)
	}
	notice := logs.Lines("is of a document on no issue")
	for _, want := range []string{"level=INFO", fmt.Sprintf("event_id=%d", event), "role=" + role, "document_id=" + fileID} {
		if !strings.Contains(notice, want) {
			t.Fatalf("the outbox's line about the conversation file's event does not say %q:\n%s", want, notice)
		}
	}

	outbox.scan(ctx, unfenced{})
	var published bool
	if err := rig.database.Pool.QueryRow(ctx, `select published_at is not null from events where id = $1`, record).Scan(&published); err != nil {
		t.Fatalf("read whether role.undelivered record %d is published: %v", record, err)
	}
	if !published {
		t.Fatalf("role.undelivered record %d on the conversation's file is unpublished after a scan", record)
	}
}

var (
	askersCopyFixture = filepath.Join(recordFixtures, "conversation-file-answer.json")
	uuidShape         = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
	timeShape         = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$`)
)

// holdAskersCopy takes the copy of the answer that reaches asker's own subject, in either form, and
// holds it, its ids and times replaced (askersCopyShape), to askersCopyFixture, or writes the
// fixture under -update.
func holdAskersCopy(t *testing.T, asker string, agent, form <-chan *natsgo.Msg) {
	t.Helper()
	var held *natsgo.Msg
	deadline := time.After(10 * time.Second)
	for held == nil {
		var message *natsgo.Msg
		select {
		case message = <-agent:
		case message = <-form:
		case <-deadline:
			t.Fatalf("no copy of the answer reached a subject of %s", asker)
		}
		if strings.HasSuffix(message.Subject, "."+asker) {
			held = message
		}
	}
	shaped := askersCopyShape(t, held.Data)
	if *updateRecordFixtures {
		payload, err := json.Marshal(shaped["payload"])
		if err != nil {
			t.Fatalf("encode the asker's copy's event: %v", err)
		}
		shaped["payload"] = string(payload)
		written, err := json.MarshalIndent(shaped, "", "  ")
		if err != nil {
			t.Fatalf("encode the asker's copy: %v", err)
		}
		if err := os.WriteFile(askersCopyFixture, append(written, '\n'), 0o644); err != nil {
			t.Fatalf("write %s: %v", askersCopyFixture, err)
		}
		return
	}
	committed, err := os.ReadFile(askersCopyFixture)
	if err != nil {
		t.Fatalf("read %s: %v", askersCopyFixture, err)
	}
	if want := askersCopyShape(t, committed); !reflect.DeepEqual(shaped, want) {
		t.Fatalf("the asker's copy on %s differs from %s but for its ids and times; rewrite it with -update:\ngot  %v\nwant %v",
			held.Subject, askersCopyFixture, shaped, want)
	}
}

// askersCopyShape is the envelope data with its event decoded, each id the outbox or the database
// chose replaced in order of first appearance, and each time replaced by one time.
func askersCopyShape(t *testing.T, data []byte) map[string]any {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode the asker's copy: %v", err)
	}
	if payload, encoded := envelope["payload"].(string); encoded {
		var event any
		if err := json.Unmarshal([]byte(payload), &event); err != nil {
			t.Fatalf("decode the asker's copy's event: %v", err)
		}
		envelope["payload"] = event
	}
	ids := map[string]string{}
	var shape func(key string, value any) any
	shape = func(key string, value any) any {
		switch typed := value.(type) {
		case map[string]any:
			for _, name := range slices.Sorted(maps.Keys(typed)) {
				typed[name] = shape(name, typed[name])
			}
			return typed
		case []any:
			for index := range typed {
				typed[index] = shape(key, typed[index])
			}
			return typed
		case string:
			switch {
			case key == "event_id" || key == "source_event_id" || key == "dedupe_key" || key == "trace_id":
				return key
			case uuidShape.MatchString(typed):
				if _, seen := ids[typed]; !seen {
					ids[typed] = fmt.Sprintf("00000000-0000-4000-8000-%012d", len(ids)+1)
				}
				return ids[typed]
			case timeShape.MatchString(typed):
				return "2026-12-28T00:00:00Z"
			}
		case float64:
			if key == "id" || key == "opened_event_id" || key == "issued_at" {
				return float64(1)
			}
		}
		return value
	}
	return shape("", envelope).(map[string]any)
}
