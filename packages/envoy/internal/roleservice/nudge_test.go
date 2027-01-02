package roleservice_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemailbox"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

// A session finds the role by its name and its epoch. So a push names no project, also to a session that
// holds two roles of one name.
func TestThePushNamesTheRoleAndTheEpoch(t *testing.T) {
	s := plainScene(t)
	by := agent(sessionA)
	s.holds(by)
	s.world.Pass(time.Second)
	by.Context = strings.Repeat("c", 64)
	if got := s.engine.Claim(t.Context(), by, native.RoleClaimRequest{Role: "reviewer", Project: "CORE", ClientInstanceID: "p", Mode: native.RoleClaimModeSoft}); got.Result != native.RoleClaimResultHeld {
		t.Fatalf("the claim of the other project's role = %+v", got)
	}
	s.send(sender, "m-1", nil)
	s.send(sender, "m-2", func(ask *roleservice.SendRequest) {
		ask.Project = "CORE"
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Topic = "notifications.role.CORE.reviewer" })
	})
	var got []string
	for _, push := range s.world.Pushes() {
		if push.Subject != "envoy.live.session.ses_a."+by.Context {
			t.Errorf("a push is on %s", push.Subject)
		}
		got = append(got, string(push.Body))
	}
	want := []string{`{"protocol":1,"role":"reviewer","holder_epoch":1798372800000000}`, `{"protocol":1,"role":"reviewer","holder_epoch":1798372801000000}`}
	if !slices.Equal(got, want) {
		t.Errorf("pushes = %q, want %q", got, want)
	}
	if stored := s.world.Notices(); len(stored) != 0 {
		t.Errorf("%+v is stored for a holder that runs", stored)
	}
}

// Every daemon reads the two public subjects, so none of them may name the role of a private project.
func TestAWakeOfTheRoleGoesWhereItsProjectIsKnown(t *testing.T) {
	const shared, own, private = "notifications.legion.wake", "notifications.legion.acme.wake", "private.ACME.notifications.legion.wake"
	architect, reviewer := rolelease.Role{Project: "ACME", Name: "legion-acme-acme-12-architect"}, rolelease.Role{Project: "ACME", Name: "reviewer"}
	for _, row := range []struct {
		what     string
		role     rolelease.Role
		public   rolelease.Answer
		subjects []string
	}{
		{"a public project's own role", architect, rolelease.Yes, []string{shared, own}},
		{"a public project's other role", reviewer, rolelease.Yes, []string{shared}},
		{"a private project's own role", architect, rolelease.No, []string{private}},
		{"a private project's other role", reviewer, rolelease.No, []string{private}},
		{"a project that nobody can judge", architect, rolelease.Unknown, nil},
		{"a role of no project", rolelease.Role{Project: "_", Name: "reviewer"}, rolelease.Yes, []string{shared}},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			s.world.Private("ACME", row.public)
			s.world.Private("_", rolelease.Unknown)
			answer := s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
				ask.Role, ask.Project = row.role.Name, row.role.Project
				ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Topic = "notifications.role." + row.role.Key() })
			})
			var subjects []string
			for _, n := range s.world.Notices() {
				subjects = append(subjects, n.Subject)
				var got contracts.Envelope
				if err := json.Unmarshal(n.Body, &got); err != nil {
					t.Fatal(err)
				}
				if err := got.Validate(); err != nil {
					t.Error(err)
				}
				wantID := got.DedupeKey
				if n.Subject != shared {
					wantID += ":" + n.Subject
				}
				payload := `{"kind":"role_message","role":"` + row.role.Key() + `","at":1798372800000,"kept":true,"messages":["` + answer.EventID + `"]}`
				if answer.EventID == "" {
					t.Errorf("the send of m-1 answers no event id: %+v", answer)
				}
				if got.Topic != n.Subject || got.Source != "envoy" || got.Payload != payload || got.PayloadSummary != "legion wake: role_message "+row.role.Key() ||
					!strings.HasPrefix(got.DedupeKey, "legion.wake.role.") || n.ID != wantID || got.EventID != got.SourceEventID || got.IssuedAt != start.UnixMilli() {
					t.Errorf("the report on %s is %s under %s", n.Subject, n.Body, n.ID)
				}
			}
			if !slices.Equal(subjects, row.subjects) {
				t.Errorf("the reports are on %q, want %q", subjects, row.subjects)
			}
			if row.public != rolelease.Unknown {
				return
			}
			if err := s.engine.Pass(t.Context()); err == nil || len(s.world.Notices()) != 0 {
				t.Errorf("a pass while nobody can judge the project = %v with %+v, want an error and no wake", err, s.world.Notices())
			}
			s.world.Private("ACME", rolelease.No)
			if err := s.engine.Pass(t.Context()); err != nil || len(s.world.Notices()) != 1 || s.world.Notices()[0].Subject != private {
				t.Errorf("a pass once the project is private = %v with %+v, want one wake on its lane", err, s.world.Notices())
			}
		})
	}
}

func TestPublicWakeSubjectsOmitTheDeliveryOfAPrivateProject(t *testing.T) {
	s := plainScene(t)
	s.world.Private("ACME", rolelease.Yes)
	s.world.Private("CORE", rolelease.No)
	const role = "legion-acme-acme-12-architect"
	answer := s.send(dispatch, "private-with-public-role", func(ask *roleservice.SendRequest) {
		ask.Role = role
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
			item.Source = "dispatch"
			item.Topic = "notifications.role.ACME." + role
			item.Payload = eventOn("CORE-4", "comment.created", `{}`)
		})
	})
	kept := keptCopy(t, s)
	if got, err := base64.StdEncoding.DecodeString(kept.Meta["Envoy-Role-Delivery"]); err != nil || len(got) == 0 || answer.Result != rolelease.SendStored {
		t.Fatalf("the cross-project copy = %+v (%q, %v), want a retained private delivery ID", answer, got, err)
	}
	var subjects []string
	for _, notice := range s.world.Notices() {
		subjects = append(subjects, notice.Subject)
		var item listenerwire.Envelope
		var wake listenerwire.LegionWakeReport
		if err := json.Unmarshal(notice.Body, &item); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(item.Payload), &wake); err != nil || !wake.Kept || len(wake.Messages) != 0 {
			t.Errorf("wake on %s = %+v (%v), want a kept wake without the private delivery ID", notice.Subject, wake, err)
		}
	}
	if want := []string{"notifications.legion.wake", "notifications.legion.acme.wake"}; !slices.Equal(subjects, want) {
		t.Errorf("the wake subjects = %q, want %q", subjects, want)
	}
}

func TestAPassRecoversWakeIDsAfterTheMailboxCommitInTheSameHour(t *testing.T) {
	s := plainScene(t)
	first := s.send(sender, "first", nil)
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), refuses("Notices.Store")))
	second := s.send(sender, "second", nil)
	if first.Result != rolelease.SendStored || second.Result != rolelease.SendStored || first.EventID == second.EventID ||
		first.EventID == "" || second.EventID == "" {
		t.Fatalf("the sends returned %+v then %+v, want two distinct retained copies", first, second)
	}
	if _, named := wakes(t, s.world.Notices()); !slices.EqualFunc(named, [][]string{{first.EventID}}, slices.Equal) {
		t.Fatalf("after the failed wake, the stored wakes name %q, want only the first delivery %s", named, first.EventID)
	}
	s.engine = s.world.Engine()
	for range 2 {
		if err := s.engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, named := wakes(t, s.world.Notices()); !slices.EqualFunc(named, [][]string{{first.EventID}, {first.EventID, second.EventID}}, slices.Equal) {
			t.Fatalf("after a same-hour pass, the stored wakes name %q, want the first delivery and the two retained deliveries %q", named, []string{first.EventID, second.EventID})
		}
	}
}

func wakeIDs(s *scene) []string {
	var ids []string
	for _, n := range s.world.Notices() {
		ids = append(ids, n.ID)
	}
	return ids
}

func TestEveryReplicaMakesTheIdOfAWakeWithOneSecret(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Links.Lose()
	other := s.world.Engine()
	late := s.world.EngineOn(storetest.Around(s.world.Stores(), func(_ context.Context, call storetest.Call, do func() error) error {
		if call == (storetest.Call{Name: "Links.Write", Key: "wake-key"}) {
			if err := other.Pass(t.Context()); err != nil {
				t.Error(err)
			}
		}
		return do()
	}))
	if err := late.Pass(t.Context()); err != nil {
		t.Fatal(err)
	}
	if ids := wakeIDs(s); len(ids) != 2 {
		t.Fatalf("the wakes have the ids %q, want one of the lost secret and one of the new", ids)
	}
	record, err := s.world.Links.Read(t.Context(), "wake-key")
	if err != nil || len(record.Value) != 32 {
		t.Errorf("the secret is %d bytes (%v), want 32", len(record.Value), err)
	}
}

func TestASecretIsKeptForAMinute(t *testing.T) {
	s := plainScene(t)
	s.send(sender, "m-1", nil)
	s.world.Links.Lose()
	for _, step := range []struct {
		after time.Duration
		wakes int
	}{{time.Minute - 1, 1}, {1, 2}} {
		s.world.Pass(step.after)
		if err := s.engine.Pass(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := wakeIDs(s); len(got) != step.wakes {
			t.Errorf("%v later the wakes are %q, want %d", step.after, got, step.wakes)
		}
	}
}

func TestAPushNeedsNoSecret(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	s.engine = s.world.EngineOn(func() roleservice.Stores {
		stores := s.world.Stores()
		stores.Links = unreadable{stores.Links}
		return stores
	}())
	s.send(sender, "m-1", nil)
	if len(s.world.Pushes()) != 1 {
		t.Errorf("pushes = %+v, want one while the secret cannot be read", s.world.Pushes())
	}
	s.world.Gone(sessionA, "p")
	s.send(sender, "m-2", nil)
	if err := s.engine.Pass(t.Context()); err == nil || len(s.world.Notices()) != 0 {
		t.Errorf("a pass without the secret = %v, and stored %+v, want an error and no wake", err, s.world.Notices())
	}
}

// A person's message that Dispatch delivers shows in the agent under the id of its post, and its sender is
// told the event id of its envelope. A wake of the role names each kept message as the agent shows it: at
// the send, and at a pass an hour later on an engine that started since. A pass in the hour of the send
// wakes nobody again. The id of the copy, which its receipt names, is neither of the two.
func TestAWakeNamesAKeptMessageAsTheAgentShowsIt(t *testing.T) {
	const post = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	fromPerson := func(ask *roleservice.SendRequest) {
		ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) {
			item.Source, item.DedupeKey, item.EventID, item.PayloadSummary = "dispatch", "m-1", "event-of-m-1", "look"
			item.Payload = personsMessage(post, "2027-01-02T01:02:03.5+02:00")
		})
	}
	for _, row := range []struct {
		what   string
		by     rolelease.Caller
		change func(*roleservice.SendRequest)
		shown  func(answer roleservice.SendAnswer) string
	}{
		{"an agent's message, by the event id that its sender is told", sender, nil, func(answer roleservice.SendAnswer) string { return answer.EventID }},
		{"a person's message, by its post and the time of its edit in UTC", dispatch, fromPerson, func(roleservice.SendAnswer) string { return post + "@2027-01-01T23:02:03.5Z" }},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := plainScene(t)
			answer := s.send(row.by, "m-1", row.change)
			shown, kept := row.shown(answer), keptCopy(t, s)
			if answer.Result != rolelease.SendStored || answer.EventID == "" || eventOf(t, string(kept.Body)) != answer.EventID {
				t.Fatalf("the send = %+v, and its copy keeps the event id %q; want it stored under the event id that its sender is told", answer, eventOf(t, string(kept.Body)))
			}
			if shown == string(kept.ID) || answer.EventID == string(kept.ID) {
				t.Errorf("the copy %s is named as its delivery %s or as its event %s", kept.ID, shown, answer.EventID)
			}
			if got, err := base64.StdEncoding.DecodeString(kept.Meta["Envoy-Role-Delivery"]); err != nil || string(got) != shown {
				t.Errorf("the copy keeps the delivery id %q (%v), want %q", got, err, shown)
			}
			if _, named := wakes(t, s.world.Notices()); !slices.EqualFunc(named, [][]string{{shown}}, slices.Equal) {
				t.Errorf("the wake of the send names %q, want %q", named, shown)
			}
			if err := s.engine.Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, named := wakes(t, s.world.Notices()); len(named) != 1 {
				t.Errorf("a pass in the hour of the send wakes again: the wakes name %q", named)
			}
			s.world.Pass(time.Hour)
			if err := s.world.Engine().Pass(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, named := wakes(t, s.world.Notices()); !slices.EqualFunc(named, [][]string{{shown}, {shown}}, slices.Equal) {
				t.Errorf("the wakes of the send and of the pass an hour later name %q, want %q in each", named, shown)
			}
			holder := agent(sessionA)
			s.holds(holder)
			s.read(holder)
			if len(s.copies) != 1 || s.copies[0].Copy != string(kept.ID) || eventOf(t, s.copies[0].Body) != answer.EventID || shownAs(t, s.copies[0].Body) != shown {
				t.Errorf("the holder reads %+v, want the copy %s with the event id %s, shown as %s", s.copies, kept.ID, answer.EventID, shown)
			}
		})
	}
}

func personsMessage(post, edited string) string {
	return `{"event":{"id":1,"type":"message.created","issue_key":"ACME-4","project":"ACME","actor":{"kind":"user","id":"alice"},"payload":` +
		`{"id":"` + post + `","issue_key":"ACME-4","author":{"kind":"user","id":"alice"},"body":"look","target":"role:ACME.reviewer","in_reply_to":null,` +
		`"created_at":"2027-01-02T00:00:00Z","edited_at":"` + edited + `","deliveries":[]}},"delivery":{"attempt":1,"mode":"btw"}}`
}

func keptCopy(t *testing.T, s *scene) rolemailbox.Copy {
	t.Helper()
	subjects, err := s.world.Mail.Subjects(t.Context(), "")
	if err != nil || len(subjects) != 1 {
		t.Fatalf("the mailboxes hold %q (%v), want one copy", subjects, err)
	}
	kept, err := s.world.Mail.Read(t.Context(), subjects[0])
	if err != nil {
		t.Fatal(err)
	}
	return kept
}

func shownAs(t *testing.T, body string) string {
	t.Helper()
	var item listenerwire.Envelope
	if err := json.Unmarshal([]byte(body), &item); err != nil {
		t.Fatalf("the body of a copy: %v", err)
	}
	return listenerwire.DeliveryID(item, "")
}

func wakes(t *testing.T, notices []storetest.Notice) (ids []string, named [][]string) {
	t.Helper()
	for _, n := range notices {
		if !strings.HasPrefix(n.ID, roleWake) {
			continue
		}
		var item contracts.Envelope
		var report listenerwire.LegionWakeReport
		if err := json.Unmarshal(n.Body, &item); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal([]byte(item.Payload), &report); err != nil {
			t.Fatal(err)
		}
		ids, named = append(ids, n.ID), append(named, report.Messages)
	}
	return ids, named
}
