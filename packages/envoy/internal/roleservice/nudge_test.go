package roleservice_test

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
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

// What the pages hide from a holder, no push and no wake tells it of, or they would call it every minute for nothing.
func TestAHolderIsToldOnlyOfWhatItReads(t *testing.T) {
	both, own := []string{"ACME", "SECRET"}, []string{"ACME"}
	nobody := [][]string{}
	for _, row := range []struct {
		what, kind, payload string
		readers             [][]string
	}{
		{"an undelivered event of a private project", "role.undelivered", `{"event_projects":["SECRET"]}`, [][]string{both}},
		{"an undelivered event of a public project", "role.undelivered", `{"event_projects":["OPEN"]}`, [][]string{both, own}},
		{"an undelivered event of the notice's own project", "role.undelivered", `{"event_projects":["ACME"]}`, [][]string{both, own}},
		{"an undelivered event of a project that it does not tell", "role.undelivered", `{"event_projects":["ACME",""]}`, nobody},
		{"an undelivered event of what is no project", "role.undelivered", `{"event_projects":["no project"]}`, nobody},
		{"an undelivered event without its projects", "role.undelivered", `{"event_id":7}`, nobody},
		{"a delivery to a role of a private project", "comment.delivery", `{"target":"role:SECRET.reviewer","state":"stored"}`, [][]string{both}},
		{"a delivery to a role of a private project that reached the holder", "comment.delivery", `{"target":"role:SECRET.reviewer","session_id":"` + sessionA + `"}`, [][]string{both}},
		{"a delivery to a role of a public project", "comment.delivery", `{"target":"role:OPEN.reviewer","state":"stored"}`, [][]string{both, own}},
		{"a delivery to a role of the notice's own project", "comment.delivery", `{"target":"role:ACME.reviewer","state":"stored"}`, [][]string{both, own}},
		{"a delivery that cannot be read", "comment.delivery", `7`, nobody},
		{"a comment whose deliveries cannot be read", "comment.created", `{"deliveries":7}`, nobody},
		{"a comment", "comment.created", `{}`, [][]string{both, own}},
	} {
		for _, sees := range [][]string{both, own} {
			t.Run(row.what+", to a holder with "+strings.Join(sees, " and "), func(t *testing.T) {
				pushes, wakes, copies := 0, 0, 0
				if slices.ContainsFunc(row.readers, func(reader []string) bool { return slices.Equal(reader, sees) }) {
					pushes, wakes, copies = 2, 1, 1
				}
				s, by := plainScene(t), agent(sessionA)
				by.Projects = sees
				s.holds(by)
				s.world.Private("SECRET", rolelease.No)
				s.send(dispatch, "m-1", eventIn(t, "m-1", "ACME-1", row.kind, row.payload))
				if err := s.engine.Pass(t.Context()); err != nil {
					t.Errorf("Pass = %v", err)
				}
				if got := len(s.world.Pushes()); got != pushes {
					t.Errorf("the holder that runs is told %d times, want %d", got, pushes)
				}
				if s.read(by); len(s.copies) != copies {
					t.Errorf("the holder reads %d copies, want %d", len(s.copies), copies)
				}
				s.world.Pass(5 * time.Minute)
				s.world.Gone(by.Session, "p")
				if err := s.engine.Pass(t.Context()); err != nil {
					t.Errorf("Pass = %v", err)
				}
				if got := len(s.world.Notices()); got != wakes {
					t.Errorf("%d wakes of the role are stored, want %d", got, wakes)
				}
			})
		}
	}
}

// The page cuts each event for its reader, and hides one that it cannot cut. One message is left out here: a check.state_changed
// whose roles cannot be read, beside a result that its reader may not see. Only such a reader cannot read it, and the push goes out.
func TestEachEventIsPushedToWhomeverReadsIt(t *testing.T) {
	payloads := []string{`{}`, `null`, `"x"`, `[]`, `7`}
	for _, member := range []string{
		"approval_followers", "ask_sessions", "author", "body", "deliveries", "holders", "mentions", "previous_holders", "references_changed",
		"references_changed_truncated_projects", "requested_by", "result_sources", "results", "roles", "session_id", "suppressed_authors", "target",
	} {
		for _, value := range []string{`7`, `"x"`, `["x"]`, `[{"target":"role:SECRET.reviewer","session_id":7}]`, `{"kind":7,"id":7}`} {
			payloads = append(payloads, `{"`+member+`":`+value+`}`)
		}
	}
	for _, kind := range contracts.DispatchEventTypes {
		t.Run(kind, func(t *testing.T) {
			s, by := plainScene(t), agent(sessionA)
			s.holds(by)
			s.world.Private("SECRET", rolelease.No)
			pushed := map[string]bool{}
			for i, payload := range payloads {
				id, before := fmt.Sprintf("m-%d", i), len(s.world.Pushes())
				s.send(dispatch, id, eventIn(t, id, "ACME-1", kind, payload))
				pushed["event-of-"+id] = len(s.world.Pushes()) > before
			}
			s.read(by)
			read := map[string]bool{}
			for _, c := range s.copies {
				read[eventOf(t, c.Body)] = true
			}
			for i, payload := range payloads {
				if event := fmt.Sprintf("event-of-m-%d", i); pushed[event] != read[event] {
					t.Errorf("with the payload %s: pushed %t, read %t", payload, pushed[event], read[event])
				}
			}
		})
	}
}

func TestAPassTellsEachHolderOfARestore(t *testing.T) {
	s := newPassScene(t)
	s.claims("reviewer", sessionA, native.RoleClaimModeSoft)
	s.world.Pass(10 * time.Minute)
	s.world.Seen(sessionA, "p")
	s.pass()
	if early := s.world.Pushes(); len(early) != 0 {
		t.Fatalf("a holder without mail and without a gap is told %+v", early)
	}
	other := roleservice.Group{Side: roleservice.SideService}
	mine := roleservice.Group{Side: roleservice.SideService, RestoredAt: s.world.Now()}
	for _, row := range []struct {
		what   string
		groups roleservice.Groups
		after  time.Duration
		pushes int
	}{
		{"the other group was restored", roleservice.Groups{Small: mine, Rest: other, InSmall: map[string]bool{"ACME.architect": true}}, 0, 0},
		{"the minute of the restore", roleservice.Groups{Small: other, Rest: mine}, time.Minute, 1},
		{"four minutes and 59 seconds after it", roleservice.Groups{Small: other, Rest: mine}, 4*time.Minute - time.Second, 2},
		{"five minutes after it", roleservice.Groups{Small: other, Rest: mine}, time.Second, 2},
	} {
		s.world.Pass(row.after)
		s.world.Seen(sessionA, "p")
		s.world.Serve(row.groups)
		s.engine = s.on(s.world.Stores())
		s.pass()
		if got := len(s.world.Pushes()); got != row.pushes {
			t.Errorf("%s: %d pushes so far, want %d", row.what, got, row.pushes)
		}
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
			s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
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
				payload := `{"kind":"role_message","role":"` + row.role.Key() + `","at":1798372800000,"kept":true}`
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
	s.world.Pass(2 * time.Minute)
	s.send(sender, "m-2", nil)
	if err := s.engine.Pass(t.Context()); err == nil || len(s.world.Notices()) != 0 {
		t.Errorf("a pass without the secret = %v, and stored %+v, want an error and no wake", err, s.world.Notices())
	}
}
