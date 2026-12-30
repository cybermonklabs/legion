package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames"
	"github.com/sjawhar/envoy/internal/dispatch/subjectnames/subjectnamestest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/roleresolution"
	"github.com/sjawhar/envoy/testnatsstream"
)

type roomCopy struct {
	bytes        int
	attemptBytes int
	msgID        string
	envelope     contracts.Envelope
	frame        struct {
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
	size := (&natsgo.Msg{Header: stored.Header, Data: stored.Data}).Size()
	withoutAttempt := maps.Clone(stored.Header)
	withoutAttempt.Del("Envoy-Keep-Attempt")
	read := roomCopy{
		bytes:        size,
		attemptBytes: size - (&natsgo.Msg{Header: withoutAttempt, Data: stored.Data}).Size(),
		msgID:        stored.Header.Get(natsgo.MsgIdHdr),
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
	role   string
	holder string
}

func (s roomSend) copySubject(t *testing.T) string {
	t.Helper()
	if s.rig.form {
		return dispatchForm(t, "TT", s.holder)
	}
	return contracts.LegacyAgentSubject(s.holder)
}

func (s roomSend) claim(t *testing.T) {
	t.Helper()
	s.rig.claim(t, s.role, s.holder, roleresolution.SessionEntry{SelfSubscribed: true})
}

type roomPath struct {
	name      string
	session   bool
	toSession bool
	send      func(t *testing.T, s roomSend) (subject string)
}

func roomPaths() []roomPath {
	scan := func(s roomSend) { s.rig.outbox.scan(context.Background(), unfenced{}) }
	keptThenEnded := func(t *testing.T, s roomSend) {
		t.Helper()
		scan(s)
		lane := keptLane(t, s.rig.client, s.role)
		if len(lane) != 1 {
			t.Fatalf("role %s's kept lane holds %d copies after the scan, want one", s.role, len(lane))
		}
		expire(t, s.rig.client, s.role, lane[0])
	}
	return []roomPath{
		{name: "the event batch", session: true, toSession: true, send: func(t *testing.T, s roomSend) string {
			scan(s)
			return s.copySubject(t)
		}},
		{name: "a role forward", toSession: true, send: func(t *testing.T, s roomSend) string {
			s.claim(t)
			scan(s)
			return s.copySubject(t)
		}},
		{name: "a keep for the role's next holder", send: func(_ *testing.T, s roomSend) string {
			scan(s)
			return envoybustest.KeptRoleSubject(s.role)
		}},
		{name: "a keep made again", send: func(t *testing.T, s roomSend) string {
			keptThenEnded(t, s)
			s.rig.outbox.passKeptExpiries(context.Background(), unfenced{})
			return envoybustest.KeptRoleSubject(s.role)
		}},
		{name: "the forward of a copy whose keep ended", toSession: true, send: func(t *testing.T, s roomSend) string {
			keptThenEnded(t, s)
			s.claim(t)
			s.rig.outbox.passKeptExpiries(context.Background(), unfenced{})
			return s.copySubject(t)
		}},
	}
}

type roomRig struct {
	*roleRig
	outbox *Outbox
	path   roomPath
	form   subjectnames.SessionCopyForm
	writer model.Actor
}

func newRoomRig(t *testing.T, path roomPath, form subjectnames.SessionCopyForm) *roomRig {
	t.Helper()
	rig := newRoleRig(t)
	seedIssue(t, rig.database, "T-1", nil)
	deps := rig.withIssueMessages(t, rig.deps())
	deps.SessionCopyForm = form
	return &roomRig{roleRig: rig, outbox: holding(t, deps), path: path, form: form, writer: model.Actor{Kind: "user", ID: "alice"}}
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
	s := roomSend{rig: r, role: fmt.Sprintf("room-role-%d", n), holder: fmt.Sprintf("ses_room_%d", n)}
	route := "role:" + s.role
	if r.path.session {
		route = "session:" + s.holder
	}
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
	for _, path := range roomPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			leavesRoomForTheOriginHeader(t, path, false)
		})
		if path.toSession {
			t.Run(path.name+" on Dispatch's form", func(t *testing.T) {
				t.Parallel()
				leavesRoomForTheOriginHeader(t, path, true)
			})
		}
	}
}

func leavesRoomForTheOriginHeader(t *testing.T, path roomPath, form subjectnames.SessionCopyForm) {
	t.Helper()
	rig := newRoomRig(t, path, form)
	send := func(n, bodyBytes int) (model.Event, roomCopy) {
		t.Helper()
		s := rig.owe(t, n, bodyBytes)
		return s.event, newestStored(t, rig.roleRig, path.send(t, s))
	}
	const calibration = 1_000
	first, measured := send(1, calibration)
	limit := int(rig.conn.MaxPayload())
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - (measured.bytes - measured.attemptBytes)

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
	if copied.attemptBytes != 0 || small.attemptBytes != measured.attemptBytes {
		t.Errorf("the attempt's header takes %d bytes in the copy at the limit and %d in the small copy, want 0 and the first copy's %d", copied.attemptBytes, small.attemptBytes, measured.attemptBytes)
	}
	renamed := strings.NewReplacer(
		events.EnvelopeEventID(whole.ID), events.EnvelopeEventID(past.ID), "room-role-2", "room-role-3", "ses_room_2", "ses_room_3")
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
	for _, path := range roomPaths() {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			rig := newRoomRig(t, path, false)
			rig.writer.Origin = &model.ActorOrigin{SessionTitle: strings.Repeat("t", int(rig.conn.MaxPayload())/2)}
			s := rig.owe(t, 1, 1_000)
			small := newestStored(t, rig.roleRig, path.send(t, s))
			if !small.frame.Payload.Omitted || small.frame.Payload.ID != "8f14e45f-ceea-467a-9c1e-000000000001" {
				t.Errorf("the copy of %d bytes has the post %q and its payload left out %t, want the small copy of the event's post",
					small.bytes, small.frame.Payload.ID, small.frame.Payload.Omitted)
			}
			if publishedAt(t, rig.database, s.event.ID) == nil {
				t.Errorf("event %d is not published", s.event.ID)
			}
		})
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
			path := roomPaths()[0]
			rig := newRoomRig(t, path, false)
			limit := int(rig.conn.MaxPayload())
			long := strings.Repeat("n", limit)
			if tc.token {
				rig.writer.Act = &model.ActorAct{TokenName: long}
			}
			s := rig.oweEvent(t, 1, tc.event(rig.writer, long))
			subject := path.send(t, s)
			if tc.onTopic {
				subject = contracts.LegacyDispatchIssueSubject("T-1", s.event.Type)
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

func TestAKeptCopyIsHandedOverInTheRoomItLeft(t *testing.T) {
	t.Parallel()
	t.Run("on the holder's agent subject", func(t *testing.T) {
		t.Parallel()
		handsOverInTheRoomItLeft(t, false)
	})
	t.Run("on Dispatch's form", func(t *testing.T) {
		t.Parallel()
		handsOverInTheRoomItLeft(t, true)
	})
}

func handsOverInTheRoomItLeft(t *testing.T, form subjectnames.SessionCopyForm) {
	t.Helper()
	rig := newRoleRig(t)
	const role, holder = "room-handover", "ses_room_handover"
	seedIssue(t, rig.database, "T-1", new("role:"+role))
	limit := int(rig.conn.MaxPayload())
	event := model.Event{ID: 1, IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "user", ID: "alice"}}
	body := func(bytes int) model.Event {
		sized := event
		sized.Payload = model.MessageEventPayload{Message: model.Message{ID: "8f14e45f-ceea-467a-9c1e-000000000001", IssueKey: new("T-1"), Body: strings.Repeat("a", bytes)}}
		return sized
	}
	const calibration = 1_000
	item, err := envelope(body(calibration), "", nil)
	if err != nil {
		t.Fatalf("build the event's envelope: %v", err)
	}
	item.Topic = subjectnamestest.RoleTopic(role)
	encoded, err := json.Marshal(item)
	if err != nil {
		t.Fatalf("encode the event's envelope: %v", err)
	}
	header := natsgo.Header{
		natsgo.MsgIdHdr:          []string{envoybustest.KeptAttemptMsgID(item.DedupeKey, role, 0)},
		natsgo.ExpectedStreamHdr: []string{testnatsstream.NotificationsStream},
	}
	atRoom := calibration + limit - native.OriginHeaderRoomBytes - (&natsgo.Msg{Header: header, Data: encoded}).Size()
	if item, err = envelope(body(atRoom), "", nil); err != nil {
		t.Fatalf("build the event's envelope: %v", err)
	}
	item.Topic = subjectnamestest.RoleTopic(role)
	publisher := claimedUnderTheKeep(rig.client, func() {
		if err := rig.claimUnder(role, holder, roleresolution.SessionEntry{SelfSubscribed: true}); err != nil {
			t.Errorf("claim %s under the keep: %v", role, err)
		}
	})
	deps := rig.publisherOn(publisher)
	deps.SessionCopyForm = form
	keep := &roleForward{project: "TT", keptFor: role, resolvedAt: deps.now()}
	if err := <-keep.send(t.Context(), deps, publisher.WindowUntil(nil), item, newKeptHandovers()); err != nil {
		t.Fatalf("keep a copy that leaves exactly the room: %v", err)
	}
	placed, err := form.Place("TT", holder)
	if err != nil {
		t.Fatalf("place the handed copy: %v", err)
	}
	forwarded := newestStored(t, rig, placed.Subject)
	if handed := forwarded.envelope; handed.Payload != item.Payload || handed.KeptAt == nil {
		t.Fatalf("the holder was handed %d bytes of payload with kept_at %v, want the %d kept and the time of the keep", len(handed.Payload), handed.KeptAt, len(item.Payload))
	}
	if free := limit - forwarded.bytes; free >= native.OriginHeaderRoomBytes || free < 0 {
		t.Fatalf("UNKNOWN: the handed copy leaves %d bytes free, want it to use some of the %d that the kept one left", free, native.OriginHeaderRoomBytes)
	}
}
