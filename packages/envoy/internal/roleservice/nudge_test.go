package roleservice_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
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

// Every daemon reads the two public subjects, so none of them may name the role of a private project.
func TestAWakeOfTheRoleGoesWhereItsProjectIsKnown(t *testing.T) {
	const shared, own, private = "notifications.legion.wake", "notifications.legion.acme.wake", "private.ACME.notifications.legion.acme.wake"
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
	s.send(sender, "m-2", nil)
	if err := s.engine.Pass(t.Context()); err == nil || len(s.world.Notices()) != 0 {
		t.Errorf("a pass without the secret = %v, and stored %+v, want an error and no wake", err, s.world.Notices())
	}
}

// The answer to the mark of a holder tells a pass only what to count. Without it the holder still hears of its mail.
func TestAnAnswerThatNobodyCanReadStopsNoNudge(t *testing.T) {
	type nudges struct{ wakes, pushes int }
	const hours = 3
	passes := func(t *testing.T, runs bool, breaks func(s *passScene)) (*passScene, nudges, bool) {
		t.Helper()
		s := newPassScene(t)
		s.registry = metrics.New()
		s.signals = roleservice.NewSignals(s.registry, "owner-1")
		s.engine = s.on(s.world.Stores())
		s.quiet()
		s.world.Mark(markOfA, rolelease.Mark{Stands: rolelease.No, ID: randomID("mark-9"), EndedAt: s.world.Now()})
		s.world.Pass(2 * time.Hour)
		beats := func() {
			if runs {
				s.world.Seen("ses_a", "p")
			}
		}
		beats()
		s.stores("reviewer", "m1")
		before := nudges{s.stored(roleWake, "reviewer"), len(s.world.Pushes())}
		breaks(s)
		whole := true
		for range hours {
			s.world.Pass(time.Hour)
			beats()
			whole = s.engine.Pass(t.Context()) == nil && whole
		}
		return s, nudges{s.stored(roleWake, "reviewer") - before.wakes, len(s.world.Pushes()) - before.pushes}, whole
	}
	for agent, runs := range map[string]bool{"a silent agent": false, "an agent that runs": true} {
		_, want, whole := passes(t, runs, func(*passScene) {})
		if !whole || want.wakes+want.pushes < hours {
			t.Fatalf("%s hears %+v in %d passes, all whole: %v", agent, want, hours, whole)
		}
		for what, breaks := range map[string]func(s *passScene){
			"of a later release": func(s *passScene) { put(s.T, &s.world.Links, answerOfA, `{"id":"`+standing.ID+`","state":"later"}`) },
			"that the store withholds": func(s *passScene) {
				s.engine = s.on(storetest.Around(s.world.Stores(), refuses("Links.Read "+answerOfA)))
			},
		} {
			t.Run(agent+" with an answer "+what, func(t *testing.T) {
				s, got, whole := passes(t, runs, breaks)
				if got != want || whole {
					t.Errorf("it hears %+v, want %+v; every pass is whole: %v", got, want, whole)
				}
				s.wants(suspendedSeries, hours*3600)
			})
		}
	}
}
