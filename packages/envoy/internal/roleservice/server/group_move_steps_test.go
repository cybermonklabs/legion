package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/listenerside"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/rolelease"
)

var bothWays = []rolelease.Side{rolelease.SideService, rolelease.SideListener}

func TestAGroupMovesAndComesBack(t *testing.T) {
	t.Parallel()
	b := startMoveBench(t)
	hidden := b.p.newAgentAs(t, "ses_hidden", privateWorkerAccount, launcherAccount)
	hidden.takesRole(t, b.p.role(privateProject))
	b.stores.agents = append(b.stores.agents, hidden)
	heard := b.holderAsHeard(t, hidden.role)
	require.Equal(t, hidden.identity, heard[b.p.private.identity])
	require.NotEqual(t, hidden.identity, heard[b.p.open.identity])
	starts := b.p.newAgent(t, "ses_starts")
	starts.takesRole(t, b.p.role(openProject))
	b.stores.agents = append(b.stores.agents, starts)
	person := b.p.personOf(t, starts.session)

	for _, goal := range bothWays {
		b.goesOn(t)
		b.there.leaves(t)
		b.helper.awaitNothingUnconfirmed(t)
		b.traffic.goesOn(t, b.here)
		b.away = []*agent{b.there}
		b.finishes(t, b.newMover(t, goal))
		require.Equal(t, heard, b.holderAsHeard(t, hidden.role), "what each session hears of a holder on a private project, after the move to the %s", goal)
		if goal == rolelease.SideService {
			held := b.leaseOf(t, starts.role)
			require.NotNil(t, held.Holder)
			require.Equal(t, person, held.Holder.Principal, "the person that the lease of %s names after the move", starts.identity)
		}
		starts = b.startsAgain(t, starts, "ses_starts_at_"+string(goal))
	}
	b.goesOn(t)
	b.requireNothingLost(t)
}

func TestAMoveIsKilledAtEachStep(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideService)
}

func TestAMoveBackIsKilledAtEachStep(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideListener)
}

// killsAMover lets a mover die at each kind of write of each step on one way, and a new one starts with an empty memory.
// The last writes of the dead one are done, or they arrive once the new one has begun.
func killsAMover(t *testing.T, goal rolelease.Side) {
	t.Helper()
	for name, late := range map[string]bool{"its last writes are done": false, "its last writes arrive late": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := startMoveBench(t)
			b.goesOn(t)
			if goal == rolelease.SideListener {
				b.finishes(t, b.newMover(t, rolelease.SideService))
				b.goesOn(t)
			}
			t.Logf("on the way to the %s, movers died at %d kinds of write", goal, b.diesAtEachWrite(t, goal, late))
			b.goesOn(t)
			b.requireNothingLost(t)
		})
	}
}

// moveBench is two listeners, the role service and a hub, with agents that hold roles of the group rest and get mail.
type moveBench struct {
	p, second   *programs
	here, there *agent
	free        string
	traffic     *traffic
	stores      *moveStores
	helper      *groupMover
	away        []*agent
	// open says that a move has begun and not ended, so the listeners read the note at their short pace.
	open bool
}

func startMoveBench(t *testing.T) *moveBench {
	t.Helper()
	p := startPrograms(t)
	b := &moveBench{p: p, second: p.startSecondListener(t)}
	b.here, b.there, b.free = p.newAgent(t, "ses_here"), b.second.newAgent(t, "ses_there"), p.role(openProject)
	b.here.takesRole(t, p.role(openProject))
	b.there.takesRole(t, p.role(openProject))
	b.traffic = newTraffic(t)
	for _, role := range []string{b.here.role, b.there.role, b.free} {
		b.traffic.sends(t, p, role)
		b.traffic.sends(t, b.second, role)
	}
	b.traffic.watches(t, b.here, p, b.second)
	b.traffic.watches(t, b.there, p, b.second)
	agents := []*agent{b.here, b.there}
	listeners, err := bus.Connect([]string{p.hub}, bus.WithCredential(testnats.SeedOption(t, p.adminSeed), nil))
	require.NoError(t, err)
	t.Cleanup(listeners.Close)
	b.stores = &moveStores{t: t, p: p, agents: agents, listeners: listeners}
	b.helper = &groupMover{
		p: p, listeners: []*programs{p, b.second}, agents: agents, roles: []string{b.here.role, b.there.role, b.free}, inFlight: b.traffic.open.Load,
	}
	return b
}

func (b *moveBench) goesOn(t *testing.T) {
	t.Helper()
	b.traffic.goesOn(t, b.here, b.there)
}

// holderAsHeard is the holder of a role, by the session that asks for it: one that sees the private project, and one
// that does not.
func (b *moveBench) holderAsHeard(t *testing.T, role string) map[string]string {
	t.Helper()
	heard := map[string]string{}
	for _, asks := range []*session{b.p.private, b.p.open} {
		status, body, _ := b.traffic.call(func() (int, []byte) { return b.p.call(t, asks, http.MethodGet, "/v1/roles/"+role, nil) })
		var found listenerwire.RoleHolder
		require.NoError(t, json.Unmarshal(body, &found), "%d %s", status, body)
		heard[asks.identity] = found.Holder
	}
	return heard
}

// startsAgain lets a second session of the same person take the role over from a session that still lives.
func (b *moveBench) startsAgain(t *testing.T, before *agent, sessionID string) *agent {
	t.Helper()
	next := b.p.newAgent(t, sessionID)
	status, body, _ := b.traffic.call(func() (int, []byte) {
		return b.p.post(t, next.session, "/v1/roles/set", listenerwire.RoleSetRequest{
			SessionID: next.identity, Role: before.role, Soft: true, PreviousSessionID: before.identity, ClientInstanceID: next.process,
		})
	})
	require.Equal(t, http.StatusOK, status, "%s takes %s over from %s: %s", next.identity, before.role, before.identity, body)
	var claim listenerwire.RoleHolder
	require.NoError(t, json.Unmarshal(body, &claim))
	require.Greater(t, claim.HolderEpoch, before.epoch)
	next.role, next.epoch = before.role, claim.HolderEpoch
	next.isHolder(t, b.p)
	b.stores.agents = append(b.stores.agents, next)
	return next
}

// personOf is the person that the listener has recorded for a session, as a lease names one.
func (p *programs) personOf(t *testing.T, s *session) string {
	t.Helper()
	stored, found := p.record(t, bus.KnownSessionBucket, s.identity)
	require.True(t, found, "the listener has no record of %s", s.identity)
	var known struct{ Principal string }
	require.NoError(t, json.Unmarshal(stored.Data, &known))
	require.NotEmpty(t, known.Principal)
	digest := sha256.Sum256([]byte(known.Principal))
	return hex.EncodeToString(digest[:])
}

func (b *moveBench) leaseOf(t *testing.T, name string) rolelease.Lease {
	t.Helper()
	role := b.helper.role(t, name)
	stored, found := b.p.record(t, bus.RoleLeasesBucket, role.Key())
	require.True(t, found, "the role service has no lease of %s", name)
	lease, err := rolelease.DecodeLease(role, stored.Data)
	require.NoError(t, err)
	return lease
}

func (b *moveBench) requireNothingLost(t *testing.T) {
	t.Helper()
	b.traffic.ends()
	late := b.second.newAgent(t, "ses_late")
	late.takesRole(t, b.free)
	b.helper.agents = append(b.helper.agents, late)
	b.helper.note = b.p.group(t, bus.RoleGroupRest)
	b.traffic.requireEachOnce(t, b.helper)
	require.Zero(t, b.traffic.again.Load(), "the calls that were refused because of a move")
}

func (b *moveBench) newMover(t *testing.T, goal rolelease.Side) *rolemove.Mover {
	t.Helper()
	listeners, err := listenerside.New(testwait.Context(t), b.stores.listeners, rolemove.SideOptions{
		Group: contracts.CutoffRest, Dispatch: dispatchIdentity, Now: time.Now,
		Public: func(project string) rolelease.Answer {
			if project == privateProject {
				return rolelease.No
			}
			return rolelease.Yes
		},
	})
	require.NoError(t, err)
	return &rolemove.Mover{
		Notes: moveNotes{b.stores}, Listener: listeners, Service: serviceSide{b.stores},
		State: rolemove.State{Group: bus.RoleGroupRest, Goal: goal, Key: bytes.Repeat([]byte{7}, 32)},
	}
}

func (b *moveBench) finishes(t *testing.T, m *rolemove.Mover) {
	t.Helper()
	end := b.runs(t, m, func(rolemove.Decision) bool { return false })
	require.Equal(t, rolemove.EndDone, end.End, "%s", end.Cause)
	require.False(t, end.Alarm, "%s", end.Cause)
}

// runs carries out the decisions of a mover until it ends, or until one of them stops it. That one is not carried out.
func (b *moveBench) runs(t *testing.T, m *rolemove.Mover, stops func(rolemove.Decision) bool) rolemove.Decision {
	t.Helper()
	ctx, paced, stoppedAt := testwait.Context(t), uint64(0), time.Time{}
	for {
		d := m.Decide(ctx, time.Now)
		if d.End != "" {
			b.open = false
			return d
		}
		if stops(d) {
			return d
		}
		if d.Cause != "" {
			t.Logf("the mover to the %s: %s", m.State.Goal, d.Cause)
		}
		if wait := time.Until(d.Until); wait > 0 {
			if m.State.Step == rolemove.StepAhead && paced != m.State.Own.Number {
				paced = m.State.Own.Number
				b.helper.note = m.State.Own
				if b.open {
					b.helper.awaitNoteRead(t)
				} else {
					b.helper.awaitNote(t)
				}
				b.open = true
			}
			b.passes(t, m, time.Until(d.Until))
		}
		if len(d.Actions) > 0 {
			m.Act(ctx)
		}
		switch moving := m.State.Own.Side == roles.GroupMoving; {
		case moving && stoppedAt.IsZero():
			stoppedAt = m.State.StopAt
			if len(b.away) > 0 {
				b.helper.note = m.State.Own
				b.helper.away, b.away = b.away, nil
				b.helper.bringsBack(t)
			}
		case !moving && !stoppedAt.IsZero():
			t.Logf("the stop on the way to the %s lasted %s", m.State.Goal, time.Since(stoppedAt).Round(time.Millisecond))
			stoppedAt = time.Time{}
		}
	}
}

// longestRealWait is above each wait of a mover that other programs have to live through, and below the other ones.
const longestRealWait = 2 * time.Second

// passes lets a wait of the mover be over: a long one by what the mover remembers, since its clock also writes records.
func (b *moveBench) passes(t *testing.T, m *rolemove.Mover, wait time.Duration) {
	t.Helper()
	if wait <= longestRealWait {
		end := time.Now().Add(wait)
		testwait.Eventually(t, "a wait of the mover to be over", func() bool { return !time.Now().Before(end) })
		return
	}
	for _, at := range []*time.Time{&m.State.BeganAt, &m.State.CutAt, &m.State.GaveUpAt, &m.State.CleanAt} {
		if !at.IsZero() {
			*at = at.Add(-wait)
		}
	}
}

// diesAtEachWrite moves the group while each mover dies at the first kind of write at which none has died yet, until one
// comes to the end. It returns how many died. The last writes of a dead one are done, or late: then they arrive before
// the second write of the one after it.
func (b *moveBench) diesAtEachWrite(t *testing.T, goal rolelease.Side, late bool) int {
	t.Helper()
	killed := map[string]bool{}
	var dead *rolemove.Mover
	arrive := func() {
		if dead != nil {
			dead.Act(testwait.Context(t))
			dead = nil
		}
	}
	for {
		m, where, writes := b.newMover(t, goal), "", 0
		last := b.runs(t, m, func(d rolemove.Decision) bool {
			if len(d.Actions) == 0 {
				return false
			}
			if writes++; writes == 2 {
				arrive()
			}
			where = fmt.Sprintf("step %d, write %d to the %s", d.State.Step, d.Actions[0].Kind, d.Actions[0].Side)
			return !killed[where]
		})
		arrive()
		if last.End != "" {
			require.Equal(t, rolemove.EndDone, last.End, "%s", last.Cause)
			require.False(t, last.Alarm, "%s", last.Cause)
			return len(killed)
		}
		killed[where] = true
		t.Logf("the mover to the %s dies at %s", goal, where)
		if dead = m; !late {
			arrive()
		}
	}
}
