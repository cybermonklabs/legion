package roleservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func notices(s *scene) []storetest.Notice {
	var all []storetest.Notice
	for _, n := range s.world.Notices() {
		if !strings.Contains(n.ID, "wake") {
			all = append(all, n)
		}
	}
	return all
}

func TestWhatASenderIsToldOfTheEnd(t *testing.T) {
	operator := rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "person-2", SeesAll: true}
	forSession := func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
			item.SourceSession, item.DedupeKey, item.PayloadSummary = sender.Session, "publish.m-1", "the text of publish.m-1"
		})
	}
	at := start.UnixMilli()
	for _, row := range []struct {
		public  rolelease.Answer
		by      rolelease.Caller
		change  func(*roleservice.SendRequest)
		subject string
		body    func(t *testing.T, raw []byte, event, id string, expired bool)
	}{
		{rolelease.Yes, sender, nil, "notifications.envoy.notice._.ses_sender", letter},
		{rolelease.No, sender, nil, "notifications.envoy.notice.ACME.ses_sender", letter},
		{rolelease.Unknown, sender, nil, "notifications.envoy.notice.ACME.ses_sender", letter},
		{rolelease.Yes, operator, forSession, "notifications.envoy.notice._.ses_sender", letter},
		{rolelease.Yes, dispatch, nil, "notifications.envoy.kept.expired.ACME.reviewer", func(t *testing.T, raw []byte, event, _ string, expired bool) {
			type notice struct {
				bus.KeptCopyExpiry
				FinalReason string `json:"final_reason"`
			}
			want := notice{bus.KeptCopyExpiry{EventID: event, SourceEventID: "source-1", Role: "ACME.reviewer", Attempt: 1, DedupeKey: "publish.m-1", Sequence: 1, KeptAt: at, DroppedAt: at}, "recipient_refused"}
			if expired {
				want.DroppedAt, want.FinalReason = at+72*time.Hour.Milliseconds(), "expired"
			}
			var got notice
			strict := json.NewDecoder(bytes.NewReader(raw))
			strict.DisallowUnknownFields()
			if err := strict.Decode(&got); err != nil || got != want {
				t.Errorf("Dispatch is told %s (%v), want %+v", raw, err, want)
			}
		}},
		{rolelease.Yes, daemon, nil, "notifications.envoy.kept.daemon.ACME.ACME.reviewer", func(t *testing.T, raw []byte, event, _ string, expired bool) {
			want := listenerwire.RoleLaneException{
				OriginalTopic: "notifications.role.ACME.reviewer", EventID: event, Reason: "recipient_refused", PayloadSummary: "the text of m-1",
				Payload: "{\"kind\": \"<x>\"}", DedupeKey: "publish.m-1", Source: "agent", SourceSession: "legion-daemon:ACME",
			}
			if expired {
				want.Reason = "expired"
			}
			var got listenerwire.RoleLaneException
			if err := json.Unmarshal(raw, &got); err != nil || got != want {
				t.Errorf("the daemon is told %s (%v), want %+v", raw, err, want)
			}
		}},
	} {
		for _, expired := range []bool{true, false} {
			project := map[rolelease.Answer]string{rolelease.Yes: "public", rolelease.No: "private", rolelease.Unknown: "unjudged"}[row.public]
			t.Run(fmt.Sprintf("%s, %s project, expired %t", row.by.Kind, project, expired), func(t *testing.T) {
				s := plainScene(t)
				s.world.Private("ACME", row.public)
				a := agent(sessionA)
				s.holds(a)
				change := row.change
				if row.by.Kind == rolelease.CallerDaemon {
					change = func(ask *roleservice.SendRequest) {
						ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
							item.SourceSession, item.DedupeKey = "legion-daemon:ACME", "publish.m-1"
							item.PayloadSummary, item.Payload = "the text of m-1", "{\"kind\": \"<x>\"}"
						})
					}
				}
				sent := s.send(row.by, "publish.m-1", change)
				s.world.Private("ACME", rolelease.Yes)
				if expired {
					s.world.Pass(72*time.Hour - time.Second)
					if err := s.engine.Pass(t.Context()); err != nil || len(notices(s)) != 0 {
						t.Fatalf("a second before 72 hours: %+v (%v), want no notice", notices(s), err)
					}
					s.world.Pass(time.Second)
					if err := s.engine.Pass(t.Context()); err != nil {
						t.Fatal(err)
					}
				} else if s.read(a); s.refuse(a).Result != native.RoleEndResultDone {
					t.Fatal("the refusal is not done")
				}
				told := notices(s)
				if len(told) != 1 || told[0].Subject != row.subject || !strings.HasPrefix(told[0].ID, "notice.role.") {
					t.Fatalf("notices = %+v, want one on %s", told, row.subject)
				}
				row.body(t, told[0].Body, sent.EventID, told[0].ID, expired)
				if again := s.send(row.by, "publish.m-1", change); again.Result != rolelease.SendEnded || again.Reason != map[bool]string{true: "expired", false: "recipient_refused"}[expired] {
					t.Errorf("the sender's repeat = %+v, want ended", again)
				}
				gap := s.page(a, 0).GapAt
				if want := uint64(s.world.Now().UnixMilli()); expired && gap != want || !expired && gap != 0 {
					t.Errorf("the holder reads the gap %d", gap)
				}
			})
		}
	}
}

func letter(t *testing.T, raw []byte, event, id string, expired bool) {
	var got contracts.Envelope
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if err := got.Validate(); err != nil {
		t.Error(err)
	}
	summary, dropped := "Envoy dropped your message to role ACME.reviewer: the session that held the role refused it.", start
	if expired {
		summary, dropped = "Envoy dropped your message to role ACME.reviewer: no read was recorded in 72 hours.", start.Add(72*time.Hour)
	}
	if got.Topic != "notifications.agent._.ses_sender" || got.SourceEventID != event || got.DedupeKey != id || got.PayloadSummary != summary || got.IssuedAt != dropped.UnixMilli() {
		t.Errorf("the letter is %+v", got)
	}
	for _, part := range []string{"The first line of the message is: the text of publish.m-1", "Envoy kept the message at 2026-12-27T12:00:00Z", "The key of the message is m-1."} {
		if !strings.Contains(got.Payload, part) {
			t.Errorf("the letter does not say %q: %s", part, got.Payload)
		}
	}
	if strings.Contains(got.Payload, sessionA) {
		t.Errorf("the letter names the holder: %s", got.Payload)
	}
}

func TestASendRestsOnOneAnswerAboutTheProject(t *testing.T) {
	outside := agent("ses_outside")
	outside.Projects = []string{"CORE"}
	asks := storetest.Call{Name: "Projects.Public", Key: "ACME"}
	for unanswered, want := range map[int]string{1: rolelease.SendUnavailable, 2: rolelease.SendDelivered} {
		s, a := plainScene(t), agent(sessionA)
		s.world.Private("ACME", rolelease.Yes)
		s.holds(a)
		loss := &oneLoss{call: asks, nth: unanswered, made: map[storetest.Call]int{}}
		s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), loss.hook))
		if got := s.send(outside, "publish.m-1", nil); got.Result != want {
			t.Errorf("question %d of a send gets no answer, and the send hears %+v, want %s", unanswered, got, want)
		}
		s.engine = s.world.Engine()
		if s.read(a); want == rolelease.SendUnavailable {
			if len(s.copies) != 0 {
				t.Errorf("a refused send stored %+v", s.copies)
			}
			continue
		}
		s.refuse(a)
		if told := notices(s); len(told) != 1 || told[0].Subject != "notifications.envoy.notice._.ses_outside" {
			t.Errorf("a sender from outside is told %+v, want one notice where it hears it", told)
		}
	}
}

func TestAnOperatorThatNamedNoSessionIsNotTold(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	s.send(rolelease.Caller{Kind: rolelease.CallerOperator, Principal: "person-2", SeesAll: true}, "m-1", nil)
	s.world.Pass(72 * time.Hour)
	if err := s.engine.Pass(t.Context()); err != nil || len(notices(s)) != 0 || waiting(t, s) != 0 {
		t.Errorf("after the end: %+v and %d copies (%v), want neither", notices(s), waiting(t, s), err)
	}
}

// The holder claims between a replica's read of the lease and its write of the gap.
func TestAGapLosesNoOtherWriteOfTheLease(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Pass(72 * time.Hour)
	claim := sync.OnceFunc(func() { s.holds(agent(sessionA)) })
	replica := s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call.Name == "Leases.Write" {
			claim()
		}
		return do()
	}))
	if err := replica.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if page := s.page(agent(sessionA), 0); page.Result != native.RoleCatchupResultPage || page.GapAt == 0 {
		t.Errorf("the holder reads %+v, want its page with the gap", page)
	}
}

func TestAnOldMessageEndsWhereTheListenerServes(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Pass(72 * time.Hour)
	began := s.world.Now()
	for _, row := range []struct {
		what         string
		group        roleservice.Group
		copies, told int
	}{
		{"nobody serves", roleservice.Group{}, 1, 0},
		{"the group moves", roleservice.Group{Side: roleservice.SideMoving, StartedAt: began}, 1, 0},
		{"the service serves, and the move is not finished", roleservice.Group{Side: roleservice.SideService, StartedAt: began}, 1, 0},
		{"a listener serves, and the move is not finished", roleservice.Group{Side: roleservice.SideListener, StartedAt: began}, 1, 0},
		{"a listener serves", roleservice.Group{Side: roleservice.SideListener}, 0, 1},
		{"the next pass", roleservice.Group{Side: roleservice.SideListener}, 0, 1},
	} {
		s.world.Serve(roleservice.Groups{Small: row.group, Rest: row.group})
		if err := s.world.Engine().Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if copies, told := waiting(t, s), len(notices(s)); copies != row.copies || told != row.told {
			t.Errorf("%s: %d copies are left and the sender heard %d times, want %d and %d", row.what, copies, told, row.copies, row.told)
		}
	}
	if record(t, &s.world.Leases, "ACME.reviewer").Found {
		t.Error("the end wrote a lease of a listener's role")
	}
	back := roleservice.Group{Side: roleservice.SideService}
	s.world.Serve(roleservice.Groups{Small: back, Rest: back})
	s.engine = s.world.Engine()
	if again := s.send(sender, "m-1", nil); again.Result != rolelease.SendEnded || again.Reason != "expired" || waiting(t, s) != 0 {
		t.Errorf("the sender's repeat, once the service serves again, = %+v with %d copies, want ended and none", again, waiting(t, s))
	}
}

func TestNoMessageEndsForItsAgeByARecordFromBeforeAMove(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Pass(72 * time.Hour)
	s.send(sender, "m-2", nil)
	stopped := roleservice.Group{Side: roleservice.SideMoving, From: roleservice.SideService, StartedAt: s.world.Now()}
	s.world.Serve(roleservice.Groups{Small: stopped, Rest: stopped})
	if err := s.engine.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if copies, told := waiting(t, s), len(notices(s)); copies != 2 || told != 0 {
		t.Errorf("a move began just before the pass: %d copies are left and the sender heard %d times, want 2 and 0", copies, told)
	}
}

func TestTheSenderIsToldWhicheverReleaseStoredTheText(t *testing.T) {
	complete := func(more string) string {
		return `{"event_id":"e-1","source":"agent","source_event_id":"source-1","topic":"notifications.role.ACME.reviewer","dedupe_key":"m-1",` +
			`"payload_summary":"hello","trace_id":"trace-1",` + more + `}`
	}
	for _, row := range []struct {
		what, text string
		supported  bool
	}{
		{"a text without the fields that this release requires", `{"event_id":"e-1","payload":"hello"}`, false},
		{"a time in a form that a plain decoder refuses", complete(`"issued_at":1e3`), true},
		{"a second member whose name differs in case", complete(`"issued_at":1000,"Event_id":"other"`), true},
	} {
		t.Run(row.what, func(t *testing.T) {
			if supported := native.StatedEnvelope([]byte(row.text)) != nil; supported != row.supported {
				t.Fatalf("this release takes %s: %t, want %t", row.text, supported, row.supported)
			}
			s := plainScene(t)
			s.send(sender, "m-1", nil)
			subject := s.world.Mail.Stored()[0]
			c, err := s.world.Mail.Read(t.Context(), subject)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.world.Mail.End(t.Context(), subject, c.Sequence); err != nil {
				t.Fatal(err)
			}
			if err := s.world.Mail.Put(t.Context(), subject, c.Meta, []byte(row.text), rolemailbox.Cutoff{}); err != nil {
				t.Fatal(err)
			}
			s.world.Pass(72 * time.Hour)
			if err := s.engine.Pass(t.Context()); err != nil || waiting(t, s) != 0 || len(notices(s)) != 1 {
				t.Fatalf("Pass = %v with %d copies left and %d notices, want none and one", err, waiting(t, s), len(notices(s)))
			}
			var told contracts.Envelope
			if err := json.Unmarshal(notices(s)[0].Body, &told); err != nil || told.SourceEventID != "e-1" {
				t.Errorf("the letter is about the message %q (%v), want e-1", told.SourceEventID, err)
			}
		})
	}
}

// Nobody can say who sent it, so it stays, and an alarm is raised by its count. A pass that failed for it
// would fail each minute, and hide every other failure.
func TestACopyThatCannotBeDecodedFailsNoPass(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.holds(agent(sessionA))
	s.read(agent(sessionA))
	const box = "notifications.envoy.mailbox.role.ACME.reviewer."
	good, err := s.world.Mail.Read(t.Context(), box+s.copies[0].Copy)
	if err != nil {
		t.Fatal(err)
	}
	for id, bad := range map[string]rolemailbox.Copy{
		"1": {Meta: map[string]string{"Envoy-Role-Record": `{"v":2}`}, Body: good.Body}, "2": {Body: good.Body}, "3": {Meta: good.Meta, Body: []byte("no JSON")},
	} {
		if err := s.world.Mail.Put(t.Context(), box+strings.Repeat(id, 64), bad.Meta, bad.Body, rolemailbox.Cutoff{}); err != nil {
			t.Fatal(err)
		}
	}
	s.world.Pass(72 * time.Hour)
	if err := s.engine.Pass(t.Context()); err != nil || waiting(t, s) != 2 || len(notices(s)) != 1 {
		t.Errorf("Pass = %v with %d copies left and %d notices, want a whole pass, two and one", err, waiting(t, s), len(notices(s)))
	}
	if _, err := s.world.Mail.Read(t.Context(), box+strings.Repeat("2", 64)); !errors.Is(err, rolemailbox.ErrGone) {
		t.Errorf("a message without a record of the service is still there: %v", err)
	}
}
