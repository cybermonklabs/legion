package roleservice_test

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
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

// notices are the stored messages that are no wake.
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
	unnamed := sender
	unnamed.Principal = ""
	forSession := func(ask *roleservice.SendRequest) { ask.SourceSession = sender.Session }
	at := start.UnixMilli()
	for _, row := range []struct {
		by      rolelease.Caller
		change  func(*roleservice.SendRequest)
		subject string
		body    func(t *testing.T, raw []byte, event, id string, expired bool)
	}{
		{sender, nil, "notifications.envoy.notice.ACME.ses_sender", letter},
		{unnamed, nil, "notifications.envoy.notice.ACME.ses_sender", letter},
		{operator, forSession, "notifications.envoy.notice.ACME.ses_sender", letter},
		{dispatch, nil, "notifications.envoy.kept.expired.ACME.reviewer", func(t *testing.T, raw []byte, event, _ string, expired bool) {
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
		{daemon, nil, "notifications.envoy.kept.daemon.ACME.ACME.reviewer", func(t *testing.T, raw []byte, event, _ string, expired bool) {
			want := listenerwire.RoleLaneException{
				OriginalTopic: "notifications.role.ACME.reviewer", EventID: event, Reason: "recipient_refused", PayloadSummary: "the text of m-1",
				Payload: "{\"kind\": \"<x>\"}", DedupeKey: "publish.m-1", Source: "legion-daemon", SourceSession: "legion-daemon:ACME",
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
			t.Run(string(row.by.Kind)+map[bool]string{true: ", expired", false: ", refused"}[expired], func(t *testing.T) {
				s := plainScene(t)
				a := agent(sessionA)
				s.holds(a)
				change := row.change
				if row.by.Kind == rolelease.CallerDaemon {
					change = func(ask *roleservice.SendRequest) {
						ask.SourceSession = "legion-daemon:ACME"
						ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
							item.Source, item.SourceSession, item.DedupeKey = "legion-daemon", "legion-daemon:ACME", "publish.m-1"
							item.PayloadSummary, item.Payload = "the text of m-1", "{\"kind\": \"<x>\"}"
						})
					}
				}
				sent := s.send(row.by, "publish.m-1", change)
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
	if got.Topic != "notifications.agent.ses_sender" || got.SourceEventID != event || got.DedupeKey != id || got.PayloadSummary != summary || got.IssuedAt != dropped.UnixMilli() {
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

// The outcomes are lost between the send and its end, and the copy alone shows that it was stored.
func TestAnEndIsNotedWithoutAnOutcome(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Outcomes.Lose()
	s.world.Pass(72 * time.Hour)
	if err := s.engine.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := s.send(sender, "m-1", nil); got.Result != rolelease.SendEnded || waiting(t, s) != 0 {
		t.Errorf("the repeat after the end = %+v with %d copies, want ended and none", got, waiting(t, s))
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

// Two replicas end two copies of one role at once. Neither loses the other's gap or the claim between.
func TestAGapLosesNoOtherWriteOfTheLease(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Pass(72 * time.Hour)
	stores := s.world.Stores()
	claimed := false
	stores.Leases = claimBefore{stores.Leases, func() {
		if !claimed {
			claimed = true
			s.holds(agent(sessionA))
		}
	}}
	if err := s.world.EngineOn(stores).Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if page := s.page(agent(sessionA), 0); page.Result != native.RoleCatchupResultPage || page.GapAt == 0 {
		t.Errorf("the holder reads %+v, want its page with the gap", page)
	}
}

// claimBefore runs before each write of a lease.
type claimBefore struct {
	roleservice.Bucket
	run func()
}

func (b claimBefore) Write(ctx context.Context, key string, value []byte, read uint64) (bool, error) {
	b.run()
	return b.Bucket.Write(ctx, key, value, read)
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
		"1": {Meta: map[string]string{"Envoy-Role-Copy": `{"v":2}`}, Body: good.Body}, "2": {Body: good.Body}, "3": {Meta: good.Meta, Body: []byte("no JSON")},
	} {
		if _, err := s.world.Mail.Put(t.Context(), box+strings.Repeat(id, 64), bad.Meta, bad.Body); err != nil {
			t.Fatal(err)
		}
	}
	s.world.Pass(72 * time.Hour)
	if err := s.engine.Pass(t.Context()); err != nil || waiting(t, s) != 3 || len(notices(s)) != 1 {
		t.Errorf("Pass = %v with %d copies left and %d notices, want a whole pass, three and one", err, waiting(t, s), len(notices(s)))
	}
}
