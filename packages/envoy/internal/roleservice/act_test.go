package roleservice_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/storetest"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func workScene(t *testing.T) *scene {
	s := plainScene(t)
	s.send(sender, "m-old", nil)
	s.world.Pass(72 * time.Hour)
	s.holds(agent(sessionA))
	s.send(sender, "m-1", nil)
	s.read(agent(sessionA))
	return s
}

func (s *scene) everyAct() (string, error) {
	s.engine = s.world.Engine()
	by, charged, pushed := agent(sessionA), s.world.Taken(sender.Session), len(s.world.Pushes())
	said := func(result string, err error) string {
		if errors.Is(err, roleservice.ErrListenerServes) {
			return "listener"
		}
		return result
	}
	claim := s.claim(by, native.RoleClaimModeSoft, "").Result
	holder, holderErr := s.engine.ReadHolder(s.Context(), by, native.RoleLeaseReadRequest{Role: "reviewer", Project: "ACME"})
	sent, sendErr := s.engine.Send(s.Context(), sender, roleservice.SendRequest{
		Role: "reviewer", Project: "ACME", ID: "m-2", Origin: "envoy.x", Mode: rolelease.ModeOrdinary, Envelope: envelopeOf(s.T, func(*contracts.Envelope) {}),
	})
	results := []string{
		claim, said(string(holder.Result), holderErr), said(sent.Result, sendErr), s.page(by, 0).Result, s.receipt(by).Result,
		s.release(by, native.RoleReleaseModeRelease).Result,
	}
	err := s.engine.Pass(s.Context())
	return fmt.Sprintf("%s; %d copies left, %d senders told, %d pushes, %d sends charged",
		strings.Join(results, " "), waiting(s.T, s), len(notices(s)), len(s.world.Pushes())-pushed, s.world.Taken(sender.Session)-charged), err
}

const allDone = "held lease delivered page done done; 1 copies left, 1 senders told, 1 pushes, 1 sends charged"

func TestOnlyTheSideThatServesDecides(t *testing.T) {
	const listeners = "unavailable listener listener unavailable unavailable unavailable; 1 copies left, 1 senders told, 0 pushes, 0 sends charged"
	const nobodys = "unavailable unavailable unavailable unavailable unavailable unavailable; 2 copies left, 0 senders told, 0 pushes, 0 sends charged"
	const receiptsAlone = "unavailable unavailable unavailable unavailable done unavailable; 1 copies left, 0 senders told, 0 pushes, 0 sends charged"
	side := func(side roleservice.Side) roleservice.Group { return roleservice.Group{Side: side} }
	service, listener := side(roleservice.SideService), side(roleservice.SideListener)
	leaves := func(from roleservice.Side) roleservice.Group {
		return roleservice.Group{Side: roleservice.SideMoving, From: from, StartedAt: time.Unix(1, 0)}
	}
	inSmall := map[string]bool{"ACME.reviewer": true}
	for _, row := range []struct {
		what   string
		groups roleservice.Groups
		want   string
	}{
		{"its small group is with the service", roleservice.Groups{Small: service, Rest: listener, InSmall: inSmall}, allDone},
		{"its small group is with a listener", roleservice.Groups{Small: listener, Rest: service, InSmall: inSmall}, listeners},
		{"it is in the rest, which is with the service", roleservice.Groups{Small: listener, Rest: service}, allDone},
		{"its group leaves the service", roleservice.Groups{Small: leaves(roleservice.SideService), Rest: service, InSmall: inSmall}, receiptsAlone},
		{"its group leaves a listener", roleservice.Groups{Small: leaves(roleservice.SideListener), Rest: service, InSmall: inSmall}, nobodys},
		{"its group has no record", roleservice.Groups{Small: service}, nobodys},
	} {
		t.Run(row.what, func(t *testing.T) {
			s := workScene(t)
			s.world.Serve(row.groups)
			if got, err := s.everyAct(); got != row.want || err != nil {
				t.Errorf("the acts = %s (%v), want %s", got, err, row.want)
			}
		})
	}
}

// Receipts rest on no time, so they go on. A page hands out no copy that the pass may end by another
// clock, so it stops with the acts that use time.
func TestAWrongClockStopsTheReplica(t *testing.T) {
	const receiptsAlone = "unavailable lease unavailable unavailable done unavailable; 1 copies left, 0 senders told, 0 pushes, 0 sends charged"
	for behind, right := range map[time.Duration]bool{9 * time.Second: true, -9 * time.Second: true, 11 * time.Second: false, -11 * time.Second: false} {
		for store, is := range map[string]func(w *storetest.World, behind time.Duration){
			"groups": (*storetest.World).StoreBehind, "leases": (*storetest.World).LeasesBehind,
		} {
			t.Run(fmt.Sprintf("the store of the %s is %v behind", store, behind), func(t *testing.T) {
				s := workScene(t)
				over := rolelease.Link{Session: sessionB, Replaced: sessionA, Principal: "person-1", At: s.world.Now().Add(-30 * day)}
				linkAt(t, s.world, over)
				is(s.world, behind)
				want := receiptsAlone
				if right {
					want = allDone
				}
				got, err := s.everyAct()
				if stands := record(t, &s.world.Links, over.Key()).Found; got != want || (err == nil) != right || stands == right {
					t.Errorf("the acts = %s (%v), and a link of 30 days stands: %t; want %s", got, err, stands, want)
				}
			})
		}
	}
}

func TestAWrongClockStopsNothingThatAListenerServes(t *testing.T) {
	const listeners = "unavailable listener listener unavailable unavailable unavailable; 2 copies left, 0 senders told, 0 pushes, 0 sends charged"
	listener := roleservice.Group{Side: roleservice.SideListener}
	for _, behind := range []time.Duration{11 * time.Second, -11 * time.Second} {
		s := workScene(t)
		s.world.Serve(roleservice.Groups{Small: listener, Rest: listener})
		s.world.StoreBehind(behind)
		s.world.LeasesBehind(-behind)
		if got, err := s.everyAct(); got != listeners || err == nil {
			t.Errorf("with the store %v behind, the acts = %s (%v), want %s and a pass that fails", behind, got, err, listeners)
		}
	}
}

func TestAnAnswerAboutTheGroupsCountsForTenSeconds(t *testing.T) {
	s := plainScene(t)
	s.holds(agent(sessionA))
	receipt := func() string { return s.receipt(agent(sessionA)).Result }
	first := receipt()
	s.world.Serve(roleservice.Groups{})
	s.world.Pass(10*time.Second - 1)
	within := receipt()
	s.world.Pass(1)
	if after := receipt(); first != native.RoleEndResultDone || within != native.RoleEndResultDone || after != native.RoleEndResultUnavailable {
		t.Errorf("receipts = %s, within 10 seconds %s, after them %s", first, within, after)
	}
}

func TestAnActEndsThirtySecondsAfterThatAnswer(t *testing.T) {
	s := plainScene(t)
	var end, called time.Time
	s.engine = s.world.EngineOn(storetest.Around(s.world.Stores(), func(ctx context.Context, call storetest.Call, do func() error) error {
		if call.Name != "Groups.Read" {
			end, _ = ctx.Deadline()
			called = time.Now()
		}
		return do()
	}))
	s.holds(agent(sessionA))
	s.world.Pass(8 * time.Second)
	begun := time.Now()
	if s.holds(agent(sessionA)); end.Sub(begun) < 22*time.Second || end.Sub(called) > 22*time.Second {
		t.Errorf("an act that uses an answer of 8 seconds ago has %v from its start and %v from its last call, want 22 seconds from a moment between the two", end.Sub(begun), end.Sub(called))
	}
}
