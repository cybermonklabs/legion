package server_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/listenerside"
	"github.com/sjawhar/envoy/internal/rolemove/serviceside"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

var bothWays = []rolelease.Side{rolelease.SideService, rolelease.SideListener}

type movedGroup struct {
	key    string
	cutoff contracts.CutoffGroup
}

var (
	smallGroup    = movedGroup{bus.RoleGroupSmall, contracts.CutoffSmall}
	allOtherRoles = movedGroup{bus.RoleGroupRest, contracts.CutoffRest}
)

func TestAGroupMovesAndComesBack(t *testing.T) {
	t.Parallel()
	for name, group := range map[string]movedGroup{"the small group": smallGroup, "all other roles": allOtherRoles} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			movesAndComesBack(t, group)
		})
	}
}

func movesAndComesBack(t *testing.T, group movedGroup) {
	t.Helper()
	b := startMoveBench(t, startSingleHub(t), group)
	hidden := b.p.newAgentAs(t, "ses_hidden", privateWorkerAccount, launcherAccount)
	hidden.takesRole(t, b.hidden)
	heard := b.holderAsHeard(t, hidden.role)
	require.Equal(t, hidden.identity, heard[b.p.private.identity])
	require.NotEqual(t, hidden.identity, heard[b.p.open.identity])
	starts := b.p.newAgent(t, "ses_starts")
	starts.takesRole(t, b.starts)
	person := b.p.personOf(t, starts.session)

	for _, goal := range bothWays {
		b.goesOn(t)
		b.there.leaves(t)
		b.helper.awaitNothingUnconfirmed(t)
		b.traffic.goesOn(t, b.remain...)
		if goal == rolelease.SideListener {
			b.leavesACopyThatWasRead(t)
		}
		b.away, b.slow = []*agent{b.there}, b.here
		b.finishes(t, b.newMover(t, goal))
		require.Equal(t, heard, b.holderAsHeard(t, hidden.role), "what each session hears of a holder on a private project, after the move to the %s", goal)
		if goal == rolelease.SideService {
			held := b.leaseOf(t, starts.role)
			require.NotNil(t, held.Holder)
			require.Equal(t, person, held.Holder.Principal, "the person that the lease of %s names after the move", starts.identity)
			for _, a := range b.remain[1:] {
				_, moved := b.p.record(t, bus.RoleLeasesBucket, b.helper.role(t, a.role).Key())
				require.False(t, moved, "%s has a lease, and its group stayed with the listeners", a.role)
			}
		}
		starts = b.startsAgain(t, starts, "ses_starts_at_"+string(goal))
	}
	b.goesOn(t)
	b.requireNothingLost(t)
	require.Len(t, b.helper.openings, len(bothWays))
	for i, o := range b.helper.openings {
		again := b.here.reads(t, b.traffic.wanted(b.here), []opening{o}, nil).Again
		require.NotEmpty(t, again, "what %s got again after opening %d, which it had confirmed only then", b.here.identity, i+1)
	}
}

func TestAMoveIsKilledAtEachStep(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideService, itsWritesAreDone, itsWritesArriveLate)
}

func TestAMoveBackIsKilledAtEachStep(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideListener, itsWritesAreDone, itsWritesArriveLate)
}

func TestAMoveHoldsWhenAMoverStandsStill(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideService, itGoesOnBeside, itGoesOnAfterwards)
}

func TestAMoveBackHoldsWhenAMoverStandsStill(t *testing.T) {
	t.Parallel()
	killsAMover(t, rolelease.SideListener, itGoesOnBeside, itGoesOnAfterwards)
}

func killsAMover(t *testing.T, goal rolelease.Side, ways ...deadMover) {
	t.Helper()
	for part, dies := range map[string]func(rolemove.Step) bool{
		"before the last copy":  func(step rolemove.Step) bool { return step < rolemove.StepRest },
		"from the last copy on": func(step rolemove.Step) bool { return step >= rolemove.StepRest },
	} {
		t.Run(part, func(t *testing.T) {
			t.Parallel()
			for _, returns := range ways {
				t.Run(string(returns), func(t *testing.T) {
					t.Parallel()
					b := startMoveBench(t, startSingleHub(t), allOtherRoles)
					b.goesOn(t)
					if goal == rolelease.SideListener {
						b.finishes(t, b.newMover(t, rolelease.SideService))
						b.goesOn(t)
					}
					killed := b.diesAtEachWrite(t, goal, dies, returns)
					require.NotEmpty(t, killed)
					t.Logf("on the way to the %s, movers died at %d kinds of write", goal, len(killed))
					b.goesOn(t)
					b.requireNothingLost(t)
				})
			}
		})
	}
}

type moveBench struct {
	p, second   *programs
	group       movedGroup
	here, there *agent
	remain      []*agent

	free, hidden, starts, read string

	traffic   *traffic
	listeners *bus.Client
	stores    *nats.Conn
	helper    *groupMover
	away      []*agent
	slow      *agent
	open      bool
	confirmed map[string]uint64
	back      chan struct{}

	partIsAServer bool
}

type tokenText string

func (s tokenText) Read() (string, error) { return string(s), nil }

func startMoveBench(t *testing.T, p *programs, group movedGroup) *moveBench {
	t.Helper()
	b := startStillBench(t, p, group)
	for _, role := range []string{b.here.role, b.there.role, b.free} {
		b.traffic.sends(t, b.p, role)
		b.traffic.sends(t, b.second, role)
	}
	b.traffic.watches(t, b.here, b.p, b.second)
	b.traffic.watches(t, b.there, b.p, b.second)
	if group == smallGroup {
		stays := b.p.newAgent(t, "ses_stays")
		stays.takesRole(t, b.p.role(openProject))
		b.traffic.sends(t, b.p, stays.role)
		b.traffic.sends(t, b.second, stays.role)
		b.traffic.watches(t, stays, b.p, b.second)
		b.remain = append(b.remain, stays)
		b.helper.agents = append(b.helper.agents, stays)
	}
	return b
}

func startStillBench(t *testing.T, p *programs, group movedGroup) *moveBench {
	t.Helper()
	b := &moveBench{p: p, group: group, free: p.role(openProject), hidden: p.role(privateProject), starts: p.role(openProject), read: p.role(openProject)}
	here, there := p.role(openProject), p.role(openProject)
	if group == smallGroup {
		p.namesSmallGroup(t, here, there, b.free, b.hidden, b.starts, b.read)
	}
	p.startAll(t)
	b.second = p.startSecondListener(t)
	b.here, b.there = p.newAgent(t, "ses_here"), b.second.newAgent(t, "ses_there")
	b.here.takesRole(t, here)
	b.there.takesRole(t, there)
	b.remain = []*agent{b.here}
	b.traffic = newTraffic(t, sendPace*time.Duration(p.copies))
	login, _ := natscred.RoleMove(tokenText(p.mint(t, roleMoveAccount, hubAudience, "")))
	listeners, err := bus.Connect(strings.Split(p.hub, ","), bus.WithCredential(login, nil), bus.WithInboxPrefix(natsgrant.RoleMoveInbox))
	require.NoError(t, err)
	t.Cleanup(listeners.Close)
	stores, err := nats.Connect(p.hub, login, nats.CustomInboxPrefix(natsgrant.RoleMoveInbox), keepsTrying)
	require.NoError(t, err)
	t.Cleanup(stores.Close)
	b.listeners, b.stores = listeners, stores
	b.helper = &groupMover{p: p, group: group.key, listeners: []*programs{p, b.second}, agents: []*agent{b.there, b.here}}
	return b
}

func (b *moveBench) goesOn(t *testing.T) {
	t.Helper()
	b.traffic.goesOn(t, b.helper.agents...)
}

func (p *programs) namesSmallGroup(t *testing.T, names ...string) {
	t.Helper()
	small := p.group(t, bus.RoleGroupSmall)
	small.Side, small.Roles, small.Number = roles.GroupListener, nil, small.Number+1
	for _, name := range names {
		claim, err := contracts.RoleClaimOf(name)
		require.NoError(t, err)
		small.Roles = append(small.Roles, claim.Key)
	}
	for _, bucket := range groupStores {
		rolestoretest.PutGroup(t, p.admin, bucket, bus.RoleGroupSmall, small)
	}
}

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
	return next
}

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
	b.helper.note = b.p.group(t, b.group.key)
	b.traffic.requireEachOnce(t, b.helper)
	b.requireNoSenderTold(t)
	require.Zero(t, b.traffic.again.Load(), "the calls that were refused because of a move")
}

func (b *moveBench) leavesACopyThatWasRead(t *testing.T) {
	t.Helper()
	status, body, _ := b.traffic.call(func() (int, []byte) { return b.p.publish(t, b.p.open, messageOf(b.p.open)(t, b.read)) })
	require.Contains(t, []int{http.StatusOK, http.StatusAccepted}, status, "%s", body)
	role := b.helper.role(t, b.read)
	stream := topology.RoleMailStreamOf(role.Project, role.Name)
	mailbox := stream.Prefix() + role.Project + "." + role.Name + "."
	copies := b.p.read(t, stream.Name(), mailbox+"*", 1, func(_ *nats.Msg, _, behind uint64) bool { return behind == 0 })
	require.Len(t, copies, 1)
	stored, err := b.p.stream.StreamInfo(stream.Name())
	require.NoError(t, err)
	id := strings.TrimPrefix(copies[0].Subject, mailbox)
	noted, found := b.p.record(t, bus.RoleOutcomesBucket, id)
	require.True(t, found, "the role service has no outcome of %s", id)
	sent, err := rolelease.DecodeOutcome(noted.Data)
	require.NoError(t, err)
	receipt, err := rolelease.EncodeOutcome(rolelease.EndOutcome(&sent, rolelease.Outcome{
		Mailbox: stored.Config.Metadata[bus.StreamIDMetadataKey], Ended: rolelease.EndConfirmed, Sequence: copies[0].at, EndedAt: time.Now(),
	}))
	require.NoError(t, err)
	rolestoretest.Put(t, b.p.admin, bus.RoleOutcomesBucket, id, receipt)
}

func (b *moveBench) requireNoSenderTold(t *testing.T) {
	t.Helper()
	var told []string
	for _, notice := range b.p.read(t, bus.Stream, "notifications.envoy.notice.*."+b.p.open.identity, 1, func(_ *nats.Msg, _, behind uint64) bool { return behind == 0 }) {
		told = append(told, fmt.Sprintf("%s at %d: %s", notice.Subject, notice.at, notice.Data))
	}
	require.Empty(t, told, "the notices to the sender, whose messages were all read")
}

func (b *moveBench) newMover(t *testing.T, goal rolelease.Side) *rolemove.Mover {
	t.Helper()
	ctx, options := testwait.Context(t), rolemove.SideOptions{
		Group: b.group.cutoff, Dispatch: dispatchIdentity, Now: time.Now,
		Public: func(project string) rolelease.Answer {
			if project == privateProject {
				return rolelease.No
			}
			return rolelease.Yes
		},
	}
	listeners, err := listenerside.New(ctx, b.listeners, options)
	require.NoError(t, err)
	service, err := serviceside.New(ctx, b.stores, b.stores, options)
	require.NoError(t, err)
	notes, err := serviceside.NewNotes(ctx, b.stores)
	require.NoError(t, err)
	return &rolemove.Mover{
		Notes: notes, Listener: listeners, Service: service,
		State: rolemove.State{Group: b.group.key, Goal: goal, Key: bytes.Repeat([]byte{7}, 32)},
	}
}

func (b *moveBench) finishes(t *testing.T, m *rolemove.Mover) {
	t.Helper()
	end := b.runs(t, m, func(rolemove.Decision) bool { return false })
	require.Equal(t, rolemove.EndDone, end.End, "%s", end.Cause)
	require.False(t, end.Alarm, "%s", end.Cause)
}

func (b *moveBench) runs(t *testing.T, m *rolemove.Mover, stops func(rolemove.Decision) bool) rolemove.Decision {
	t.Helper()
	ctx, paced, stoppedAt := withoutDeadline(t), uint64(0), time.Time{}
	var confirmed map[string]uint64
	for {
		d := m.Decide(ctx, time.Now)
		moving := m.State.Own.Side == roles.GroupMoving
		if !moving && !stoppedAt.IsZero() {
			t.Logf("the stop on the way to the %s lasted %s", m.State.Goal, time.Since(stoppedAt).Round(time.Millisecond))
			stoppedAt = time.Time{}
			if b.slow != nil && m.State.Own.Side != roles.GroupSide(m.State.Goal) {
				b.slow.answers()
			}
		}
		if b.traffic.outages.Load() == 0 {
			b.noticesOpening(t, m, confirmed)
		}
		require.NoError(t, ctx.Err(), "the mover to the %s has not ended, and is at step %d", m.State.Goal, m.State.Step)
		if d.End != "" {
			b.open = false
			return d
		}
		if stops(d) {
			return d
		}
		if d.Cause != "" {
			t.Logf("the mover to the %s: %s", m.State.Goal, d.Cause)
			require.False(t, d.Alarm, "the mover to the %s raises an alarm: %s", m.State.Goal, d.Cause)
		}
		wait := time.Until(d.Until)
		if m.State.Step == rolemove.StepAhead && (wait > 0 || len(d.Actions) > 0) {
			if paced != m.State.Own.Number {
				paced = m.State.Own.Number
				b.helper.note = m.State.Own
				if b.open {
					b.helper.awaitNoteRead(t)
				} else {
					b.helper.awaitNote(t)
				}
				b.open = true
				if b.slow != nil {
					b.slow.waitsWithItsAnswers(t)
				}
			}
			if len(d.Actions) > 0 && !beginsTheStop(d) {
				b.passes(t, m, longestCopyAhead)
			}
		}
		if wait = time.Until(d.Until); wait > 0 {
			b.passes(t, m, wait)
		}
		if len(d.Actions) > 0 {
			m.Act(ctx)
		} else if moving && d.Sides != [2]*rolemove.ReadRequest{} && b.traffic.outages.Load() == 0 {
			confirmed = b.confirmedByEach(t)
		}
		if moving && stoppedAt.IsZero() {
			stoppedAt = m.State.StopAt
			if len(b.away) > 0 {
				b.helper.note = m.State.Own
				b.helper.away, b.away = b.away, nil
				b.helper.bringsBack(t)
			}
		}
	}
}

func (b *moveBench) confirmedByEach(t *testing.T) map[string]uint64 {
	t.Helper()
	agents := b.helper.agents
	floors, errs := make([]uint64, len(agents)), make([]error, len(agents))
	var reads sync.WaitGroup
	for i, a := range agents {
		reads.Go(func() { floors[i], errs[i] = a.confirmed() })
	}
	reads.Wait()
	require.NoError(t, errors.Join(errs...))
	confirmed := map[string]uint64{}
	for i, a := range agents {
		confirmed[a.identity] = floors[i]
	}
	return confirmed
}

func (b *moveBench) noticesOpening(t *testing.T, m *rolemove.Mover, confirmed map[string]uint64) {
	t.Helper()
	own, wants, goal := m.State.Own, m.State.Wants, roles.GroupSide(m.State.Goal)
	switch {
	case own.Side == "" || own.Side == roles.GroupMoving && (wants == nil || wants.Side != goal):
	case own.Side == roles.GroupMoving:
		if b.confirmed == nil {
			b.confirmed = confirmed
		}
	case own.Side != goal || b.confirmed == nil:
		b.confirmed = nil
	default:
		b.helper.note = own
		b.helper.awaitNoteRead(t)
		heard := map[string]int{}
		for _, a := range b.helper.agents {
			heard[a.identity] = len(a.mail())
		}
		b.helper.openings = append(b.helper.openings, opening{confirmed: b.confirmed, heard: heard})
		b.confirmed = nil
		if b.slow != nil {
			b.slow.answers()
			b.slow = nil
		}
	}
}

const (
	longestRealWait  = 2 * time.Second
	longestCopyAhead = time.Minute
)

func (b *moveBench) passes(t *testing.T, m *rolemove.Mover, wait time.Duration) {
	t.Helper()
	if wait <= longestRealWait {
		end := time.Now().Add(wait)
		testwait.Eventually(t, "a wait of the mover to be over", func() bool { return !time.Now().Before(end) })
		return
	}
	b.awaitBack(t)
	waitIsOver(m, wait)
}

type deadMover string

const (
	itsWritesAreDone    deadMover = "its last writes are done"
	itsWritesArriveLate deadMover = "its last writes arrive late"
	itGoesOnBeside      deadMover = "it goes on beside the next one"
	itGoesOnAfterwards  deadMover = "it goes on after the move"
)

func (b *moveBench) diesAtEachWrite(t *testing.T, goal rolelease.Side, dies func(rolemove.Step) bool, returns deadMover) map[string]bool {
	t.Helper()
	killed := map[string]bool{}
	var dead *rolemove.Mover
	var olds oldMovers
	arrive := func() {
		switch {
		case dead == nil || returns == itGoesOnAfterwards:
			return
		case returns == itGoesOnBeside:
			olds.goesOn(t, dead)
		default:
			dead.Act(testwait.Context(t))
		}
		dead = nil
	}
	for {
		m, where, writes := b.newMover(t, goal), "", 0
		last := b.runs(t, m, func(d rolemove.Decision) bool {
			if d.State.Step >= rolemove.StepAhead {
				olds.newest.Store(d.State.Number)
			}
			if len(d.Actions) == 0 {
				return false
			}
			if writes++; writes == 2 {
				arrive()
			}
			where = fmt.Sprintf("step %d, write %d to the %s", d.State.Step, d.Actions[0].Kind, d.Actions[0].Side)
			return dies(d.State.Step) && !killed[where]
		})
		arrive()
		if last.End == rolemove.EndSuperseded && olds.goOn.Load() > 0 {
			t.Logf("one of the movers that went on was first: %s", last.Cause)
			continue
		}
		if last.End != "" {
			require.Equal(t, rolemove.EndDone, last.End, "%s", last.Cause)
			require.False(t, last.Alarm, "%s", last.Cause)
			olds.requireEnded(t)
			return killed
		}
		killed[where] = true
		t.Logf("the mover to the %s dies at %s", goal, where)
		switch dead = m; returns {
		case itsWritesAreDone:
			arrive()
		case itGoesOnAfterwards:
			olds.still = append(olds.still, m)
		}
	}
}

type oldMovers struct {
	newest atomic.Uint64
	goOn   atomic.Int64
	still  []*rolemove.Mover
	gone   []*oldMover
	over   chan struct{}
}

type oldMover struct {
	*rolemove.Mover
	since   string
	last    rolemove.Decision
	changed []string
	ended   chan struct{}
}

func (o *oldMovers) goesOn(t *testing.T, m *rolemove.Mover) {
	t.Helper()
	if o.over == nil {
		o.over = make(chan struct{})
	}
	wrote, old := new(atomic.Int64), &oldMover{Mover: m, ended: make(chan struct{})}
	m.Notes, m.Listener, m.Service = countedNotes{m.Notes, wrote}, countedSide{m.Listener, wrote}, countedSide{m.Service, wrote}
	o.gone = append(o.gone, old)
	o.goOn.Add(1)
	ctx := withoutDeadline(t)
	go func() {
		defer close(old.ended)
		defer o.goOn.Add(-1)
		old.runs(ctx, o, wrote)
	}()
}

func (m *oldMover) runs(ctx context.Context, among *oldMovers, wrote *atomic.Int64) {
	m.since = fmt.Sprintf("step %d, number %d", m.State.Step, m.State.Number)
	for first := true; ctx.Err() == nil; first = false {
		if first || len(m.last.Actions) > 0 {
			before, shutOut, step := wrote.Load(), among.newest.Load() > m.State.Number, m.State.Step
			m.Act(ctx)
			if wrote.Load() > before && shutOut {
				m.changed = append(m.changed, fmt.Sprintf("%d writes at step %d", wrote.Load()-before, step))
			}
		}
		if m.last = m.Decide(ctx, time.Now); m.last.End != "" {
			return
		}
		wait := time.Until(m.last.Until)
		if len(m.last.Actions) == 0 {
			wait = max(wait, sendPace)
		}
		real := time.After(wait)
		if wait > longestRealWait {
			select {
			case <-real:
			case <-ctx.Done():
			case <-among.over:
				waitIsOver(m.Mover, wait)
			}
			continue
		}
		select {
		case <-real:
		case <-ctx.Done():
		}
	}
}

func (o *oldMovers) requireEnded(t *testing.T) {
	t.Helper()
	for _, m := range o.still {
		o.goesOn(t, m)
	}
	if o.over != nil {
		close(o.over)
	}
	for _, m := range o.gone {
		testwait.Receive(t, "a mover that went on to end", m.ended)
		t.Logf("the mover that went on at %s ends at step %d: %q %s", m.since, m.State.Step, m.last.End, m.last.Cause)
		require.Contains(t, []rolemove.EndReason{rolemove.EndSuperseded, rolemove.EndDone}, m.last.End, "%s", m.last.Cause)
		require.Empty(t, m.changed, "what the mover that went on at %s changed once another one had shut it out", m.since)
	}
}

func waitIsOver(m *rolemove.Mover, wait time.Duration) {
	for _, at := range []*time.Time{&m.State.BeganAt, &m.State.CutAt, &m.State.GaveUpAt, &m.State.CleanAt} {
		if !at.IsZero() {
			*at = at.Add(-wait)
		}
	}
}

type countedNotes struct {
	rolemove.Notes
	wrote *atomic.Int64
}

func (n countedNotes) Write(ctx context.Context, write rolemove.NoteWrite) rolemove.WriteResult {
	return counted(n.wrote, n.Notes.Write(ctx, write))
}

type countedSide struct {
	rolemove.Side
	wrote *atomic.Int64
}

func (s countedSide) WriteCutoff(ctx context.Context, write rolemove.CutoffWrite) rolemove.WriteResult {
	return counted(s.wrote, s.Side.WriteCutoff(ctx, write))
}

func (s countedSide) WriteCopy(ctx context.Context, write rolemove.CopyWrite) rolemove.WriteResult {
	return counted(s.wrote, s.Side.WriteCopy(ctx, write))
}

func (s countedSide) WriteNotice(ctx context.Context, write rolemove.NoticeWrite) rolemove.WriteResult {
	return counted(s.wrote, s.Side.WriteNotice(ctx, write))
}

func (s countedSide) WriteHolder(ctx context.Context, write rolemove.HolderWrite) rolemove.WriteResult {
	return counted(s.wrote, s.Side.WriteHolder(ctx, write))
}

func (s countedSide) MarkLane(ctx context.Context, write rolemove.LaneWrite) rolemove.WriteResult {
	return counted(s.wrote, s.Side.MarkLane(ctx, write))
}

func (s countedSide) EndUnread(ctx context.Context, unread rolemove.Unreadable) rolemove.WriteResult {
	return counted(s.wrote, s.Side.EndUnread(ctx, unread))
}

func counted(wrote *atomic.Int64, result rolemove.WriteResult) rolemove.WriteResult {
	if result.State == rolemove.WriteDone {
		wrote.Add(1)
	}
	return result
}
