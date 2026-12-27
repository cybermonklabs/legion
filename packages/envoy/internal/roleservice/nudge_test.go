package roleservice_test

import (
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func TestThePushNamesTheRoleAndTheEpoch(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	s.send(sender, "m-1", nil)
	want := `{"protocol":1,"role":"ACME.reviewer","holder_epoch":1798372800000000}`
	pushes := s.world.Pushes()
	if len(pushes) != 1 || pushes[0].Subject != "envoy.live.session.ses_a."+strings.Repeat("c", 64) || string(pushes[0].Body) != want {
		t.Errorf("pushes = %+v, want one with %s", pushes, want)
	}
	if stored := s.world.Notices(); len(stored) != 0 {
		t.Errorf("%+v is stored for a holder that runs", stored)
	}
}

func TestAWakeOfTheOwnerNamesTheSessionAndTheTimeAlone(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionS))
	s.suspend(agent(sessionS))
	s.world.Pass(time.Minute)
	s.send(sender, "m-1", nil)
	since := s.world.Now()
	stored := s.world.Notices()
	if len(stored) != 1 || stored[0].Subject != ownerLane || !strings.HasPrefix(stored[0].ID, "envoy-roles:wake:") {
		t.Fatalf("stored = %+v, want one wake on %s", stored, ownerLane)
	}
	got, err := native.DecodeLaneMessage(stored[0].Body)
	if err != nil || got.MarkedMail == nil || got.MarkedMail.Session != sessionS || !got.MarkedMail.OldestWaitingAt.Equal(since) {
		t.Errorf("the owner is told %s (%v)", stored[0].Body, err)
	}
}

func TestAWakeOfTheRoleIsTheReportOfToday(t *testing.T) {
	for _, row := range []struct {
		role, project, key string
		subjects           []string
	}{
		{"legion-acme-acme-12-architect", "ACME", "legion-acme-acme-12-architect", []string{"notifications.legion.wake", "notifications.legion.acme.wake"}},
		{"reviewer", "ACME", "ACME.reviewer", []string{"notifications.legion.wake"}},
	} {
		t.Run(row.key, func(t *testing.T) {
			s := plainScene(t)
			s.send(sender, "m-1", func(ask *roleservice.SendRequest) {
				ask.Role, ask.Project = row.role, row.project
				ask.Envelope = envelopeOf(t, func(item *contracts.Envelope) { item.Topic = "notifications.role." + row.key })
			})
			stored := s.world.Notices()
			var subjects []string
			for _, n := range stored {
				subjects = append(subjects, n.Subject)
				var got contracts.Envelope
				if err := json.Unmarshal(n.Body, &got); err != nil {
					t.Fatal(err)
				}
				if err := got.Validate(); err != nil {
					t.Error(err)
				}
				wantID := got.DedupeKey
				if n.Subject != "notifications.legion.wake" {
					wantID += ":" + n.Subject
				}
				payload := `{"kind":"role_message","role":"` + row.key + `","at":1798372800000,"kept":true}`
				if got.Topic != n.Subject || got.Source != "envoy" || got.Payload != payload || got.PayloadSummary != "legion wake: role_message "+row.key ||
					!strings.HasPrefix(got.DedupeKey, "legion.wake.role.") || n.ID != wantID || got.EventID != got.SourceEventID || got.IssuedAt != start.UnixMilli() {
					t.Errorf("the report on %s is %s under %s", n.Subject, n.Body, n.ID)
				}
			}
			if !slices.Equal(subjects, row.subjects) {
				t.Errorf("the reports are on %q, want %q", subjects, row.subjects)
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
	first := wakeIDs(s)
	var replicas sync.WaitGroup
	for range 8 {
		engine := s.world.Engine()
		replicas.Go(func() {
			if err := engine.Pass(t.Context()); err != nil {
				t.Error(err)
			}
		})
	}
	replicas.Wait()
	ids := wakeIDs(s)
	if len(first) != 1 || len(ids) != 2 {
		t.Fatalf("the wakes have the ids %q after a new secret, want two", ids)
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
