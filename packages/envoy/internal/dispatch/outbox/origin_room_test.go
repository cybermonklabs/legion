package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatsstream"
)

type roomCopy struct {
	bytes    int
	msgID    string
	envelope contracts.Envelope
	frame    struct {
		Project  string `json:"project"`
		IssueKey string `json:"issue_key"`
		Payload  struct {
			ID      string `json:"id"`
			Body    string `json:"body"`
			Omitted bool   `json:"payload_omitted"`
		} `json:"payload"`
	}
}

func newestStored(t *testing.T, rig *roleRig, subject string) roomCopy {
	t.Helper()
	js, err := rig.conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stored, err := js.GetLastMsg(testnatsstream.NotificationsStream, subject)
	if err != nil {
		t.Fatalf("read the newest copy on %s: %v", subject, err)
	}
	read := roomCopy{
		bytes: (&natsgo.Msg{Header: stored.Header, Data: stored.Data}).Size(),
		msgID: stored.Header.Get(natsgo.MsgIdHdr),
	}
	if err := json.Unmarshal(stored.Data, &read.envelope); err != nil {
		t.Fatalf("decode the copy on %s: %v", subject, err)
	}
	if err := json.Unmarshal([]byte(read.envelope.Payload), &read.frame); err != nil {
		t.Fatalf("decode the event of the copy on %s: %v", subject, err)
	}
	return read
}

type roomSend struct {
	rig    *roomRig
	event  model.Event
	holder string
}

func (s roomSend) send(t *testing.T) (subject string) {
	t.Helper()
	s.rig.outbox.scan(context.Background(), unfenced{})
	return s.copySubject(t)
}

func (s roomSend) copySubject(t *testing.T) string {
	t.Helper()
	if s.rig.form {
		return dispatchForm(t, "TT", s.holder)
	}
	return contracts.LegacyAgentSubject(s.holder)
}

type roomRig struct {
	*roleRig
	outbox *Outbox
	form   subjectnames.SessionCopyForm
	writer model.Actor
}

func newRoomRig(t *testing.T, form subjectnames.SessionCopyForm) *roomRig {
	t.Helper()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	deps := rig.withIssueMessages(t, rig.deps())
	deps.SessionCopyForm = form
	return &roomRig{roleRig: rig, outbox: holding(t, deps), form: form, writer: model.Actor{Kind: "user", ID: "alice"}}
}

func roomPost(n int) string { return fmt.Sprintf("8f14e45f-ceea-467a-9c1e-%012d", n) }

func (r *roomRig) owe(t *testing.T, n, bodyBytes int) roomSend {
	t.Helper()
	return r.oweEvent(t, n, model.Event{Type: "message.created", Payload: model.MessageEventPayload{Message: model.Message{
		ID: roomPost(n), IssueKey: new("T-1"), Author: r.writer, Body: strings.Repeat("a", bodyBytes),
	}}})
}

func (r *roomRig) oweEvent(t *testing.T, n int, event model.Event) roomSend {
	t.Helper()
	s := roomSend{rig: r, holder: fmt.Sprintf("ses_room_%d", n)}
	route := "session:" + s.holder
	if _, err := r.database.Pool.Exec(t.Context(), `update issues set route = $1 where key = 'T-1'`, route); err != nil {
		t.Fatalf("route the issue to %s: %v", route, err)
	}
	event.IssueKey, event.Actor = new("T-1"), r.writer
	s.event = appendEvent(t, r.database, r.broker, event)
	if _, err := r.database.Pool.Exec(t.Context(),
		`update events set created_at = '2026-12-29T00:00:00.123456Z' where id = $1`, s.event.ID); err != nil {
		t.Fatalf("date event %d: %v", s.event.ID, err)
	}
	return s
}

func TestAPublishersMessageLeavesRoomForTheOriginHeader(t *testing.T) {
	t.Parallel()
	for name, form := range map[string]subjectnames.SessionCopyForm{"on the agent subject": false, "on Dispatch's form": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			leavesRoomForTheOriginHeader(t, form)
		})
	}
}

func leavesRoomForTheOriginHeader(t *testing.T, form subjectnames.SessionCopyForm) {
	t.Helper()
	rig := newRoomRig(t, form)
	send := func(n, bodyBytes int) (model.Event, roomCopy) {
		t.Helper()
		s := rig.owe(t, n, bodyBytes)
		return s.event, newestStored(t, rig.roleRig, s.send(t))
	}
	const calibration = 1_000
	first, measured := send(1, calibration)
	limit := int(rig.conn.MaxPayload())
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - measured.bytes

	whole, copied := send(2, atRoom)
	if len(fmt.Sprint(whole.ID)) != len(fmt.Sprint(first.ID)) {
		t.Fatalf("UNKNOWN: events %d and %d have ids of different lengths, so the first measures the second wrong", first.ID, whole.ID)
	}
	if copied.bytes+native.OriginHeaderRoomBytes != limit {
		t.Fatalf("UNKNOWN: the copy of event %d takes %d bytes, which leaves %d of %d free, want %d", whole.ID, copied.bytes, limit-copied.bytes, limit, native.OriginHeaderRoomBytes)
	}
	if copied.frame.Payload.Omitted || len(copied.frame.Payload.Body) != atRoom {
		t.Fatalf("a copy that leaves %d bytes free arrived with %d bytes of its %d-byte body, its payload left out %t; want it whole",
			native.OriginHeaderRoomBytes, len(copied.frame.Payload.Body), atRoom, copied.frame.Payload.Omitted)
	}

	past, small := send(3, atRoom+1)
	if !small.frame.Payload.Omitted || small.frame.Payload.Body != "" {
		t.Fatalf("a copy that leaves %d bytes free arrived with %d bytes of body, its payload left out %t; want the small copy",
			native.OriginHeaderRoomBytes-1, len(small.frame.Payload.Body), small.frame.Payload.Omitted)
	}
	renamed := strings.NewReplacer(
		events.EnvelopeEventID(whole.ID), events.EnvelopeEventID(past.ID), "ses_room_2", "ses_room_3")
	for _, name := range []struct{ field, got, want string }{
		{"message id", small.msgID, renamed.Replace(copied.msgID)},
		{"event id", small.envelope.EventID, renamed.Replace(copied.envelope.EventID)},
		{"dedupe key", small.envelope.DedupeKey, renamed.Replace(copied.envelope.DedupeKey)},
		{"topic", small.envelope.Topic, renamed.Replace(copied.envelope.Topic)},
		{"project", small.frame.Project, "TT"},
		{"issue", small.frame.IssueKey, "T-1"},
		{"post", small.frame.Payload.ID, "8f14e45f-ceea-467a-9c1e-000000000003"},
	} {
		if name.got != name.want {
			t.Errorf("the small copy's %s is %q, want %q", name.field, name.got, name.want)
		}
	}
	for _, event := range []model.Event{whole, past} {
		if publishedAt(t, rig.database, event.ID) == nil {
			t.Errorf("event %d is not published", event.ID)
		}
	}
}

// TestASmallCopyIsTakenWhateverTheLengthOfItsWritersTitle has a writer whose session title is half the
// max payload, so that the title under the event's actor and under the post's author fills it.
func TestASmallCopyIsTakenWhateverTheLengthOfItsWritersTitle(t *testing.T) {
	t.Parallel()
	rig := newRoomRig(t, false)
	rig.writer.Origin = &model.ActorOrigin{SessionTitle: strings.Repeat("t", int(rig.conn.MaxPayload())/2)}
	s := rig.owe(t, 1, 1_000)
	small := newestStored(t, rig.roleRig, s.send(t))
	if !small.frame.Payload.Omitted || small.frame.Payload.ID != "8f14e45f-ceea-467a-9c1e-000000000001" {
		t.Errorf("the copy of %d bytes has the post %q and its payload left out %t, want the small copy of the event's post",
			small.bytes, small.frame.Payload.ID, small.frame.Payload.Omitted)
	}
	if publishedAt(t, rig.database, s.event.ID) == nil {
		t.Errorf("event %d is not published", s.event.ID)
	}
}

// TestASmallCopyIsTakenWhateverTheLengthOfTheNamesItKeeps has, in each case, one name or one list of names
// longer than the max payload among what a small copy keeps. A message to a role has no copy on its issue's
// route, so the case of its target reads the copy on the issue's topic.
func TestASmallCopyIsTakenWhateverTheLengthOfTheNamesItKeeps(t *testing.T) {
	t.Parallel()
	const session = "01a1e182-0be0-7786-b3f7-a997f855c04b"
	comment := func(writer model.Actor) model.CommentEventPayload {
		return model.CommentEventPayload{Comment: model.Comment{ID: roomPost(1), IssueKey: new("T-1"), Author: writer, Body: "one"}}
	}
	for _, tc := range []struct {
		name    string
		token   bool
		event   func(writer model.Actor, long string) model.Event
		onTopic bool
	}{
		{name: "its writer's token", token: true, event: func(writer model.Actor, _ string) model.Event {
			return model.Event{Type: "comment.created", Payload: comment(writer)}
		}},
		{name: "its document", event: func(writer model.Actor, long string) model.Event {
			payload := comment(writer)
			payload.ArtifactName = long
			return model.Event{Type: "comment.created", Payload: payload}
		}},
		{name: "the sessions of its ask", event: func(writer model.Actor, long string) model.Event {
			payload := comment(writer)
			payload.AskID, payload.AskSessions = new("7f3c9a2e-1b4d-4e8f-9a6c-2d5e8b1f4a70"), slices.Repeat([]string{session}, len(long)/len(session))
			return model.Event{Type: "comment.created", Payload: payload}
		}},
		{name: "the role it is to", onTopic: true, event: func(writer model.Actor, long string) model.Event {
			return model.Event{Type: "message.created", Payload: model.MessageEventPayload{Message: model.Message{
				ID: roomPost(1), IssueKey: new("T-1"), Author: writer, Body: "one", Target: new("role:" + long),
			}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoomRig(t, false)
			limit := int(rig.conn.MaxPayload())
			long := strings.Repeat("n", limit)
			if tc.token {
				rig.writer.Act = &model.ActorAct{TokenName: long}
			}
			s := rig.oweEvent(t, 1, tc.event(rig.writer, long))
			subject := s.send(t)
			if tc.onTopic {
				subject = contracts.DispatchIssueSubject("TT", "T-1", s.event.Type)
			}
			small := newestStored(t, rig.roleRig, subject)
			if !small.frame.Payload.Omitted || small.frame.Payload.ID != roomPost(1) {
				t.Errorf("the copy of %d bytes has the post %q and its payload left out %t, want the small copy of the event's post",
					small.bytes, small.frame.Payload.ID, small.frame.Payload.Omitted)
			}
			if small.bytes+native.OriginHeaderRoomBytes > limit {
				t.Errorf("the small copy of %d bytes leaves %d of %d free, want %d", small.bytes, limit-small.bytes, limit, native.OriginHeaderRoomBytes)
			}
			if publishedAt(t, rig.database, s.event.ID) == nil {
				t.Errorf("event %d is not published", s.event.ID)
			}
		})
	}
}
